package host

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/buildytech/vibechat-desktop/server/internal/codingagent"
	"github.com/buildytech/vibechat-desktop/server/internal/gitx"
	"github.com/buildytech/vibechat-desktop/server/internal/netpolicy"
	"github.com/buildytech/vibechat-desktop/server/internal/sandbox"
	"github.com/buildytech/vibechat-desktop/server/internal/store"
)

// Network & tools (ADR 0015): the project's setting (netpolicy, kept by the store) becomes, before every agent run,
//
//   - the per-workspace .cursor/sandbox.json of the run's work folder (the Cursor SDK's network policy; the permission
//     hook lets network commands through only when it opens the network), and the network of Pi's jail (OpenRequest);
//   - the install helper .vibechat/install.sh: the agent asks the host for `ui8kit add`, `bun add` of an allowlisted
//     package or a @fontsource font; the host checks the request (netpolicy.Policy.Command), runs the tool outside
//     the sandbox in the work folder, with network, in the tools jail, and answers in .vibechat/install/;
//   - the network part of the host note (netpolicy.Note).
//
// Both files are out of git (.git/info/exclude) and the agent cannot change the sandbox.json (hook, SDK write
// protection of .cursor).

func (h *Host) registerNetwork() {
	h.router.Handle("GET /projects/:id/network", h.getNetwork)
	h.router.Handle("PUT /projects/:id/network", h.putNetwork)
}

// networkRuntime says what one agent runtime of this server makes of the setting.
type networkRuntime struct {
	Runtime string `json:"runtime"`
	Label   string `json:"label"`
	// PerHostFilter: allowlist mode works (the Cursor SDK sandbox, or Pi's host-side egress proxy); false: allowlist stays closed.
	PerHostFilter bool `json:"perHostFilter"`
}

func (h *Host) networkAnswer(p netpolicy.Policy) map[string]any {
	rts := []networkRuntime{}
	if h.opts.Agents != nil {
		for _, id := range h.opts.Agents.Runtimes() {
			ad := h.opts.Agents.Of(id)
			if ad == nil {
				continue
			}
			rts = append(rts, networkRuntime{Runtime: id, Label: ad.Capabilities().Label, PerHostFilter: perHostFilter(id)})
		}
	}
	sort.Slice(rts, func(i, j int) bool { return rts[i].Runtime < rts[j].Runtime })
	return map[string]any{"policy": p, "defaults": netpolicy.Default(), "runtimes": rts, "ui8kitCli": netpolicy.UI8KitCLI,
		"limits": map[string]int{"hosts": netpolicy.MaxHosts, "packages": netpolicy.MaxPackages, "fonts": netpolicy.MaxFonts}}
}

func perHostFilter(runtime string) bool {
	return runtime == codingagent.RuntimeCursorSDK || runtime == codingagent.RuntimePi
}

func (h *Host) getNetwork(w http.ResponseWriter, r *http.Request, prm Params) {
	p, ok := h.project(w, prm["id"])
	if !ok {
		return
	}
	WriteJSON(w, http.StatusOK, h.networkAnswer(h.opts.Store.Network(p.ID)))
}

func (h *Host) putNetwork(w http.ResponseWriter, r *http.Request, prm Params) {
	p, ok := h.project(w, prm["id"])
	if !ok {
		return
	}
	var body netpolicy.Policy
	if err := readJSON(r, 64<<10, &body); err != nil {
		WriteError(w, http.StatusBadRequest, "Invalid request")
		return
	}
	saved, err := h.opts.Store.PutNetwork(p.ID, body)
	if errors.Is(err, store.ErrNotFound) {
		WriteError(w, http.StatusNotFound, "Project not found")
		return
	}
	if err != nil {
		WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	h.opts.Log("project " + p.ID + ": network mode " + string(saved.Mode))
	WriteJSON(w, http.StatusOK, h.networkAnswer(saved))
}

// installDir is where the helper's requests and the host's answers live in the work folder.
const installDir = previewReportDir + "/install"

// prepareRunNetwork writes the run's network files into dir (the session's work folder) and answers the policy.
func (h *Host) prepareRunNetwork(ctx context.Context, p store.Project, dir string) (netpolicy.Policy, error) {
	pol := h.opts.Store.Network(p.ID)
	if out, err := gitx.Run(ctx, dir, "ls-files", "--", ".cursor/sandbox.json"); err == nil && strings.TrimSpace(out) != "" {
		return pol, errors.New("the project's repository tracks .cursor/sandbox.json; remove it from git to run the agent (the host writes this file from the project's Network & tools setting)")
	}
	if err := excludeFromGit(p.Path, "/.cursor/sandbox.json"); err != nil {
		return pol, err
	}
	if err := excludeFromGit(p.Path, "/"+previewReportDir+"/"); err != nil {
		return pol, err
	}
	if err := sandbox.WriteWorkspaceNetwork(dir, pol); err != nil {
		return pol, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return pol, err
	}
	defer root.Close()
	if err := root.MkdirAll(installDir, 0o755); err != nil {
		return pol, err
	}
	tmp := netpolicy.InstallScript + ".tmp"
	if err := root.WriteFile(tmp, []byte(netpolicy.InstallHelper), 0o755); err != nil {
		return pol, err
	}
	if err := root.Rename(tmp, netpolicy.InstallScript); err != nil {
		_ = root.Remove(tmp)
		return pol, err
	}
	return pol, nil
}

// networkNote is the network part of the agent's host note for this run (netpolicy.Note).
func (h *Host) networkNote(pol netpolicy.Policy, runtime, dir string) string {
	return netpolicy.Note(pol, h.noteFacts(runtime, dir))
}

func (h *Host) noteFacts(runtime, dir string) netpolicy.NoteFacts {
	exists := func(name string) bool {
		st, err := os.Stat(filepath.Join(dir, name))
		return err == nil && st.Mode().IsRegular()
	}
	return netpolicy.NoteFacts{PerHostFilter: perHostFilter(runtime), UI8Kit: exists("ui8kit.config.json"), NPM: exists("package.json")}
}

// installEvery is how often the host looks for install requests while a run goes on.
var installEvery = time.Second

// installTimeout caps one install; installOutMax is how much of its output the agent gets (the end).
const (
	installTimeout = 10 * time.Minute
	installOutMax  = 64 << 10
)

var requestName = regexp.MustCompile(`^([0-9]{1,20}-[0-9]{1,10})\.request\.json$`)

// keepInstallRequests answers the agent's install requests in dir until the returned stop func runs (the run is
// over). One request at a time; a request in progress is stopped with the run.
func (h *Host) keepInstallRequests(p store.Project, runtime, dir string, pol netpolicy.Policy) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(installEvery)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				h.serveInstallRequests(ctx, p, runtime, dir, pol)
			}
		}
	}()
	return func() { cancel(); <-done }
}

