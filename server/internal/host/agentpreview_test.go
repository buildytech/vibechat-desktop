package host

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/buildytech/vibechat-desktop/server/internal/store"
	"github.com/buildytech/vibechat-desktop/server/internal/templates"
)

// fakePreview answers a fixed state (the preview package is tested on its own).
type fakePreview struct{ st PreviewStatus }

func (f *fakePreview) Ensure(string, string, templates.Profile) (PreviewStatus, error) {
	return f.st, nil
}
func (f *fakePreview) Status(string) PreviewStatus             { return f.st }
func (f *fakePreview) Grant(string) (string, time.Time, error) { return "", time.Time{}, nil }
func (f *fakePreview) Stop(string)                             {}
func (f *fakePreview) StopAll()                                {}

// cargoEnv is a host with a PublicOrigin (Cargo-like) template next to the mini one.
func cargoEnv(t *testing.T, fp *fakePreview) testEnv {
	t.Helper()
	e := newEnv(t, pinnedSeam(t), true)
	rust := miniTemplate
	rust.ID, rust.Name, rust.PublicOrigin = "rust", "Rust", true
	e.host.opts.Templates = append(e.host.opts.Templates, rust)
	e.host.opts.Preview = fp
	return e
}

func rustProject(t *testing.T, e testEnv) map[string]any {
	t.Helper()
	code, out := call(t, e.host, "POST", "/projects", map[string]any{"name": "site", "templateId": "rust"})
	if code != 201 {
		t.Fatalf("create: %d %v", code, out)
	}
	return out["project"].(map[string]any)
}

func TestPublicOriginIsOnProjectAndStatus(t *testing.T) {
	fp := &fakePreview{st: PreviewStatus{Status: "starting", URL: "http://x.preview.localhost:1/",
		Build: &PreviewBuild{State: "failed", Step: "cargo build", Compiled: 7, Log: "error: token=abc123 bad\nerror: could not compile `site`"}}}
	e := cargoEnv(t, fp)
	p := rustProject(t, e)
	if p["public_origin"] != true {
		t.Fatalf("project json: %v", p)
	}
	if m := mustProject(t, e, "plain"); m["public_origin"] != false {
		t.Fatalf("a Vite project is not PublicOrigin: %v", m)
	}
	_, st := call(t, e.host, "GET", "/projects/"+p["id"].(string)+"/status", nil)
	if st["publicOrigin"] != true {
		t.Fatalf("status json: %v", st)
	}
	b, _ := st["build"].(map[string]any)
	if b["state"] != "failed" || b["compiled"].(float64) != 7 || strings.Contains(mustJSON(st), "abc123") || !strings.Contains(b["log"].(string), "could not compile") {
		t.Fatalf("build: %v", st)
	}
	// A project that is not PublicOrigin reports the build too (the fake answers the same state for every project), but
	// not the site's raw log, which stays a PublicOrigin matter.
	_, plain := call(t, e.host, "GET", "/projects/"+mustProject(t, e, "other")["id"].(string)+"/status", nil)
	if pb, _ := plain["build"].(map[string]any); plain["publicOrigin"] != false || pb["state"] != "failed" || pb["log"] != nil {
		t.Fatalf("plain status: %v", plain)
	}
}

func TestStatusShowsAnOpenImport(t *testing.T) {
	e := cargoEnv(t, &fakePreview{st: PreviewStatus{Status: "stopped"}})
	id := rustProject(t, e)["id"].(string)
	pr := e.host.beginProgress(id)
	pr.Phase("build")
	w := newLineWriter(pr.Line)
	_, _ = w.Write([]byte("   Compiling libc v0.2.1\r   Compiling serde v1.0.2\n  Compiling site v0.1.0 (/x)\n"))
	_, st := call(t, e.host, "GET", "/projects/"+id+"/status", nil)
	s, _ := st["setup"].(map[string]any)
	if s["phase"] != "build" || s["compiled"].(float64) != 3 || !strings.HasPrefix(s["line"].(string), "Compiling site") {
		t.Fatalf("setup: %v", st)
	}
	e.host.endProgress(id, pr)
	if _, st := call(t, e.host, "GET", "/projects/"+id+"/status", nil); st["setup"] != nil {
		t.Fatalf("setup stays after the import: %v", st)
	}
}

