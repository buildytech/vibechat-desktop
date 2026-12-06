package host

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/buildytech/vibechat-desktop/server/internal/buildstate"
)

// devEnv is a host with a dev-server (Vite-like, not PublicOrigin) template next to the mini one.
func devEnv(t *testing.T, fp *fakePreview, worktrees bool) testEnv {
	t.Helper()
	e := newEnv(t, pinnedSeam(t), worktrees)
	svelte := miniTemplate
	svelte.ID, svelte.Name, svelte.Runner, svelte.Dev = "svelte", "Svelte", "vite-bun", []string{"vite"}
	e.host.opts.Templates = append(e.host.opts.Templates, svelte)
	e.host.opts.Preview = fp
	return e
}

func devProject(t *testing.T, e testEnv) map[string]any {
	t.Helper()
	code, out := call(t, e.host, "POST", "/projects", map[string]any{"name": "site", "templateId": "svelte"})
	if code != 201 {
		t.Fatalf("create: %d %v", code, out)
	}
	return out["project"].(map[string]any)
}

func tracked(phase buildstate.Phase) *buildstate.State {
	return &buildstate.State{Runner: "vite", Phase: phase, BuildID: 4, SourceRevision: "0123456789ab", SourceFingerprint: "aaaa",
		StartedAt: "2026-12-06T12:00:00Z", FinishedAt: "2026-12-06T12:00:05Z", DurationMs: 5000,
		LastGood: &buildstate.Good{BuildID: 3, SourceFingerprint: "bbbb", FinishedAt: "2026-12-06T11:00:00Z"}}
}

func TestStatusCarriesTheBuildStateMachine(t *testing.T) {
	tr := tracked(buildstate.Failed)
	tr.Error = "error: Expected whitespace token=abc123"
	fp := &fakePreview{st: PreviewStatus{Status: "running", Ready: true, URL: "http://x/",
		Build: &PreviewBuild{State: "failed", Tracked: tr, CurrentFingerprint: "cccc"}}}
	e := devEnv(t, fp, false)
	pid := devProject(t, e)["id"].(string)
	_, st := call(t, e.host, "GET", "/projects/"+pid+"/status", nil)
	b, _ := st["build"].(map[string]any)
	if b["phase"] != "failed" || b["buildId"].(float64) != 4 || b["sourceRevision"] != "0123456789ab" || b["sourceFingerprint"] != "aaaa" ||
		b["currentSourceFingerprint"] != "cccc" || b["upToDate"] != false || b["buildStartedAt"] != "2026-12-06T12:00:00Z" ||
		b["buildFinishedAt"] != "2026-12-06T12:00:05Z" || b["durationMs"].(float64) != 5000 || b["runner"] != "vite" {
		t.Fatalf("build: %v", b)
	}
	if e, _ := b["error"].(string); !strings.Contains(e, "Expected whitespace") || strings.Contains(e, "abc123") {
		t.Fatalf("the error is trimmed and masked: %q", e)
	}
	if lg, _ := b["lastGood"].(map[string]any); lg["buildId"].(float64) != 3 {
		t.Fatalf("lastGood: %v", b["lastGood"])
	}
	// The same build as the sources on disk: up to date.
	fp.st.Build.CurrentFingerprint = "aaaa"
	_, st = call(t, e.host, "GET", "/projects/"+pid+"/status", nil)
	if b, _ := st["build"].(map[string]any); b["upToDate"] != true {
		t.Fatalf("build: %v", b)
	}
}

