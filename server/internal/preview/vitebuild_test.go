package preview

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/buildytech/vibechat-desktop/server/internal/buildstate"
)

// fakeVite answers like a Vite dev server: the page, the modules it imports (rewritten to absolute /src paths), and a
// 500 error page (the overlay carries the error as JSON) for a module that fails to transform.
type fakeVite struct {
	mu     sync.Mutex
	broken map[string]string // path -> message
	hits   []string
}

const viteOverlay = `
        <!DOCTYPE html>
        <html lang="en">
          <head>
            <script type="module">
              const error = {"message":"%s","stack":"","id":"/p/src/a.ts","frame":" 1 | export const a = \u003c\n     ^","plugin":"vite-plugin-svelte:compile"}
              try {} catch {}
            </script>
          </head>
        </html>`

func (f *fakeVite) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.hits = append(f.hits, r.URL.Path)
	msg, bad := f.broken[r.URL.Path]
	f.mu.Unlock()
	if bad {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(strings.Replace(viteOverlay, "%s", msg, 1)))
		return
	}
	switch r.URL.Path {
	case "/":
		w.Header().Set("content-type", "text/html")
		_, _ = w.Write([]byte(`<html><head><script type="module" src="/@vite/client"></script><script type="module" src="/src/main.ts"></script></head></html>`))
	case "/src/main.ts":
		w.Header().Set("content-type", "text/javascript")
		_, _ = w.Write([]byte(`import { mount } from "/node_modules/.vite/deps/svelte.js?v=1";
import "/src/app.css";
import App from "/src/App.svelte";
import("/src/lib/lazy.ts");`))
	case "/src/App.svelte":
		w.Header().Set("content-type", "text/javascript")
		_, _ = w.Write([]byte(`import A from "/src/lib/a.ts";
import "/src/App.svelte?svelte&type=style&lang.css";
import "https://cdn.example.com/x.js";`))
	case "/src/lib/a.ts", "/src/lib/lazy.ts":
		w.Header().Set("content-type", "text/javascript")
		_, _ = w.Write([]byte(`export const a = 1`))
	case "/src/app.css", "/src/App.svelte?svelte&type=style&lang.css":
		w.Header().Set("content-type", "text/css")
		_, _ = w.Write([]byte(`body{}`))
	default:
		http.NotFound(w, r)
	}
}

func newWatch(t *testing.T, f *fakeVite) (*viteWatch, string) {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	rec := buildstate.New(dir, "vite", func() string { return viteFingerprint(dir) })
	return &viteWatch{dir: dir, base: srv.URL, rec: rec, client: srv.Client(), poll: 20 * time.Millisecond}, dir
}

func TestCrawlWalksTheModuleGraphAndRecordsReadyThenFailedThenReady(t *testing.T) {
	f := &fakeVite{broken: map[string]string{}}
	v, dir := newWatch(t, f)

	v.rec.Begin("Starting the dev server")
	v.crawl(context.Background())
	st := v.rec.State()
	if st.Phase != buildstate.Ready || st.BuildID != 1 || st.Compiled != 7 || st.LastGood == nil {
		t.Fatalf("ready: %+v", st)
	}
	// Local modules were asked for; dependencies, Vite's client and other origins were not.
	f.mu.Lock()
	hits := strings.Join(f.hits, " ")
	f.mu.Unlock()
	for _, want := range []string{"/src/main.ts", "/src/App.svelte", "/src/lib/a.ts", "/src/lib/lazy.ts", "/src/app.css"} {
		if !strings.Contains(hits, want) {
			t.Errorf("never asked for %s: %s", want, hits)
		}
	}
	if strings.Contains(hits, "node_modules") || strings.Contains(hits, "@vite") || strings.Contains(hits, "cdn.example") {
		t.Errorf("walked a dependency: %s", hits)
	}

	// A module that fails to transform fails the build with the dev server's own message and code frame.
	f.mu.Lock()
	f.broken["/src/lib/a.ts"] = "Expected identifier\\nhttps://svelte.dev/e/x"
	f.mu.Unlock()
	v.rec.Begin("Checking the changed sources")
	v.crawl(context.Background())
	st = v.rec.State()
	if st.Phase != buildstate.Failed || st.BuildID != 2 || !strings.HasPrefix(st.Error, "error: Expected identifier") || !strings.Contains(st.Error, "plugin: vite-plugin-svelte:compile") ||
		!strings.Contains(st.Error, "export const a = <") || st.LastGood == nil || st.LastGood.BuildID != 1 {
		t.Fatalf("failed: %+v", st)
	}
	if log := buildstate.ReadLog(dir, 1<<20); !strings.Contains(log, "[host check] /src/lib/a.ts answered 500: error: Expected identifier") || !strings.Contains(log, "=== build #2 failed") {
		t.Fatalf("build.log:\n%s", log)
	}

	f.mu.Lock()
	delete(f.broken, "/src/lib/a.ts")
	f.mu.Unlock()
	v.rec.Begin("Checking the changed sources")
	v.crawl(context.Background())
	if st = v.rec.State(); st.Phase != buildstate.Ready || st.BuildID != 3 || st.Error != "" || st.LastGood.BuildID != 3 {
		t.Fatalf("fixed: %+v", st)
	}
}

