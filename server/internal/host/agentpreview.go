package host

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"strings"
	"time"

	"github.com/buildytech/vibechat-desktop/server/internal/store"
)

// A PublicOrigin project (a Cargo app, ADR 0005) shows its preview in a window of its own, and the agent sits in a jail
// with no ports, no host files and no preview API. Two small things let it answer "is the site up?" itself instead of
// taking the Studio's "refused to connect" for a fault: a short note in front of the prompt, and a read-only pair of
// files in the work folder that the host refreshes while the run goes on:
//
//	.vibechat/preview-status.json   state (stopped | building | ready | failed), the build step, the error
//	.vibechat/preview.log           the last lines of the cargo-dev output (build and site), secrets masked (redact)
//
// Nothing here is the server's: no host path beyond the project's own, no token, no environment. The folder is
// excluded from git (.git/info/exclude) and from the Cargo rebuild fingerprint (cargodev skips .vibechat).
const (
	previewReportDir    = ".vibechat"
	previewReportStatus = "preview-status.json"
	previewReportLog    = "preview.log"
	previewReportEvery  = 3 * time.Second
	previewReportLines  = 150
)

// previewAgentNote is put in front of the prompt of a PublicOrigin project (the stored message stays what the user typed).
const previewAgentNote = "[VibeChat host note] This project's preview runs `cargo run` through the server's cargo-dev (it builds, starts the site, " +
	"and rebuilds when Rust sources or manifests change). The Studio shows it in its own browser window, not in a frame: " +
	"a \"refused to connect\" or blank frame is expected and says nothing about the site. Do not inspect the server binary, " +
	"its ports or the host. To check whether the site is up, read .vibechat/preview-status.json (state, build step, error) and " +
	".vibechat/preview.log (end of the build and site output); the host refreshes both while you work. They are read-only, never edit them.\n\n"

// promptFor is the text the agent gets: the user's message, with the note in front for a PublicOrigin project.
func (h *Host) promptFor(p store.Project, text string) string {
	if h.publicOrigin(p) {
		return previewAgentNote + text
	}
	return text
}

// previewReport renders the two files from the preview's current state.
func (h *Host) previewReport(p store.Project) (statusJSON, log []byte) {
	st := struct {
		Runner    string            `json:"runner"`
		State     string            `json:"state"`
		Status    string            `json:"status"`
		Ready     bool              `json:"ready"`
		Step      string            `json:"step,omitempty"`
		Compiled  int               `json:"compiled,omitempty"`
		Error     string            `json:"error,omitempty"`
		Opens     string            `json:"opens"`
		UpdatedAt string            `json:"updatedAt"`
		Files     map[string]string `json:"files"`
	}{Runner: "cargo-dev", State: "stopped", Status: "stopped", Opens: "in its own window (Studio Preview > Open in new window), not in the Studio frame",
		UpdatedAt: time.Now().UTC().Format(time.RFC3339), Files: map[string]string{"log": previewReportDir + "/" + previewReportLog}}
	var raw string
	if h.opts.Preview != nil {
		ps := h.opts.Preview.Status(p.ID)
		st.Status, st.Ready = ps.Status, ps.Ready
		raw = ps.Log
		if b := ps.Build; b != nil {
			st.State, st.Step, st.Compiled = b.State, redact(b.Step), b.Compiled
		} else if ps.Status != "stopped" {
			st.State = ps.Status
		}
		if ps.Error != "" {
			st.Error = tailText(redact(ps.Error), 1500)
		}
	}
	out, _ := json.MarshalIndent(st, "", "  ")
	lines := strings.Split(strings.TrimRight(redact(raw), "\n"), "\n")
	if len(lines) > previewReportLines {
		lines = lines[len(lines)-previewReportLines:]
	}
	return append(out, '\n'), []byte(strings.Join(lines, "\n") + "\n")
}

func tailText(s string, n int) string {
	if len(s) > n {
		return "…" + s[len(s)-n:]
	}
	return s
}

// writePreviewReport (re)writes the files into dir (the session's work folder). Writes go through os.Root: the agent
// owns this folder and may replace .vibechat with a link, which must not make the host write outside dir.
func (h *Host) writePreviewReport(p store.Project, dir string) error {
	statusJSON, log := h.previewReport(p)
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	if st, err := root.Lstat(previewReportDir); err == nil && !st.IsDir() {
		if err := root.Remove(previewReportDir); err != nil {
			return err
		}
	}
	if err := root.Mkdir(previewReportDir, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	for name, body := range map[string][]byte{previewReportStatus: statusJSON, previewReportLog: log} {
		tmp := previewReportDir + "/." + name + ".tmp"
		_ = root.Remove(tmp)
		f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			return err
		}
		_, werr := f.Write(body)
		cerr := f.Close()
		if werr != nil || cerr != nil {
			_ = root.Remove(tmp)
			return errors.Join(werr, cerr)
		}
		if err := root.Rename(tmp, previewReportDir+"/"+name); err != nil {
			_ = root.Remove(tmp)
			return err
		}
	}
	return excludeFromGit(p.Path, "/"+previewReportDir+"/")
}

// excludeFromGit adds line to the project's .git/info/exclude (local to the repository, never committed) unless it is there.
func excludeFromGit(project, line string) error {
	root, err := os.OpenRoot(project)
	if err != nil {
		return err
	}
	defer root.Close()
	const rel = ".git/info/exclude"
	raw, err := root.ReadFile(rel)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	for _, l := range strings.Split(string(raw), "\n") {
		if strings.TrimSpace(l) == line {
			return nil
		}
	}
	if err := root.MkdirAll(".git/info", 0o755); err != nil {
		return err
	}
	f, err := root.OpenFile(rel, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	sep := ""
	if len(raw) > 0 && !strings.HasSuffix(string(raw), "\n") {
		sep = "\n"
	}
	_, err = f.WriteString(sep + line + "\n")
	return err
}

// keepPreviewReport writes the files now and every few seconds until the returned stop func runs (the run is over); a
// project that is not PublicOrigin gets nothing.
func (h *Host) keepPreviewReport(p store.Project, dir string) (stop func()) {
	if !h.publicOrigin(p) {
		return func() {}
	}
	write := func() {
		if err := h.writePreviewReport(p, dir); err != nil {
			h.opts.Log("preview report: " + err.Error())
		}
	}
	write()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(previewReportEvery)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				write()
			}
		}
	}()
	return func() { cancel(); <-done; write() }
}
