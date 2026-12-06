package host

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/buildytech/vibechat-desktop/server/internal/agenttools"
	"github.com/buildytech/vibechat-desktop/server/internal/buildstate"
	"github.com/buildytech/vibechat-desktop/server/internal/store"
)

// The agent sits in a jail with no ports, no host files and no preview API, and a PublicOrigin project (a Cargo app,
// ADR 0005) shows its preview in a window of its own. Two small things let it answer "is the site up, and was my change
// built?" itself instead of polling or taking the Studio's "refused to connect" for a fault: a short note in front of
// the prompt, and read-only files in the work folder that the host refreshes while the run goes on:
//
//	.vibechat/preview-status.json   the site state and the build state machine (`build`: phase idle | building | ready |
//	                                failed, the build number, the source revision and fingerprint that were built, start
//	                                and finish times, the trimmed compiler error), and a heartbeat that only says the host
//	                                is alive (ADR 0009)
//	.vibechat/build.log             the compiler and generator output of the builds (not the site's output), capped
//	.vibechat/preview.log           PublicOrigin only: the last lines of the dev loop output (build and site), masked
//
// Every project whose template has a dev server gets the status and build.log; secrets are masked (redact) on the way
// out. Nothing here is the server's: no host path beyond the project's own, no token, no environment. The folder is
// excluded from git (.git/info/exclude) and from the dev loops' rebuild fingerprints (they skip .vibechat).
const (
	previewReportDir    = ".vibechat"
	previewReportStatus = "preview-status.json"
	previewReportLog    = "preview.log"
	previewReportBuild  = "build.log"
	previewReportEvery  = 3 * time.Second
	previewReportLines  = 150
	// previewReportBuildMax is how much of the end of build.log the agent's copy holds.
	previewReportBuildMax = 128 << 10
)

// previewAgentNote is put in front of the prompt of a PublicOrigin project (the stored message stays what the user typed).
const previewAgentNote = "[VibeChat host note] This project's preview runs `cargo run` through the server's cargo-dev (it builds, starts the site, " +
	"and rebuilds when Rust sources or manifests change). The Studio shows it in its own browser window, not in a frame: " +
	"a \"refused to connect\" or blank frame is expected and says nothing about the site. Do not inspect the server binary, " +
	"its ports or the host. To check whether the site is up and whether your change was built, read .vibechat/preview-status.json: " +
	"`build.phase` (idle | building | ready | failed), `build.buildId`, `build.upToDate`, `build.error`; `heartbeatAt` only shows the host is alive. " +
	"The compiler output of the builds is in .vibechat/build.log and the site's own output in .vibechat/preview.log. Read these files once " +
	"after a change instead of polling or waiting; they are refreshed every few seconds, read-only, never edit them.\n\n"

// previewAgentNoteDev is the shorter note of a project whose preview is a dev server in the Studio frame (Vite, Go).
const previewAgentNoteDev = "[VibeChat host note] The preview is built by the host from the project folder, not from your work folder: your changes reach it " +
	"when this run ends. Its build result is in .vibechat/preview-status.json (`build.phase` idle | building | ready | failed, `build.buildId`, " +
	"`build.upToDate`, `build.error`; `heartbeatAt` only shows the host is alive) and the compiler output in .vibechat/build.log. " +
	"Read them once after a change instead of polling or waiting; they are read-only, never edit them.\n\n"

// hasDevPreview reports a project whose template has a dev server the host can show (and so a build to report).
func (h *Host) hasDevPreview(p store.Project) bool {
	t, ok := h.template(p.TemplateID)
	return ok && len(t.Dev) > 0 && h.opts.Preview != nil
}

// promptFor is the text the agent gets: the user's message, with a note in front for a project that has a preview.
func (h *Host) promptFor(p store.Project, text string) string {
	text = h.toolchainNote(p) + h.dataNoteFor(p) + text // the offline toolchain (agenttools); where the seed data lives (previewdata.go)
	switch {
	case h.publicOrigin(p):
		return previewAgentNote + text
	case h.hasDevPreview(p):
		return previewAgentNoteDev + text
	}
	return text
}

// toolchainNote is the agent's offline toolchain of a native project (Cargo, Go, or one with its own CSS step), so it
// runs the checks itself instead of searching the disk or asking for network (ADR 0011). "" for other projects.
func (h *Host) toolchainNote(p store.Project) string {
	t, _ := h.template(p.TemplateID)
	cargo, goProj, css, ui8 := t.Tool == "cargo", t.Tool == "go", agenttools.HasCSSStep(p.Path), agenttools.HasUI8PXStep(p.Path)
	if !cargo && !goProj && !css && !ui8 {
		return ""
	}
	goPkg := ""
	if goProj {
		goPkg = agenttools.GoPackage(p.Path)
	}
	return agenttools.Current().NoteWith(cargo, goProj, css, ui8, agenttools.HasTool("make"), agenttools.HasTool("rg"), agenttools.HasTool("node"), goPkg)
}

