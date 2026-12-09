// Package godev is the live preview loop of a Go project (`vibechat-server go-dev --port N`, the go-templ
// runner's dev argv). It runs inside the tools jail in the project folder: build (go generate when the project has
// //go:generate lines, templ generate when a .templ is newer than its _templ.go, the CSS step, go build), run the
// site, and rebuild on change. A PocketBase templ project is built as ./cmd/site and served with --http and
// SITE_DATA_DIR=.vibechat/pb_data; a project with main.go at the root (fastygo/laravel-starter) is built as "." and
// served with `dev --port` (migrate and seed run on boot). One Go build at a time on the server (golock); a failed
// rebuild keeps the running site, a failed first build serves the build log instead.
package godev

import (
	"bufio"
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/buildytech/vibechat-desktop/server/internal/agenttools"
	"github.com/buildytech/vibechat-desktop/server/internal/buildstate"
	"github.com/buildytech/vibechat-desktop/server/internal/cssstep"
	"github.com/buildytech/vibechat-desktop/server/internal/golock"
	"github.com/buildytech/vibechat-desktop/server/internal/procgroup"
)

// Options of one loop.
type Options struct {
	Dir   string        // project folder (the working directory)
	Port  int           // the preview port (127.0.0.1)
	Cache string        // the shared Go cache (the build lock)
	Poll  time.Duration // change polling interval (default 1s)
	Out   io.Writer     // build and site output
	// Tags are passed to `go build` as -tags ("" = none). The host sets EnvTags for a headless Laravel Go starter
	// (`headless,<preset>`, ADR 0024).
	Tags string
}

// EnvTags is the environment variable the go-dev command reads Options.Tags from.
const EnvTags = "VIBECHAT_GO_TAGS"

const (
	binDir  = ".vibechat/bin"
	dataDir = ".vibechat/pb_data"
)

// sitePackage is the package go-dev builds and the layout it serves: the PocketBase templ starter is
// ./cmd/site (dev --http, data in .vibechat/pb_data); a project with main.go at the root and no cmd/site
// (fastygo/laravel-starter) is "." (dev --port, SQLite in storage/app, migrate and seed on boot).
func sitePackage(dir string) string { return agenttools.GoPackage(dir) }

// Run builds, serves and rebuilds until ctx ends.
func Run(ctx context.Context, o Options) error {
	if o.Poll <= 0 {
		o.Poll = time.Second
	}
	if o.Out == nil {
		o.Out = os.Stdout
	}
	l := &loop{o: o, rec: buildstate.New(o.Dir, "go-dev", func() string { return Fingerprint(o.Dir) }), siteOut: &buildstate.Tail{Max: 6 << 10}}
	defer l.stop()
	print := func(format string, a ...any) { fmt.Fprintf(o.Out, "go-dev: "+format+"\n", a...) }
	// The first build of a project can take minutes on a small server: the preview answers at once with a page
	// that reloads itself until the site is up.
	l.serveBuilding()
	log, err := l.build(ctx)
	l.built = true
	// The baseline is taken after the build: what the build wrote itself (the CSS step's output) is not a change.
	last := Fingerprint(o.Dir)
	if err != nil {
		print("build failed (serving the log until a build succeeds)")
		l.serveError(log)
		l.rec.Fail(log)
	} else if err := l.start(); err != nil {
		l.serveError(err.Error())
		l.rec.Fail(err.Error())
	} else {
		l.waitHealthy(ctx)
	}
	t := time.NewTicker(o.Poll)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
		fp := Fingerprint(o.Dir)
		if fp == last {
			continue
		}
		// Wait for the writes to settle (an agent edit is several files).
		time.Sleep(300 * time.Millisecond)
		print("change: rebuilding")
		log, err := l.build(ctx)
		last = Fingerprint(o.Dir)
		if err != nil {
			print("rebuild failed; the previous build keeps running\n%s", log)
			if l.cmd == nil {
				l.serveError(log)
			}
			l.rec.Fail(log)
			continue
		}
		l.stop()
		if err := l.start(); err != nil {
			l.serveError(err.Error())
			l.rec.Fail(err.Error())
			continue
		}
		l.waitHealthy(ctx)
	}
}

