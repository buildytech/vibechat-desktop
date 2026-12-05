// Package cargodev is the live preview loop of a Cargo project (`vibechat-server cargo-dev --port N`, the cargo
// runner's dev argv; ADR 0005). It runs inside the tools jail in the project folder: `cargo build` (debug profile)
// while the preview port answers a status page (the crate being compiled, how many are done), then `cargo run` with
// PORT=N on 127.0.0.1, and a rebuild when a Rust source, a manifest or Cargo.lock changes. Templates, CSS and other
// assets do not trigger a rebuild: frameworks that read them from disk in debug (APP_DEBUG=true, e.g. Laravel Rust's
// embed!, rust-embed's debug mode, a MiniJinja path loader) show such an edit on reload. One Cargo build at a time on
// the server (golock in CARGO_HOME); a failed rebuild keeps the running site, a failed first build serves its log.
package cargodev

import (
	"bufio"
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/buildytech/vibechat-desktop/server/internal/buildstate"
	"github.com/buildytech/vibechat-desktop/server/internal/golock"
	"github.com/buildytech/vibechat-desktop/server/internal/procgroup"
)

// Options of one loop.
type Options struct {
	Dir  string        // project folder (the working directory)
	Port int           // the preview port (127.0.0.1)
	Lock string        // folder of the server-wide build lock (CARGO_HOME)
	Poll time.Duration // change polling interval (default 1s)
	Out  io.Writer     // build and site output
	// Cargo is the cargo program (default "cargo" on PATH).
	Cargo string
}

// SiteEnv is what the site gets on top of the jail's environment: where to listen and the development conventions
// most Rust web frameworks read (APP_ENV/APP_DEBUG: Laravel-style; templates and assets from disk in debug).
func SiteEnv(port int) []string {
	return []string{"PORT=" + strconv.Itoa(port), "HOST=127.0.0.1", "APP_ENV=local", "APP_DEBUG=true", "RUST_BACKTRACE=1"}
}

// StatusPath answers the build status as JSON while the status page holds the port: building, failed, step,
// compiled (crates so far) and, after a failure, log (the last lines). The running site answers it as any other path.
const StatusPath = "/.vibechat/build-status"

// Run builds, serves and rebuilds until ctx ends.
func Run(ctx context.Context, o Options) error {
	if o.Poll <= 0 {
		o.Poll = time.Second
	}
	if o.Out == nil {
		o.Out = os.Stdout
	}
	if o.Cargo == "" {
		o.Cargo = "cargo"
	}
	l := &loop{o: o, rec: buildstate.New(o.Dir, "cargo-dev", func() string { return Fingerprint(o.Dir) }), siteOut: &buildstate.Tail{Max: 6 << 10}}
	defer l.stop()
	print := func(format string, a ...any) { fmt.Fprintf(o.Out, "cargo-dev: "+format+"\n", a...) }
	last := Fingerprint(o.Dir)
	// The first build of a Rust project takes minutes: the preview answers at once with the build status.
	l.serveStatus()
	if log, err := l.build(ctx); err != nil {
		print("build failed (serving the log until a build succeeds)")
		l.setFailed(log)
		l.rec.Fail(log)
	} else if err := l.start(); err != nil {
		l.setFailed(err.Error())
		l.rec.Fail(err.Error())
	} else {
		l.waitReady(ctx)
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
		last = Fingerprint(o.Dir)
		print("change: rebuilding")
		running := l.cmd != nil
		if !running {
			l.serveStatus()
		}
		log, err := l.build(ctx)
		if err != nil {
			print("rebuild failed; the previous build keeps running")
			if !running {
				l.setFailed(log)
			}
			l.rec.Fail(log)
			continue
		}
		l.stop()
		if err := l.start(); err != nil {
			l.serveStatus()
			l.setFailed(err.Error())
			l.rec.Fail(err.Error())
			continue
		}
		l.waitReady(ctx)
	}
}