func TestAgentGetsTheNoteAndTheLiveReport(t *testing.T) {
	fp := &fakePreview{st: PreviewStatus{Status: "starting", Build: &PreviewBuild{State: "building", Step: "Compiling serde v1.0.2", Compiled: 41},
		Log: "$ cargo build\n   Compiling serde v1.0.2\nAPP_KEY=base64:AAAAAAAAAAAAAAAAAAAAAAAA\nGET /admin Authorization: Bearer abc.def.ghi\n"}}
	e := cargoEnv(t, fp)
	pid := rustProject(t, e)["id"].(string)
	_, s := call(t, e.host, "POST", "/projects/"+pid+"/agent/sessions", nil)
	sid := s["session"].(map[string]any)["id"].(string)
	if code, out := prompt(t, e, pid, sid, "peek"); code != 200 || out["status"] != "idle" {
		t.Fatalf("%d %v", code, out)
	}
	if len(e.agent.prompts) != 1 || !strings.HasPrefix(e.agent.prompts[0], "[VibeChat host note]") || !strings.Contains(e.agent.prompts[0], "preview-status.json") ||
		!strings.HasSuffix(e.agent.prompts[0], "\n\npeek") {
		t.Fatalf("prompt: %q", e.agent.prompts)
	}
	got := e.agent.peeked[".vibechat/preview-status.json"]
	if !strings.Contains(got, `"state": "building"`) || !strings.Contains(got, `"compiled": 41`) || !strings.Contains(got, "own window") {
		t.Fatalf("status file: %s", got)
	}
	log := e.agent.peeked[".vibechat/preview.log"]
	if !strings.Contains(log, "Compiling serde") || strings.Contains(log, "AAAAAAAAAAAA") || strings.Contains(log, "abc.def.ghi") {
		t.Fatalf("log file (secrets must be masked): %s", log)
	}
	// The user's message is what they typed; the files never reach git (main stays clean).
	_, tx := call(t, e.host, "GET", "/projects/"+pid+"/agent/sessions/"+sid+"/messages", nil)
	if first := tx["messages"].([]any)[0].(map[string]any)["content"]; first != "peek" {
		t.Fatalf("stored message: %q", first)
	}
	proj, _ := e.host.opts.Store.Project(pid)
	files, _ := exec.Command("git", "-C", proj.Path, "ls-files").Output()
	if strings.Contains(string(files), ".vibechat") {
		t.Fatalf("the report was committed:\n%s", files)
	}
	// A project that is not PublicOrigin gets neither the preview note nor the files; the no-network note goes to every
	// project (the host notes of the harness, ADR 0014).
	m := mustProject(t, e, "plain")["id"].(string)
	_, s2 := call(t, e.host, "POST", "/projects/"+m+"/agent/sessions", nil)
	if code, _ := prompt(t, e, m, s2["session"].(map[string]any)["id"].(string), "alpha"); code != 200 {
		t.Fatal(code)
	}
	if last := e.agent.prompts[len(e.agent.prompts)-1]; !strings.HasPrefix(last, "[VibeChat host note] Network: your shell has no network") ||
		!strings.HasSuffix(last, "\n\nalpha") || strings.Contains(last, "preview") {
		t.Fatalf("plain prompt: %q", last)
	}
}

func TestReportWritesStayInsideTheWorkFolder(t *testing.T) {
	e := cargoEnv(t, &fakePreview{st: PreviewStatus{Status: "stopped"}})
	pid := rustProject(t, e)["id"].(string)
	proj, _ := e.host.opts.Store.Project(pid)
	work, outside := t.TempDir(), t.TempDir()
	if err := os.Symlink(outside, filepath.Join(work, ".vibechat")); err != nil {
		t.Skip("no symlinks here")
	}
	if err := e.host.writePreviewReport(proj, work); err != nil {
		t.Fatal(err)
	}
	if ents, _ := os.ReadDir(outside); len(ents) != 0 {
		t.Fatalf("the host wrote through the agent's link: %v", ents)
	}
	if b, err := os.ReadFile(filepath.Join(work, ".vibechat", "preview-status.json")); err != nil || !strings.Contains(string(b), `"state": "stopped"`) {
		t.Fatalf("status file: %v %s", err, b)
	}
	// a file link inside .vibechat is replaced, not followed
	target := filepath.Join(outside, "victim")
	_ = os.Remove(filepath.Join(work, ".vibechat", "preview.log"))
	if err := os.Symlink(target, filepath.Join(work, ".vibechat", "preview.log")); err != nil {
		t.Fatal(err)
	}
	if err := e.host.writePreviewReport(store.Project{ID: pid, TemplateID: "rust", Path: proj.Path}, work); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(target); err == nil {
		t.Fatal("the host followed a file link")
	}
	if ex, _ := os.ReadFile(filepath.Join(proj.Path, ".git", "info", "exclude")); strings.Count(string(ex), "/.vibechat/") != 1 {
		t.Fatalf("exclude: %q", ex)
	}
}