// waitHealthy waits (up to a minute) for the site's /healthz to answer 200, and reports it.
func (l *loop) waitHealthy(ctx context.Context) {
	client := &http.Client{Timeout: 2 * time.Second}
	url := "http://127.0.0.1:" + strconv.Itoa(l.o.Port) + "/healthz"
	deadline := time.Now().Add(time.Minute)
	for time.Now().Before(deadline) && ctx.Err() == nil {
		if res, err := client.Get(url); err == nil {
			res.Body.Close()
			if res.StatusCode == http.StatusOK {
				fmt.Fprintln(l.o.Out, "go-dev: site ready (/healthz 200)")
				l.siteOut.Freeze()
				l.rec.Succeed()
				return
			}
		}
		select {
		case <-l.done:
			fmt.Fprintln(l.o.Out, "go-dev: the site exited")
			l.siteFailed("The site exited right after it started")
			return
		case <-ctx.Done():
			return
		case <-time.After(250 * time.Millisecond):
		}
	}
	if ctx.Err() == nil {
		fmt.Fprintln(l.o.Out, "go-dev: the site did not answer /healthz within a minute")
		l.siteFailed("The site started but /healthz did not answer 200 within a minute")
	}
}

// siteFailed ends the build as failed because the site did not come up: its first output is the reason.
func (l *loop) siteFailed(reason string) {
	l.siteOut.Freeze()
	if out := strings.TrimSpace(l.siteOut.String()); out != "" {
		l.rec.Line("--- the site's output while it started ---")
		l.rec.Line(out)
		reason += "\n" + out
	}
	l.rec.FailText(reason)
}

type loop struct {
	o    Options
	cmd  *exec.Cmd
	done chan struct{}
	errS *http.Server
	mu   sync.Mutex
	// rec is the build state and build.log (package buildstate); siteOut is the first output of the site after a start.
	rec     *buildstate.Recorder
	siteOut *buildstate.Tail
	built   bool // the first build is done (a CSS step failure fails later builds only)
}

// build runs the generators and go build under the server's build lock; it returns the combined output.
func (l *loop) build(ctx context.Context) (string, error) {
	l.rec.Begin("Waiting for another build to finish")
	release, err := golock.Lock(ctx, l.o.Cache)
	if err != nil {
		l.rec.Line(err.Error())
		return err.Error(), err
	}
	defer release()
	var out bytes.Buffer
	w := io.MultiWriter(&out, l.o.Out, l.rec)
	run := func(argv ...string) error {
		l.rec.Step(strings.Join(argv, " "), 0)
		fmt.Fprintf(w, "$ %s\n", strings.Join(argv, " "))
		c := procgroup.CommandContext(ctx, argv[0], argv[1:]...)
		c.Dir, c.Stdout, c.Stderr = l.o.Dir, w, w
		return c.Run()
	}
	if hasGenerate(l.o.Dir) {
		if err := run("go", "generate", "./..."); err != nil {
			return out.String(), err
		}
	}
	if templStale(l.o.Dir) {
		if err := run("go", "tool", "templ", "generate"); err != nil {
			return out.String(), err
		}
	}
	if cssstep.Has(l.o.Dir) {
		// The project builds its CSS itself (ADR 0011): before go build, so an embedded stylesheet is current. A failure
		// on the first build is logged and the build goes on with the CSS in the project as it is.
		l.rec.Step(cssstep.Step, 0)
		if err := cssstep.Run(ctx, l.o.Dir, w); err != nil {
			l.rec.Line(err.Error())
			if l.built {
				return out.String() + err.Error() + "\n", err
			}
			l.rec.Line("warning: the first build goes on with the CSS in the project as it is")
		}
	}
	if err := os.MkdirAll(filepath.Join(l.o.Dir, binDir), 0o755); err != nil {
		l.rec.Line(err.Error())
		return err.Error(), err
	}
	next := filepath.Join(binDir, "site.next")
	args := []string{"go", "build", "-p", strconv.Itoa(buildProcs())}
	if t := strings.TrimSpace(l.o.Tags); t != "" {
		args = append(args, "-tags", t)
	}
	if err := run(append(args, "-o", next, sitePackage(l.o.Dir))...); err != nil {
		return out.String(), err
	}
	if err := os.Rename(filepath.Join(l.o.Dir, next), filepath.Join(l.o.Dir, binDir, "site")); err != nil {
		l.rec.Line(err.Error())
		return err.Error(), err
	}
	return out.String(), nil
}