type loop struct {
	o    Options
	cmd  *exec.Cmd
	done chan struct{}
	// rec is the build state and build.log (package buildstate); siteOut is the first output of the site after a start.
	rec     *buildstate.Recorder
	siteOut *buildstate.Tail

	mu       sync.Mutex
	srv      *http.Server
	building bool
	failed   string
	step     string
	compiled int
	since    time.Time
}

// build runs `cargo build` under the server's build lock; it answers the combined output.
func (l *loop) build(ctx context.Context) (string, error) {
	l.mu.Lock()
	l.building, l.failed, l.step, l.compiled, l.since = true, "", "Waiting for another build to finish", 0, time.Now()
	l.mu.Unlock()
	l.rec.Begin("Waiting for another build to finish")
	defer func() {
		l.mu.Lock()
		l.building = false
		l.mu.Unlock()
	}()
	release, err := golock.Lock(ctx, l.o.Lock)
	if err != nil {
		l.rec.Line(err.Error())
		return err.Error(), err
	}
	defer release()
	l.setStep("cargo build")
	l.rec.Step("cargo build", 0)
	var out bytes.Buffer
	fmt.Fprintf(io.MultiWriter(&out, l.o.Out), "$ %s build\n", l.o.Cargo)
	l.rec.Line("$ " + l.o.Cargo + " build")
	c := procgroup.CommandContext(ctx, l.o.Cargo, "build")
	c.Dir = l.o.Dir
	pr, pw := io.Pipe()
	c.Stdout, c.Stderr = pw, pw
	if err := c.Start(); err != nil {
		pw.Close()
		l.rec.Line(err.Error())
		return err.Error(), err
	}
	scanned := make(chan struct{})
	go func() {
		defer close(scanned)
		sc := bufio.NewScanner(pr)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		for sc.Scan() {
			line := sc.Text()
			fmt.Fprintln(io.MultiWriter(&out, l.o.Out), line)
			l.rec.Line(line)
			if s := strings.TrimSpace(line); strings.HasPrefix(s, "Compiling ") {
				l.mu.Lock()
				l.compiled++
				l.step = s
				n := l.compiled
				l.mu.Unlock()
				l.rec.Step(s, n)
			}
		}
		_, _ = io.Copy(io.Discard, pr)
	}()
	err = c.Wait()
	pw.Close()
	<-scanned
	return out.String(), err
}

func (l *loop) setStep(s string) {
	l.mu.Lock()
	l.step = s
	l.mu.Unlock()
}

func (l *loop) setFailed(log string) {
	l.mu.Lock()
	l.failed = log
	l.mu.Unlock()
}

// start runs the site with `cargo run` (cargo picks the binary: default-run or the only one) on the preview port.
func (l *loop) start() error {
	l.closeStatus()
	l.rec.Step("Starting the site", l.rec.State().Compiled)
	l.siteOut.Reset()
	c := procgroup.Command(l.o.Cargo, "run", "--quiet")
	c.Dir, c.Stdout, c.Stderr = l.o.Dir, io.MultiWriter(l.o.Out, l.siteOut), io.MultiWriter(l.o.Out, l.siteOut)
	c.Env = append(os.Environ(), SiteEnv(l.o.Port)...)
	if err := c.Start(); err != nil {
		return err
	}
	l.cmd, l.done = c, make(chan struct{})
	go func(c *exec.Cmd, done chan struct{}) { _ = c.Wait(); close(done) }(c, l.done)
	return nil
}

// waitReady waits (up to two minutes: a site may migrate its database first) until the site answers HTTP.
func (l *loop) waitReady(ctx context.Context) {
	client := &http.Client{Timeout: 2 * time.Second}
	base := "http://127.0.0.1:" + strconv.Itoa(l.o.Port)
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) && ctx.Err() == nil {
		for _, p := range []string{"/healthz", "/"} {
			if res, err := client.Get(base + p); err == nil {
				res.Body.Close()
				if res.StatusCode < 500 {
					fmt.Fprintf(l.o.Out, "cargo-dev: site ready (%s %d)\n", p, res.StatusCode)
					l.siteOut.Freeze()
					l.rec.Succeed()
					return
				}
			}
		}
		select {
		case <-l.done:
			fmt.Fprintln(l.o.Out, "cargo-dev: the site exited")
			l.cmd = nil
			l.serveStatus()
			l.setFailed("The site exited right after it started; see the preview log.")
			l.siteFailed("The site exited right after it started")
			return
		case <-ctx.Done():
			return
		case <-time.After(250 * time.Millisecond):
		}
	}
	if ctx.Err() == nil {
		fmt.Fprintln(l.o.Out, "cargo-dev: the site did not answer within two minutes")
		l.siteFailed("The site started but did not answer HTTP within two minutes")
	}
}