// previewReport renders the files from the preview's current state: the status JSON, the build log and, for a
// PublicOrigin project, the preview log.
func (h *Host) previewReport(p store.Project, workDir string) (statusJSON, buildLog, log []byte) {
	pub := h.publicOrigin(p)
	now := time.Now().UTC().Format(time.RFC3339)
	st := struct {
		Runner string `json:"runner"`
		State  string `json:"state"`
		Status string `json:"status"`
		Ready  bool   `json:"ready"`
		Step   string `json:"step,omitempty"`
		// Compiled and Error are the older fields; build is the build state machine (buildJSON).
		Compiled int            `json:"compiled,omitempty"`
		Error    string         `json:"error,omitempty"`
		Build    map[string]any `json:"build,omitempty"`
		// Data is the preview database the person can reset from the Studio (previewdata.go): its kind, how many backups
		// exist and the last reset or restore; absent for a project without one.
		Data map[string]any `json:"data,omitempty"`
		// HeartbeatAt moves every few seconds while the host is alive and says nothing about the build; UpdatedAt is its
		// older name, kept for readers that already use it.
		HeartbeatAt string            `json:"heartbeatAt"`
		UpdatedAt   string            `json:"updatedAt"`
		Workspace   map[string]any    `json:"workspace,omitempty"`
		Opens       string            `json:"opens,omitempty"`
		Files       map[string]string `json:"files"`
	}{Runner: "dev server", State: "stopped", Status: "stopped", HeartbeatAt: now, UpdatedAt: now,
		Files: map[string]string{"buildLog": previewReportDir + "/" + previewReportBuild}}
	if pub {
		st.Runner = "cargo-dev"
		st.Opens = "in its own window (Studio Preview > Open in new window), not in the Studio frame"
		st.Files["log"] = previewReportDir + "/" + previewReportLog
	} else if t, ok := h.template(p.TemplateID); ok && t.Runner != "" {
		st.Runner = t.Runner
	}
	if workDir != "" && filepath.Clean(workDir) != filepath.Clean(p.Path) {
		// The preview is built from the project folder (main). The agent works in a git worktree; the host commits and
		// merges it when the run ends, and only then does the dev loop see the change.
		st.Workspace = map[string]any{"worktree": true, "previewBuildsFrom": "the project folder (main branch)",
			"yourChanges": "reach the preview when this run ends: the host commits your worktree and merges it into main, then the build runs"}
	}
	st.Data = h.dataSummary(p)
	var raw string
	if h.opts.Preview != nil {
		ps := h.opts.Preview.Status(p.ID)
		st.Status, st.Ready = ps.Status, ps.Ready
		raw = ps.Log
		if b := ps.Build; b != nil {
			st.State, st.Step, st.Compiled = b.State, redact(b.Step), b.Compiled
			st.Build = buildJSON(b, false)
			if b.Tracked != nil && b.Tracked.Runner != "" {
				st.Runner = b.Tracked.Runner
			}
		} else if ps.Status != "stopped" {
			st.State = ps.Status
		}
		if ps.Error != "" {
			st.Error = tailText(redact(ps.Error), 1500)
		}
	}
	out, _ := json.MarshalIndent(st, "", "  ")
	bl := redact(buildstate.ReadLog(p.Path, previewReportBuildMax))
	if strings.TrimSpace(bl) == "" {
		bl = "(no build output yet)\n"
	}
	lines := strings.Split(strings.TrimRight(redact(raw), "\n"), "\n")
	if len(lines) > previewReportLines {
		lines = lines[len(lines)-previewReportLines:]
	}
	return append(out, '\n'), []byte(bl), []byte(strings.Join(lines, "\n") + "\n")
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
	statusJSON, buildLog, log := h.previewReport(p, dir)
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
	files := map[string][]byte{previewReportStatus: statusJSON, previewReportBuild: buildLog}
	if h.publicOrigin(p) {
		files[previewReportLog] = log
	}
	for name, body := range files {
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
// project with no dev server to report on gets nothing.
func (h *Host) keepPreviewReport(p store.Project, dir string) (stop func()) {
	if !h.publicOrigin(p) && !h.hasDevPreview(p) {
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