// buildProcs: min(2, CPUs), the limit of the server's container.
func buildProcs() int {
	if n := runtime.NumCPU(); n < 2 {
		return n
	}
	return 2
}

var (
	presetRe    = regexp.MustCompile(`(?m)^PRESET\s*\?=\s*([a-z]+)\s*$`)
	envPresetRe = regexp.MustCompile(`(?m)^\s*(?:export\s+)?APP_PRESET\s*=\s*["']?([a-z]+)["']?\s*(?:#.*)?$`)
)

// presetFor is the preset the site starts with: APP_PRESET in the project's .env (what the owner or the agent chose)
// wins over the Makefile's `PRESET ?= x` default, which is only the starter's fallback ("" = the site's own default).
// PresetFor is presetFor for the host's own runs of the site binary (console commands such as db:seed), which do
// not go through `dev --preset`.
func PresetFor(dir string) string { return presetFor(dir) }

func presetFor(dir string) string {
	if raw, err := os.ReadFile(filepath.Join(dir, ".env")); err == nil {
		if p := PresetInEnv(raw); p != "" {
			return p
		}
	}
	if raw, err := os.ReadFile(filepath.Join(dir, "Makefile")); err == nil {
		return PresetInMakefile(raw)
	}
	return ""
}

// PresetInEnv is the last APP_PRESET of a .env file ("" = none).
func PresetInEnv(raw []byte) string {
	if m := envPresetRe.FindAllSubmatch(raw, -1); len(m) > 0 {
		return string(m[len(m)-1][1])
	}
	return ""
}

// PresetInMakefile is the `PRESET ?= x` default of a Makefile ("" = none).
func PresetInMakefile(raw []byte) string {
	if m := presetRe.FindSubmatch(raw); m != nil {
		return string(m[1])
	}
	return ""
}

func (l *loop) start() error {
	l.closeError()
	port := strconv.Itoa(l.o.Port)
	var args, extraEnv []string
	if sitePackage(l.o.Dir) == "./cmd/site" {
		args = []string{"dev", "--http", "127.0.0.1:" + port}
		extraEnv = []string{"SITE_DATA_DIR=" + filepath.Join(l.o.Dir, dataDir)}
	} else {
		// Laravel Go and the same layout: `site dev --port N` (SERVER_PORT / PORT; migrate and seed on boot).
		args = []string{"dev", "--port", port}
		extraEnv = []string{"PORT=" + port, "HOST=127.0.0.1"}
	}
	if preset := presetFor(l.o.Dir); preset != "" {
		args = append(args, "--preset", preset)
	}
	l.rec.Step("Starting the site", 0)
	l.siteOut.Reset()
	c := procgroup.Command(filepath.Join(l.o.Dir, binDir, "site"), args...)
	c.Dir, c.Stdout, c.Stderr = l.o.Dir, io.MultiWriter(l.o.Out, l.siteOut), io.MultiWriter(l.o.Out, l.siteOut)
	c.Env = append(os.Environ(), extraEnv...)
	if err := c.Start(); err != nil {
		return err
	}
	l.cmd, l.done = c, make(chan struct{})
	go func(c *exec.Cmd, done chan struct{}) { _ = c.Wait(); close(done) }(c, l.done)
	return nil
}

func (l *loop) stop() {
	l.closeError()
	if l.cmd == nil {
		return
	}
	_ = l.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-l.done:
	case <-time.After(5 * time.Second):
		_ = l.cmd.Process.Kill()
		<-l.done
	}
	l.cmd = nil
}

//go:embed building.html
var buildingTemplate string