func TestRedact(t *testing.T) {
	for in, banned := range map[string]string{
		"password=hunter2 next":                         "hunter2",
		`{"token": "s3cr3t-value"}`:                     "s3cr3t-value",
		"Authorization: Bearer eyJhbGciOi.abc.def":      "eyJhbGciOi",
		"GET /?__buildy_grant=0123abcd HTTP/1.1":        "0123abcd",
		"APP_KEY=base64:QUJDREVGR0hJSktMTU5PUFFSU1RVVg": "QUJDREVG",
		"key xai-ABCDEFGHIJKLMNOPQRSTUVWXYZ0123":        "ABCDEFGHIJ",
		"id " + strings.Repeat("a1", 25):                strings.Repeat("a1", 25),
	} {
		if out := redact(in); strings.Contains(out, banned) {
			t.Errorf("redact(%q) = %q", in, out)
		}
	}
	keep := "   Compiling serde v1.0.200\nerror[E0433]: failed to resolve in /var/lib/vibechat/projects/site/src/main.rs:12"
	if redact(keep) != keep {
		t.Errorf("a build line was changed: %q", redact(keep))
	}
}

func TestHiddenFromTheTree(t *testing.T) {
	if !hiddenDirs[".vibechat"] {
		t.Fatal(".vibechat shows in the file tree")
	}
}

func mustStored(t *testing.T, e testEnv, id string) store.Project {
	t.Helper()
	p, err := e.host.opts.Store.Project(id)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// A Cargo project's agent also gets the offline toolchain note (ADR 0011): no network, what is on PATH, run the checks
// itself, the host runs the CSS step. A plain Vite project does not.
func TestCargoAgentGetsTheToolchainNote(t *testing.T) {
	fp := &fakePreview{st: PreviewStatus{Status: "running", Ready: true}}
	e := cargoEnv(t, fp)
	for i := range e.host.opts.Templates {
		if e.host.opts.Templates[i].ID == "rust" {
			e.host.opts.Templates[i].Tool = "cargo"
		}
	}
	pid := rustProject(t, e)["id"].(string)
	proj, _ := e.host.opts.Store.Project(pid)
	if err := os.MkdirAll(filepath.Join(proj.Path, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proj.Path, "scripts", "css.sh"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	got := e.host.promptFor(proj, "hello")
	if !strings.HasPrefix(got, "[VibeChat host note] This project's preview runs `cargo run` through the server's cargo-dev") ||
		!strings.Contains(got, "Network: your shell has no network") || !strings.HasSuffix(got, "\n\nhello") {
		t.Fatalf("prompt: %q", got)
	}
	for _, want := range []string{"needs no network", "do not search the disk", "cargo", "scripts/css.sh", "CSS step"} {
		if !strings.Contains(got, want) {
			t.Errorf("toolchain note lacks %q: %q", want, got)
		}
	}
	m := mustProject(t, e, "plain")["id"].(string)
	plain, _ := e.host.opts.Store.Project(m)
	if got := e.host.toolchainNote(plain); got != "" {
		t.Fatalf("a Vite project got a toolchain note: %q", got)
	}
}

// A Go project's toolchain note follows the detected layout: root main.go (fastygo/laravel-starter) is
// `go build -o site .` and `go run . dev --preset`, not ./cmd/site; the PocketBase templ path stays ./cmd/site.
func TestGoAgentGetsTheLayoutToolchainNote(t *testing.T) {
	fp := &recPreview{fakePreview: fakePreview{st: PreviewStatus{Status: "running", Ready: true}}}
	e := dataEnv(t, fp)
	lid, ldir := dataProject(t, e, "go")
	if err := os.WriteFile(filepath.Join(ldir, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(ldir, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ldir, "scripts", "css.sh"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ldir, "scripts", "ui8px.sh"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	lproj, _ := e.host.opts.Store.Project(lid)
	got := e.host.toolchainNote(lproj)
	for _, want := range []string{"needs no network", "go build -o site .", "go run . dev --preset", "storage/app", "scripts/css.sh", "ui8px 0.5.0"} {
		if !strings.Contains(got, want) {
			t.Errorf("root main.go note lacks %q: %q", want, got)
		}
	}
	if strings.Contains(got, "go build -o site ./cmd/site") || strings.Contains(got, "pb_data") {
		t.Fatalf("root main.go note uses the PocketBase path: %q", got)
	}

	gid, gdir := dataProject(t, e, "gotempl")
	if err := os.MkdirAll(filepath.Join(gdir, "cmd", "site"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gdir, "cmd", "site", "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gproj, _ := e.host.opts.Store.Project(gid)
	got = e.host.toolchainNote(gproj)
	for _, want := range []string{"go build -o site ./cmd/site", "site dev --http", "pb_data"} {
		if !strings.Contains(got, want) {
			t.Errorf("templ note lacks %q: %q", want, got)
		}
	}
	if strings.Contains(got, "storage/app") || strings.Contains(got, "go run . dev") {
		t.Fatalf("templ note uses the laravel-starter path: %q", got)
	}
}