func TestCrawlStopsAtThreeErrorsAndAMissingFileIsNotAFailure(t *testing.T) {
	f := &fakeVite{broken: map[string]string{"/src/app.css": "css one", "/src/lib/a.ts": "ts two", "/src/lib/lazy.ts": "ts three", "/src/App.svelte": "svelte four"}}
	v, _ := newWatch(t, f)
	v.rec.Begin("x")
	v.crawl(context.Background())
	st := v.rec.State()
	if st.Phase != buildstate.Failed || strings.Count(st.Error, "error: ") > viteMaxErrors {
		t.Fatalf("%+v", st)
	}
	// A 404 for a file the page links to is noted, not a failed build.
	f2 := &fakeVite{broken: map[string]string{}}
	v2, dir2 := newWatch(t, f2)
	v2.rec.Begin("x")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			w.Header().Set("content-type", "text/html")
			_, _ = w.Write([]byte(`<script type="module" src="/src/gone.ts"></script>`))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	v2.base = srv.URL
	v2.crawl(context.Background())
	if st := v2.rec.State(); st.Phase != buildstate.Ready {
		t.Fatalf("404: %+v", st)
	}
	if log := buildstate.ReadLog(dir2, 1<<20); !strings.Contains(log, "/src/gone.ts answered 404") {
		t.Fatalf("build.log:\n%s", log)
	}
}

func TestViteErrorTextReadsTheOverlayAndFallsBack(t *testing.T) {
	body := []byte(strings.Replace(viteOverlay, "%s", `/p/src/App.svelte:15:9 Expected whitespace\nhttps://svelte.dev/e/expected_whitespace`, 1))
	got := viteErrorText(body)
	if !strings.HasPrefix(got, "error: /p/src/App.svelte:15:9 Expected whitespace\nhttps://svelte.dev/e/expected_whitespace\nplugin: vite-plugin-svelte:compile\n") {
		t.Fatalf("%q", got)
	}
	if got := viteErrorText([]byte("  plain failure  ")); got != "error: plain failure" {
		t.Fatalf("%q", got)
	}
	if got := viteErrorText(nil); !strings.Contains(got, "no message") {
		t.Fatalf("%q", got)
	}
}

// run: the first check once the dev server answers, then a build after every settled change to the sources, and none for
// a change in node_modules or .vibechat.
func TestWatchBuildsAfterASettledChangeOnly(t *testing.T) {
	f := &fakeVite{broken: map[string]string{}}
	v, dir := newWatch(t, f)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	v.rec.Begin("Starting the dev server")
	go func() { v.run(ctx, func(context.Context) bool { return true }); close(done) }()
	defer func() { cancel(); <-done }()
	waitBuild := func(id int, phase buildstate.Phase) buildstate.State {
		t.Helper()
		for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			if st := v.rec.State(); st.BuildID == id && st.Phase == phase {
				return st
			}
		}
		t.Fatalf("want build %d %s, have %+v", id, phase, v.rec.State())
		return buildstate.State{}
	}
	first := waitBuild(1, buildstate.Ready)

	for _, ignored := range []string{"node_modules/x/index.js", ".vibechat/note.txt", "dist/out.js"} {
		p := filepath.Join(dir, ignored)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		_ = os.WriteFile(p, []byte("x"), 0o644)
	}
	time.Sleep(300 * time.Millisecond)
	if st := v.rec.State(); st.BuildID != 1 {
		t.Fatalf("a change in node_modules, .vibechat or dist started a build: %+v", st)
	}

	f.mu.Lock()
	f.broken["/src/lib/a.ts"] = "bad edit"
	f.mu.Unlock()
	_ = os.MkdirAll(filepath.Join(dir, "src/lib"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "src/lib/a.ts"), []byte("export const a ="), 0o644)
	failed := waitBuild(2, buildstate.Failed)
	if failed.SourceFingerprint == first.SourceFingerprint || !strings.Contains(failed.Error, "bad edit") {
		t.Fatalf("failed: %+v", failed)
	}
	f.mu.Lock()
	delete(f.broken, "/src/lib/a.ts")
	f.mu.Unlock()
	_ = os.WriteFile(filepath.Join(dir, "src/lib/a.ts"), []byte("export const a = 2"), 0o644)
	waitBuild(3, buildstate.Ready)
}