func TestDevServerProjectGetsTheShortNoteAndTheFiles(t *testing.T) {
	tr := tracked(buildstate.Failed)
	tr.Error = "error: Expected whitespace\nplugin: vite-plugin-svelte:compile"
	fp := &fakePreview{st: PreviewStatus{Status: "running", Ready: true, URL: "http://x/",
		Build: &PreviewBuild{State: "failed", Step: "Checking modules", Tracked: tr, CurrentFingerprint: "aaaa"}}}
	e := devEnv(t, fp, true)
	p := devProject(t, e)
	pid := p["id"].(string)
	proj, _ := e.host.opts.Store.Project(pid)
	// The dev loop's log in the project folder: the agent's copy is that file, secrets masked.
	rec := buildstate.New(proj.Path, "vite", nil)
	rec.Begin("start")
	rec.Line("[vite] Internal server error: Expected whitespace")
	rec.Line("APP_KEY=base64:AAAAAAAAAAAAAAAAAAAAAAAA")
	rec.Fail("x")

	_, s := call(t, e.host, "POST", "/projects/"+pid+"/agent/sessions", nil)
	sid := s["session"].(map[string]any)["id"].(string)
	if code, out := prompt(t, e, pid, sid, "peek"); code != 200 || out["status"] != "idle" {
		t.Fatalf("%d %v", code, out)
	}
	got := e.agent.prompts[0]
	if !strings.HasPrefix(got, "[VibeChat host note]") || !strings.Contains(got, "build.phase") || !strings.Contains(got, "build.log") ||
		!strings.Contains(got, "when this run ends") || strings.Contains(got, "cargo") || !strings.HasSuffix(got, "\n\npeek") {
		t.Fatalf("prompt: %q", got)
	}
	var status map[string]any
	if err := json.Unmarshal([]byte(e.agent.peeked[".vibechat/preview-status.json"]), &status); err != nil {
		t.Fatalf("status file: %v\n%s", err, e.agent.peeked[".vibechat/preview-status.json"])
	}
	b, _ := status["build"].(map[string]any)
	if b["phase"] != "failed" || b["buildId"].(float64) != 4 || b["sourceRevision"] != "0123456789ab" || b["upToDate"] != true ||
		b["buildStartedAt"] == nil || b["buildFinishedAt"] == nil || !strings.Contains(b["error"].(string), "plugin: vite-plugin-svelte:compile") {
		t.Fatalf("build in the status file: %v", b)
	}
	if status["runner"] != "vite" || status["state"] != "failed" || status["workspace"] == nil {
		t.Fatalf("status file: %v", status)
	}
	if status["preview.log"] != nil || e.agent.peeked[".vibechat/preview.log"] != "" {
		t.Fatalf("a dev-server project gets no preview.log: %q", e.agent.peeked[".vibechat/preview.log"])
	}
	bl := e.agent.peeked[".vibechat/build.log"]
	if !strings.Contains(bl, "Internal server error: Expected whitespace") || strings.Contains(bl, "AAAAAAAAAAAA") || !strings.Contains(bl, "=== build #1 failed") {
		t.Fatalf("build.log (masked copy of the host's): %s", bl)
	}
}

// The heartbeat is its own field: it moves while nothing is built, and the build timestamps do not move with it.
func TestHeartbeatIsNotTheBuildTime(t *testing.T) {
	tr := tracked(buildstate.Ready)
	fp := &fakePreview{st: PreviewStatus{Status: "running", Ready: true, Build: &PreviewBuild{State: "ready", Tracked: tr, CurrentFingerprint: "aaaa"}}}
	e := devEnv(t, fp, false)
	proj := mustStored(t, e, devProject(t, e)["id"].(string))
	read := func() (hb, upd string, build map[string]any) {
		raw, _, _ := e.host.previewReport(proj, proj.Path)
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		return m["heartbeatAt"].(string), m["updatedAt"].(string), m["build"].(map[string]any)
	}
	hb1, upd1, b1 := read()
	time.Sleep(1100 * time.Millisecond)
	hb2, upd2, b2 := read()
	if hb1 == hb2 || hb1 != upd1 || hb2 != upd2 {
		t.Fatalf("heartbeat %s -> %s, updatedAt %s -> %s", hb1, hb2, upd1, upd2)
	}
	if b1["buildStartedAt"] != b2["buildStartedAt"] || b1["buildFinishedAt"] != b2["buildFinishedAt"] || b1["buildStartedAt"] != "2026-12-06T12:00:00Z" {
		t.Fatalf("build times moved with the heartbeat: %v %v", b1, b2)
	}
}