// siteFailed ends the build as failed because the site did not come up: the first output of the site is the reason.
func (l *loop) siteFailed(reason string) {
	l.siteOut.Freeze()
	if out := strings.TrimSpace(l.siteOut.String()); out != "" {
		l.rec.Line("--- the site's output while it started ---")
		l.rec.Line(out)
		reason += "\n" + out
	}
	l.rec.FailText(reason)
}

func (l *loop) stop() {
	l.closeStatus()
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
var buildingPage string

// serveStatus holds the preview port with the build status: 503 and a self-updating page while building, 500 and
// the build log after a failure (until the next successful build).
func (l *loop) serveStatus() {
	l.closeStatus()
	ln, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(l.o.Port))
	if err != nil {
		return
	}
	s := &http.Server{Handler: http.HandlerFunc(l.status), ReadHeaderTimeout: 5 * time.Second}
	l.mu.Lock()
	l.srv = s
	l.mu.Unlock()
	go func() { _ = s.Serve(ln) }()
}

func (l *loop) status(w http.ResponseWriter, r *http.Request) {
	l.mu.Lock()
	building, failed, step, compiled, since := l.building, l.failed, l.step, l.compiled, l.since
	l.mu.Unlock()
	w.Header().Set("cache-control", "no-store")
	if r.URL.Path == StatusPath {
		w.Header().Set("content-type", "application/json")
		out := map[string]any{"building": building || failed == "", "failed": failed != "", "step": step, "compiled": compiled}
		if failed != "" {
			out["log"] = tailLines(failed, 30) // the Studio card shows the end of the build log
		}
		_ = json.NewEncoder(w).Encode(out)
		return
	}
	if failed != "" {
		w.Header().Set("content-type", "text/plain; charset=utf-8")
		w.Header().Set("refresh", "5") // the next successful build replaces this page
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, "The Rust build failed; fix the error and save to rebuild.\n\n"+tailLines(failed, 200))
		return
	}
	if step == "" {
		step = "cargo build"
	}
	page := strings.NewReplacer("{{STEP}}", html.EscapeString(step), "{{COUNT}}", strconv.Itoa(compiled),
		"{{ELAPSED_MS}}", strconv.FormatInt(time.Since(since).Milliseconds(), 10)).Replace(buildingPage)
	w.Header().Set("content-type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = io.WriteString(w, page)
}

func (l *loop) closeStatus() {
	l.mu.Lock()
	s := l.srv
	l.srv = nil
	l.mu.Unlock()
	if s != nil {
		_ = s.Close()
	}
}

func tailLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// skipDir are folders that never change the build (and target/ is the build itself).
func skipDir(name string) bool {
	switch name {
	case ".git", "target", "node_modules", ".vibechat", ".cursor", "dist":
		return true
	}
	return false
}

// buildInput reports a file whose change needs a rebuild: Rust sources (build.rs included), manifests and the lock
// file, SQL that build scripts or macros embed. Templates and static assets do not (read from disk in debug).
func buildInput(name string) bool {
	switch {
	case strings.HasSuffix(name, ".rs"), strings.HasSuffix(name, ".toml"), name == "Cargo.lock", strings.HasSuffix(name, ".sql"):
		return true
	}
	return false
}

// Fingerprint is the size and mtime of every build input (polling: inotify is not available in every jail).
func Fingerprint(dir string) string {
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
		if !buildInput(d.Name()) {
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