// The Manager: a Vite-runner preview gets the host's own recorder (the fake dev server answers a plain page, so the check
// has one module), its state shows in Status with the fingerprint of the sources on disk, and a stale state file from an
// earlier run is not taken for this one.
func TestManagerReportsTheBuildOfAViteRunner(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "index.html"), []byte("x"), 0o644)
	stale := buildstate.New(dir, "vite", nil)
	stale.Begin("old")
	stale.Succeed()

	m := New(func(s string) { t.Log(s) })
	t.Cleanup(m.StopAll)
	prof := fakeProfile()
	prof.Runner = "vite-bun"
	if _, err := m.Ensure("v1", dir, prof); err != nil {
		t.Fatal(err)
	}
	var st = m.Status("v1")
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if st = m.Status("v1"); st.Build != nil && st.Build.Tracked != nil && st.Build.Tracked.Phase == buildstate.Ready {
			break
		}
	}
	b := st.Build
	if b == nil || b.Tracked == nil || b.Tracked.Phase != buildstate.Ready || b.Tracked.BuildID != 2 || b.State != "ready" {
		t.Fatalf("status: %+v %+v", st, b)
	}
	if b.CurrentFingerprint == "" || b.CurrentFingerprint != b.Tracked.SourceFingerprint {
		t.Fatalf("fingerprints: current %q built %q", b.CurrentFingerprint, b.Tracked.SourceFingerprint)
	}
	// An edit the check has not seen yet: the build no longer matches the sources.
	_ = os.WriteFile(filepath.Join(dir, "index.html"), []byte("changed and longer"), 0o644)
	if b := m.Status("v1").Build; b.CurrentFingerprint == b.Tracked.SourceFingerprint {
		t.Fatal("upToDate would stay true after an edit")
	}
	if log := buildstate.ReadLog(dir, 1<<20); !strings.Contains(log, "=== build #2 started") {
		t.Fatalf("build.log:\n%s", log)
	}
}

// A Cargo or Go preview: the dev loop writes the state file; the Manager reads it, and it knows more than the status page.
func TestPublicOriginStatusTakesThePhaseFromTheBuildState(t *testing.T) {
	siteUp := func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNotFound) } // the running site
	port := devPortServing(t, siteUp)
	dir := t.TempDir()
	s := pubServer(port)
	s.dir, s.fp = dir, func(string) string { return "fp-now" }

	rec := buildstate.New(dir, "cargo-dev", func() string { return "fp-built" })
	rec.Begin("cargo build")
	rec.Succeed()
	st := s.snapshot()
	if st.Build.State != "ready" || !st.Ready || st.Build.Tracked.Phase != buildstate.Ready || st.Build.CurrentFingerprint == st.Build.Tracked.SourceFingerprint {
		t.Fatalf("ready: %+v %+v", st, st.Build)
	}
	// A rebuild behind a site that still answers: building, not ready.
	rec.Begin("cargo build")
	time.Sleep(550 * time.Millisecond) // step updates are written at most twice a second
	rec.Step("Compiling serde v1.0.2", 9)
	st = s.snapshot()
	if st.Build.State != "building" || st.Ready || st.Status != "starting" || st.Build.Compiled != 9 {
		t.Fatalf("rebuild: %+v %+v", st, st.Build)
	}
	// A failed rebuild: the old site keeps answering, the build says failed with the error.
	rec.Line("error[E0425]: cannot find value `y`")
	rec.Fail("exit status 101")
	st = s.snapshot()
	if st.Build.State != "failed" || st.Ready || !strings.Contains(st.Build.Log, "E0425") || st.Build.Tracked.LastGood == nil {
		t.Fatalf("failed: %+v %+v", st, st.Build)
	}
}