// The wait page's texts live in locales/<lang>.json (the page picks ru or en by the browser's language); they are
// put into the page's script once, as one JSON object keyed by language.
//
//go:embed locales/*.json
var buildingLocales embed.FS

var buildingPage = renderBuildingPage()

func renderBuildingPage() string {
	all := map[string]map[string]string{}
	for _, lang := range []string{"en", "ru"} {
		raw, err := buildingLocales.ReadFile("locales/" + lang + ".json")
		if err != nil {
			panic(err)
		}
		var m map[string]string
		if err := json.Unmarshal(raw, &m); err != nil {
			panic(err)
		}
		all[lang] = m
	}
	js, err := json.Marshal(all) // escapes <, > and & for the script context
	if err != nil {
		panic(err)
	}
	return strings.Replace(buildingTemplate, "/*BUILDY_LOCALES*/{}", string(js), 1)
}

// serveBuilding answers 503 with a self-reloading wait page while the first build runs.
func (l *loop) serveBuilding() {
	l.serve(http.StatusServiceUnavailable, "text/html; charset=utf-8", buildingPage)
}

// serveError answers every request with the build log (500) until the next successful build, so the preview shows
// why instead of waiting forever.
func (l *loop) serveError(log string) {
	l.serve(http.StatusInternalServerError, "text/plain; charset=utf-8", "The Go build failed; fix the error and save to rebuild.\n\n"+log)
}

func (l *loop) serve(status int, ctype, body string) {
	l.closeError()
	ln, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(l.o.Port))
	if err != nil {
		return
	}
	s := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("content-type", ctype)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}), ReadHeaderTimeout: 5 * time.Second}
	l.mu.Lock()
	l.errS = s
	l.mu.Unlock()
	go func() { _ = s.Serve(ln) }()
}

func (l *loop) closeError() {
	l.mu.Lock()
	s := l.errS
	l.errS = nil
	l.mu.Unlock()
	if s != nil {
		_ = s.Close()
	}
}

// skipDir are folders that never change the build.
func skipDir(name string) bool {
	switch name {
	case ".git", ".vibechat", "node_modules", "pb_data", "bin", ".cursor", "skills", "deploy", "storage", ".tools", "target":
		return true
	}
	return false
}

// generated outputs do not count as changes (the generators rewrite them on every build).
func generated(name string) bool {
	return strings.HasSuffix(name, "_templ.go") || strings.HasSuffix(name, "_gen.go") || strings.HasSuffix(name, "_templ.txt")
}

// Fingerprint is the size and mtime of every source file (polling: inotify is not available in every jail).
func Fingerprint(dir string) string {
	out := cssstep.Output(dir) // the CSS step rewrites it in every build: a result, not an input
	var b strings.Builder
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if p != dir && skipDir(d.Name()) {
				return fs.SkipDir
			}
			return nil
		}
		if generated(d.Name()) || (out != "" && p == out) {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		fmt.Fprintf(&b, "%s %d %d\n", p, info.Size(), info.ModTime().UnixNano())
		return nil
	})
	return b.String()
}

// hasGenerate reports a //go:generate line in a Go source file of the project.
func hasGenerate(dir string) bool {
	found := false
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || found {
			return fs.SkipAll
		}
		if d.IsDir() {
			if p != dir && skipDir(d.Name()) {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") || generated(d.Name()) {
			return nil
		}
		f, err := os.Open(p)
		if err != nil {
			return nil
		}
		defer f.Close()
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			if strings.HasPrefix(sc.Text(), "//go:generate ") {
				found = true
				return fs.SkipAll
			}
		}
		return nil
	})
	return found
}

// templStale: a .templ file without its _templ.go or newer than it.
func templStale(dir string) bool {
	stale := false
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || stale {
			return fs.SkipAll
		}
		if d.IsDir() {
			if p != dir && skipDir(d.Name()) {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".templ") {
			return nil
		}
		src, err := d.Info()
		if err != nil {
			return nil
		}
		out, err := os.Stat(strings.TrimSuffix(p, ".templ") + "_templ.go")
		if err != nil || src.ModTime().After(out.ModTime()) {
			stale = true
			return fs.SkipAll
		}
		return nil
	})
	return stale
}