// serveInstallRequests answers every request waiting in dir now, oldest first.
func (h *Host) serveInstallRequests(ctx context.Context, p store.Project, runtime, dir string, pol netpolicy.Policy) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return
	}
	defer root.Close()
	entries, err := fs.ReadDir(root.FS(), installDir)
	if err != nil {
		return
	}
	var ids []string
	for _, e := range entries {
		if m := requestName.FindStringSubmatch(e.Name()); m != nil && e.Type().IsRegular() {
			ids = append(ids, m[1])
		}
	}
	sort.Strings(ids)
	for _, id := range ids {
		if ctx.Err() != nil {
			return
		}
		h.serveInstallRequest(ctx, root, p, runtime, dir, pol, id)
	}
}

func (h *Host) serveInstallRequest(ctx context.Context, root *os.Root, p store.Project, runtime, dir string, pol netpolicy.Policy, id string) {
	req := installDir + "/" + id + ".request.json"
	raw, err := readCapped(root, req, 8<<10)
	_ = root.Remove(req)
	answer := func(out string, code int) {
		if len(out) > installOutMax {
			out = "…" + out[len(out)-installOutMax:]
		}
		// the output first: the helper waits for the code file, then reads both
		_ = writeAtomic(root, installDir+"/"+id+".out", []byte(redact(out)))
		_ = writeAtomic(root, installDir+"/"+id+".code", []byte(strconv.Itoa(code)+"\n"))
	}
	if err != nil {
		answer("install: could not read the request: "+err.Error()+"\n", 2)
		return
	}
	var body struct {
		Args []string `json:"args"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		answer("install: unreadable request\n", 2)
		return
	}
	argv, err := pol.Command(body.Args, h.noteFacts(runtime, dir))
	if err != nil {
		h.opts.Log("install request refused (project " + p.ID + "): " + err.Error())
		answer("install: "+err.Error()+"\n", 2)
		return
	}
	h.opts.Log("install (project " + p.ID + "): " + strings.Join(argv, " "))
	ictx, cancel := context.WithTimeout(ctx, installTimeout)
	defer cancel()
	var out bytes.Buffer
	if err := InstallTool(ictx, dir, argv, h.opts.Log, &out); err != nil {
		// runCmd's error repeats the output; the agent gets its first line and the output once
		first, _, _ := strings.Cut(err.Error(), "\n")
		answer("install: failed: "+first+"\n"+out.String(), 1)
		return
	}
	answer("install: "+strings.Join(argv, " ")+" done (by the host, with network, in this work folder)\n"+out.String(), 0)
}

// InstallTool runs one install argv of the helper in dir: the tools jail (isolate) with the host's network, the
// work folder and the Bun cache writable. A variable for tests.
var InstallTool = func(ctx context.Context, dir string, argv []string, log func(string), out *bytes.Buffer) error {
	return runProjectTool(ctx, dir, argv, installSpec(), log, out)
}

func readCapped(root *os.Root, name string, max int64) ([]byte, error) {
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > max {
		return nil, errors.New("request too large")
	}
	return raw, nil
}

func writeAtomic(root *os.Root, name string, data []byte) error {
	tmp := name + ".tmp"
	if err := root.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if err := root.Rename(tmp, name); err != nil {
		_ = root.Remove(tmp)
		return err
	}
	return nil
}

// onceFunc makes stop safe to call twice (explicitly after the run, and deferred).
func onceFunc(stop func()) func() {
	var once sync.Once
	return func() { once.Do(stop) }
}