const viteLogBroken = `1:09:27 AM [vite] (client) hmr update /src/app.css
1:09:27 AM [vite] (client) Pre-transform error: Missing closing } at 
  Plugin: @tailwindcss/vite:generate:serve
  File: %s
1:09:27 AM [vite] Internal server error: Missing closing } at 
  Plugin: @tailwindcss/vite:generate:serve
  File: %s
      at $e (file:///x/tailwindcss/dist/lib.mjs:3:6284)

1:09:28 AM [vite] (client) hmr update /src/app.css
`

// Vite reports a file that fails when it is saved (for hot reload) only in its log, and then serves the last good
// result: the HTTP check passes. The log report fails the build, and keeps failing it for later builds until the file is
// saved again.
func TestLogReportedErrorFailsTheBuildAndStaysUntilTheFileIsSaved(t *testing.T) {
	f := &fakeVite{broken: map[string]string{}}
	v, dir := newWatch(t, f)
	v.sink = &viteLineSink{rec: v.rec}
	css := filepath.Join(dir, "src", "app.css")
	_ = os.MkdirAll(filepath.Dir(css), 0o755)
	_ = os.WriteFile(css, []byte("body {{{"), 0o644)
	old := time.Now().Add(-time.Minute)
	_ = os.Chtimes(css, old, old) // saved before Vite logged the error

	v.rec.Begin("Checking the changed sources")
	_, _ = v.sink.Write([]byte(strings.ReplaceAll(viteLogBroken, "%s", css)))
	v.crawl(context.Background())
	st := v.rec.State()
	if st.Phase != buildstate.Failed || !strings.Contains(st.Error, "error: Missing closing }") || !strings.Contains(st.Error, "@tailwindcss/vite:generate:serve") ||
		strings.Count(st.Error, "Missing closing }") != 1 {
		t.Fatalf("failed: %+v", st)
	}

	// An unrelated edit builds again: the HTTP check passes and the log is quiet, yet the css is still broken.
	v.rec.Begin("Checking the changed sources")
	v.crawl(context.Background())
	if st = v.rec.State(); st.Phase != buildstate.Failed || !strings.Contains(st.Error, "Missing closing }") || st.BuildID != 2 {
		t.Fatalf("a broken file must stay broken until it is saved: %+v", st)
	}

	// The css is saved again (and Vite says nothing: it compiles): ready.
	_ = os.WriteFile(css, []byte("body {}"), 0o644)
	v.rec.Begin("Checking the changed sources")
	v.crawl(context.Background())
	if st = v.rec.State(); st.Phase != buildstate.Ready || st.Error != "" || st.BuildID != 3 {
		t.Fatalf("saved again: %+v", st)
	}
}

func TestLogSinkPicksOutErrorBlocksOnly(t *testing.T) {
	rec := buildstate.New(t.TempDir(), "vite", nil)
	w := &viteLineSink{rec: rec}
	before := time.Now().Add(-time.Second)
	_, _ = w.Write([]byte("VITE v8 ready in 91 ms\n1:00:00 AM [vite] hmr update /src/a.svelte\n"))
	if got := w.reportsSince(before); len(got) != 0 {
		t.Fatalf("no errors yet: %v", got)
	}
	_, _ = w.Write([]byte("1:00:01 AM [vite] Internal server error: /p/src/a.svelte:3:1 Unexpected token\n  File: /p/src/a.svelte:3:1\n   3 | <\n     ^\n1:00:02 AM [vite] hmr update /src/b.svelte\n"))
	got := w.reportsSince(before)
	if len(got) != 1 || got[0].msg != "/p/src/a.svelte:3:1 Unexpected token" || got[0].file != "/p/src/a.svelte" || strings.Contains(got[0].text(), "hmr update") ||
		!strings.Contains(got[0].text(), "   3 | <") {
		t.Fatalf("%+v", got)
	}
	if got := w.reportsSince(time.Now().Add(time.Minute)); len(got) != 0 {
		t.Fatalf("older than the window: %v", got)
	}
	// An error in a build output without a file is kept, with no file to wait for.
	_, _ = w.Write([]byte("1:00:03 AM [vite] (client) Pre-transform error: something odd\n"))
	time.Sleep(200 * time.Millisecond)
	if got := w.reportsSince(before); len(got) != 2 || got[1].file != "" {
		t.Fatalf("%+v", got)
	}
}