func TestWorktreeRunTellsWhereTheChangeIsBuilt(t *testing.T) {
	fp := &fakePreview{st: PreviewStatus{Status: "running", Build: &PreviewBuild{State: "ready", Tracked: tracked(buildstate.Ready)}}}
	e := devEnv(t, fp, true)
	proj := mustStored(t, e, devProject(t, e)["id"].(string))
	work := t.TempDir()
	raw, _, _ := e.host.previewReport(proj, work)
	if !strings.Contains(string(raw), `"previewBuildsFrom": "the project folder (main branch)"`) || !strings.Contains(string(raw), "when this run ends") {
		t.Fatalf("worktree: %s", raw)
	}
	raw, _, _ = e.host.previewReport(proj, proj.Path)
	if strings.Contains(string(raw), "workspace") {
		t.Fatalf("the agent works in the project folder itself: %s", raw)
	}
}

func TestNoNoteWithoutADevServer(t *testing.T) {
	e := devEnv(t, &fakePreview{st: PreviewStatus{Status: "stopped"}}, false)
	pid := mustProject(t, e, "mini")["id"].(string) // the mini template has no dev server
	_, s := call(t, e.host, "POST", "/projects/"+pid+"/agent/sessions", nil)
	if code, _ := prompt(t, e, pid, s["session"].(map[string]any)["id"].(string), "peek"); code != 200 {
		t.Fatal(code)
	}
	if got := e.agent.prompts[0]; !strings.HasPrefix(got, "[VibeChat host note] Network: your shell has no network") || !strings.HasSuffix(got, "\n\npeek") ||
		strings.Contains(got, "preview-status") || e.agent.peeked[".vibechat/preview-status.json"] != "" {
		t.Fatalf("prompt %q, files %q", e.agent.prompts[0], e.agent.peeked)
	}
}

func TestBuildLogCopyIsTheEndOfTheHostLog(t *testing.T) {
	e := devEnv(t, &fakePreview{st: PreviewStatus{Status: "stopped"}}, false)
	proj := mustStored(t, e, devProject(t, e)["id"].(string))
	if _, bl, _ := e.host.previewReport(proj, proj.Path); string(bl) != "(no build output yet)\n" {
		t.Fatalf("no log yet: %q", bl)
	}
	rec := buildstate.New(proj.Path, "vite", nil)
	rec.Begin("start")
	for i := 0; i < 5000; i++ {
		rec.Line(strings.Repeat("z", 60))
	}
	rec.Line("the last line")
	rec.Succeed()
	_, bl, _ := e.host.previewReport(proj, proj.Path)
	// The ready line includes the duration of Succeed, which is 0.0s when the log is short and can be 0.1s in CI.
	if len(bl) > previewReportBuildMax || !strings.Contains(string(bl), "the last line") || !strings.Contains(string(bl), "=== build #1 ready after ") {
		t.Fatalf("copy is %d bytes (cap %d), tail %q", len(bl), previewReportBuildMax, string(bl[max(0, len(bl)-80):]))
	}
	if _, err := os.Stat(filepath.Join(proj.Path, ".vibechat", "build.log")); err != nil {
		t.Fatal(err)
	}
}

// The dev loops write .vibechat/build-state.json and build.log in the project folder: starting the preview keeps them out
// of git, so the host's "Studio edits" commit never picks them up.
func TestStartingThePreviewKeepsTheBuildFilesOutOfGit(t *testing.T) {
	e := devEnv(t, &fakePreview{st: PreviewStatus{Status: "starting"}}, false)
	e.host.opts.Templates[len(e.host.opts.Templates)-1].Tool = "none"
	pid := devProject(t, e)["id"].(string)
	proj := mustStored(t, e, pid)
	if code, out := call(t, e.host, "POST", "/projects/"+pid+"/ensure", map[string]any{}); code != 200 {
		t.Fatalf("ensure: %d %v", code, out)
	}
	rec := buildstate.New(proj.Path, "vite", nil)
	rec.Begin("start")
	rec.Line("hello")
	rec.Succeed()
	if out, err := exec.Command("git", "-C", proj.Path, "status", "--porcelain", "--untracked-files=all").CombinedOutput(); err != nil || strings.Contains(string(out), ".vibechat") {
		t.Fatalf("git sees the build files: %v\n%s", err, out)
	}
}
