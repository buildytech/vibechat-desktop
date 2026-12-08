// Package live runs the published (production) sites of vibechat-server (ADR 0020): one process per project, the
// release binary the host built, on a host-chosen 127.0.0.1 port, isolated like the preview (package isolate). It is
// never the preview's dev loop: no rebuild on change, no build-log pages, APP_ENV=production. The gateway proxies a
// verified custom domain here; the Host header stays the domain (a production Laravel-style site answers only its
// APP_URL host) and the scheme is https (the TLS edge).
package live

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/buildytech/vibechat-desktop/server/internal/isolate"
	"github.com/buildytech/vibechat-desktop/server/internal/procgroup"
)

// Spec is one production run.
type Spec struct {
	// ID is the project id; Dir its folder (the working directory).
	ID, Dir string
	// Argv is the command, e.g. [<dir>/.vibechat/live/site serve]; Iso the jail (its Env gets PORT, SERVER_PORT,
	// SERVER_HOST and HOST added).
	Argv []string
	Iso  isolate.Spec
	// Host is the domain the site answers (the health check sends it as Host).
	Host string
	// Health is the path that answers 200 once the site serves (default /healthz); Wait bounds the wait (default 90 s).
	Health string
	Wait   time.Duration
}

// Manager owns the production processes. Zero value is not usable; call New.
type Manager struct {
	log   func(string)
	mu    sync.Mutex
	procs map[string]*proc
}

type proc struct {
	cmd   *exec.Cmd
	done  chan struct{}
	port  int
	host  string
	out   *tail
	proxy http.Handler
}

// New returns a Manager; log may be nil.
func New(log func(string)) *Manager {
	if log == nil {
		log = func(string) {}
	}
	return &Manager{log: log, procs: map[string]*proc{}}
}

// Start runs spec on a new port and waits until it answers its health path. On success the new process replaces the
// project's running one (which stops); on failure the running one stays and the error carries the end of the output.
func (m *Manager) Start(ctx context.Context, spec Spec) error {
	if len(spec.Argv) == 0 || spec.ID == "" {
		return errors.New("live: nothing to run")
	}
	if spec.Health == "" {
		spec.Health = "/healthz"
	}
	if spec.Wait <= 0 {
		spec.Wait = 90 * time.Second
	}
	port, err := freePort()
	if err != nil {
		return err
	}
	iso := spec.Iso
	iso.Dir = spec.Dir
	p := strconv.Itoa(port)
	iso.Env = append(append([]string{}, iso.Env...), "PORT="+p, "SERVER_PORT="+p, "SERVER_HOST=127.0.0.1", "HOST=127.0.0.1")
	full, env, _, err := isolate.Command(spec.Argv, iso)
	if err != nil {
		return err
	}
	cmd := procgroup.Command(full[0], full[1:]...)
	cmd.Dir, cmd.Env = spec.Dir, env
	out := &tail{max: 16 << 10}
	cmd.Stdout, cmd.Stderr = out, out
	procgroup.Prepare(cmd)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start the site: %v", err)
	}
	procgroup.Attach(cmd)
	np := &proc{cmd: cmd, done: make(chan struct{}), port: port, host: spec.Host, out: out}
	go func() { _ = cmd.Wait(); close(np.done) }()
	np.proxy = np.handler()
	if err := waitHealthy(ctx, np, spec.Health, spec.Wait); err != nil {
		procgroup.Stop(cmd, np.done, 5*time.Second)
		return fmt.Errorf("%v\n%s", err, lastLines(out.String(), 30))
	}
	m.mu.Lock()
	old := m.procs[spec.ID]
	m.procs[spec.ID] = np
	m.mu.Unlock()
	if old != nil {
		procgroup.Stop(old.cmd, old.done, 10*time.Second)
	}
	m.log(fmt.Sprintf("live %s: %s on 127.0.0.1:%d", spec.ID, spec.Host, port))
	go func() {
		<-np.done
		m.mu.Lock()
		if m.procs[spec.ID] == np {
			delete(m.procs, spec.ID)
			m.log("live " + spec.ID + ": the site exited")
		}
		m.mu.Unlock()
	}()
	return nil
}

func waitHealthy(ctx context.Context, p *proc, path string, wait time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	client := &http.Client{Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for {
		select {
		case <-p.done:
			return errors.New("the site exited before it answered")
		default:
		}
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(p.port)+path, nil)
		req.Host = p.host
		req.Header.Set("X-Forwarded-Proto", "https")
		if res, err := client.Do(req); err == nil {
			res.Body.Close()
			if res.StatusCode == http.StatusOK {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the site did not answer %s with 200 within %s", path, wait)
		case <-p.done:
			return errors.New("the site exited before it answered")
		case <-time.After(300 * time.Millisecond):
		}
	}
}

// Stop ends the project's process (no process, no change).
func (m *Manager) Stop(id string) {
	m.mu.Lock()
	p := m.procs[id]
	delete(m.procs, id)
	m.mu.Unlock()
	if p != nil {
		procgroup.Stop(p.cmd, p.done, 10*time.Second)
		m.log("live " + id + ": stopped")
	}
}

// StopAll ends every process (server shutdown).
func (m *Manager) StopAll() {
	m.mu.Lock()
	ids := make([]string, 0, len(m.procs))
	for id := range m.procs {
		ids = append(ids, id)
	}
	m.mu.Unlock()
	for _, id := range ids {
		m.Stop(id)
	}
}

// Running reports whether the project's site runs.
func (m *Manager) Running(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.procs[id] != nil
}

// Handler is the proxy to the project's running site, nil when none runs.
func (m *Manager) Handler(id string) http.Handler {
	m.mu.Lock()
	defer m.mu.Unlock()
	if p := m.procs[id]; p != nil {
		return p.proxy
	}
	return nil
}

func (p *proc) handler() http.Handler {
	target, _ := url.Parse("http://127.0.0.1:" + strconv.Itoa(p.port))
	rp := &httputil.ReverseProxy{
		Director: func(r *http.Request) {
			host := r.Host
			r.URL.Scheme, r.URL.Host = target.Scheme, target.Host
			// The Host stays the domain: the site answers only its APP_URL host. The edge terminated TLS.
			r.Host = host
			r.Header.Set("X-Forwarded-Host", host)
			r.Header.Set("X-Forwarded-Proto", "https")
		},
		FlushInterval: -1,
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			w.Header().Set("content-type", "text/html; charset=utf-8")
			w.Header().Set("Retry-After", "5")
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(UnavailablePage))
		},
	}
	return rp
}

// UnavailablePage is the neutral page of a published site that does not answer right now (starting, restarting).
const UnavailablePage = `<!doctype html><meta charset="utf-8"><meta name="robots" content="noindex"><title>Starting</title>` +
	`<body style="font:16px system-ui;padding:32px">The site is starting. Please try again in a moment.</body>`

// NotFoundPage is the page of a domain that has no published site.
const NotFoundPage = `<!doctype html><meta charset="utf-8"><meta name="robots" content="noindex"><title>Not found</title>` +
	`<body style="font:16px system-ui;padding:32px">No site is published at this address.</body>`

func freePort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port, nil
}

type tail struct {
	mu  sync.Mutex
	buf []byte
	max int
}

func (t *tail) Write(b []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, b...)
	if len(t.buf) > t.max {
		t.buf = append([]byte{}, t.buf[len(t.buf)-t.max:]...)
	}
	return len(b), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf)
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}
