// Package preview runs a project's dev server and shows it through a loopback proxy.
//
// Per project: the dev server (template profile Dev argv, e.g. `bun x vite --host 127.0.0.1 --port {port}`) runs in
// its own process group on a host-chosen 127.0.0.1 port; a proxy listens on a second 127.0.0.1 port, which is the
// origin the Studio iframe (and a browser tab) opens. The proxy lets a request through when
//
//   - it carries a valid one-time grant (`?__buildy_grant=…`, minted by the host for the Studio, 60 s, single use);
//     the answer also sets a session cookie, or
//   - it carries that session cookie, or
//   - the browser says it comes from the preview itself (Sec-Fetch-Site: same-origin, or an Origin / Referer equal to
//     the proxy origin): module imports, HMR WebSocket, reloads and in-app links of an already-granted page.
//
// Every other request (another site in the browser, DNS rebinding with a foreign Host) gets 403. The proxy speaks
// WebSocket (Vite HMR: the dev server's HMR client port is the proxy port).
//
// Gateway mode (vibechat-server, NewGateway): no port per project; one listener on the gateway port routes by Host,
// `<projectId>.preview.localhost:<port>` (project ids are hex, valid DNS labels; *.localhost resolves to loopback
// without DNS), so one tunnel port carries every preview. Grants, cookies and the same-origin rule are unchanged; the
// HMR client port is the gateway port.
//
// Public gateway (ADR 0018, SetPublicSuffix): the same listener also answers `<projectId>.<suffix>` (for example
// x.preview.app.buildy.tw), the Host a TLS edge (Caddy) passes on. A public request opens only with a grant or the
// preview's session cookie (both Secure, host-only on that name): Sec-Fetch-Site, Origin and Referer are headers any
// client on the internet can send, so the same-origin rule is not used there. The host mints public grant URLs for
// Studio requests that came through the owner's domain (host.PublicPreview); the HMR client then speaks wss on 443.
// AskPath answers the edge's on-demand TLS question: a certificate only for a preview that runs.
package preview

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os/exec"
	"path"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/buildytech/vibechat-desktop/server/internal/buildstate"
	"github.com/buildytech/vibechat-desktop/server/internal/cargodev"
	"github.com/buildytech/vibechat-desktop/server/internal/godev"
	"github.com/buildytech/vibechat-desktop/server/internal/host"
	"github.com/buildytech/vibechat-desktop/server/internal/isolate"
	"github.com/buildytech/vibechat-desktop/server/internal/procgroup"
	"github.com/buildytech/vibechat-desktop/server/internal/templates"
)

const (
	// GrantParam is the query parameter of a one-time grant (the Studio strips it after the first load).
	GrantParam = "__buildy_grant"
	grantTTL   = 60 * time.Second
	cookieName = "vibechat_preview"
	readyWait  = 3 * time.Minute
)

// Manager owns the dev servers. Zero value is not usable; call New.
type Manager struct {
	log func(string)

	// gatewayPort > 0: gateway mode (one Host-routed listener, see Gateway).
	gatewayPort int
	// publicSuffix (gateway mode, ADR 0018): previews are also https://<id>.<publicSuffix>/ behind a TLS edge.
	publicSuffix string

	// revive (gateway mode) starts a stopped project the owner wants up and waits for it (host.ReviveManaged); nil =
	// a request for a project that does not run is a 404.
	revive func(id string) bool
	// wake (gateway mode) starts a stopped managed site for an API request with an active token; nil = off.
	wake func(id, bearer string) bool

	// sites (ADR 0020) answers the custom domains of published sites; nil = none.
	sites SiteRouter

	mu       sync.Mutex
	projects map[string]*server
}

// SetRevive sets what the gateway does for a request that names a project whose preview does not run: revive starts
// it (when the owner wants it up) and answers whether it is ready now.
func (m *Manager) SetRevive(revive func(id string) bool) { m.revive = revive }

// SetWake sets what the gateway does for a request to a site's own API (/mcp, /api/v1) with a bearer token when the
// project's preview does not run and revive did not start it (the owner stopped it): wake checks the token against
// the site and starts it (host.WakeManaged). nil = such requests get the "not running" page.
func (m *Manager) SetWake(wake func(id, bearer string) bool) { m.wake = wake }

// bearerOf is the bearer token of r ("" without one).
func bearerOf(r *http.Request) string {
	scheme, tok, ok := strings.Cut(strings.TrimSpace(r.Header.Get("Authorization")), " ")
	if !ok || !strings.EqualFold(scheme, "bearer") {
		return ""
	}
	return strings.TrimSpace(tok)
}

// SiteRouter serves the custom domains of published (production) sites (ADR 0020, host.ServeSite): the gateway asks it
// first for every request whose Host is not a preview name, so a custom domain never reaches a preview or the dev loop.
type SiteRouter interface {
	// ServeSite answers r when its Host is a custom domain this server knows (served, redirected or refused) and
	// reports whether it did; false leaves r to the gateway.
	ServeSite(w http.ResponseWriter, r *http.Request) bool
	// AllowCert is the on-demand TLS answer for a name that is not a preview: a verified domain of a published site.
	AllowCert(domain string) bool
}

// SetSites connects the published sites' custom domains (call before serving).
func (m *Manager) SetSites(s SiteRouter) { m.sites = s }

// GatewayDomain is the host suffix of gateway previews.
const GatewayDomain = ".preview.localhost"

// NewGateway is a Manager in gateway mode: previews are http://<projectId>.preview.localhost:<port>/ and Gateway
// serves them; the caller listens on 127.0.0.1:<port>.
func NewGateway(log func(string), port int) *Manager {
	m := New(log)
	m.gatewayPort = port
	return m
}

// AskPath is the on-demand TLS check of the public gateway (Caddy's `on_demand_tls { ask }`): GET
// AskPath?domain=<name> answers 200 when name is <id>.<publicSuffix> of a preview that runs (or starts), else 404. It is
// served only on a Host that is not a preview name, so the edge's preview route never reaches it.
const AskPath = "/.well-known/vibechat/preview-tls-ask"

// SetPublicSuffix turns on the public gateway (ADR 0018): suffix is a lower-case DNS name such as
// "preview.app.buildy.tw" whose wildcard points at the TLS edge. Call it before Ensure; "" keeps localhost only.
func (m *Manager) SetPublicSuffix(suffix string) error {
	suffix = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(suffix)), ".")
	if suffix == "" {
		m.publicSuffix = ""
		return nil
	}
	if m.gatewayPort == 0 {
		return errors.New("a public preview suffix needs the preview gateway")
	}
	if err := checkSuffix(suffix); err != nil {
		return err
	}
	m.publicSuffix = suffix
	return nil
}

// LoopbackPrefix starts the host-independent address of a site's own API on the gateway: http://127.0.0.1:<port>/p/
// <id>/mcp (and /p/<id>/api/v1/...). Windows resolves *.localhost only in browsers, so MCP clients (Node, Python)
// there need it.
const LoopbackPrefix = "/p/"

// loopbackPath routes "127.0.0.1:<gateway port>/p/<id>/mcp|api/v1..." to project id: the request is rewritten to the
// project's gateway name and the site path, and only the site's API is reachable this way (siteAPIPath, no preview
// session). Requests that came through a proxy (X-Forwarded-*) are refused, so the TLS edge cannot be talked into it.
func (m *Manager) loopbackPath(r *http.Request) (string, bool) {
	if m.gatewayPort == 0 || r.Header.Get("X-Forwarded-For") != "" || r.Header.Get("X-Forwarded-Host") != "" ||
		r.Header.Get("X-Forwarded-Proto") != "" || r.Header.Get("Forwarded") != "" {
		return "", false
	}
	port := strconv.Itoa(m.gatewayPort)
	if h := strings.ToLower(r.Host); h != "127.0.0.1:"+port && h != "localhost:"+port && h != "[::1]:"+port {
		return "", false
	}
	if r.URL.RawPath != "" {
		return "", false
	}
	rest, ok := strings.CutPrefix(r.URL.Path, LoopbackPrefix)
	if !ok {
		return "", false
	}
	id, sub, _ := strings.Cut(rest, "/")
	id = strings.ToLower(id)
	if !hexID(id) {
		return "", false
	}
	r2 := *r.URL
	r2.Path = "/" + sub
	probe := &http.Request{URL: &r2}
	if !siteAPIPath(probe) {
		return "", false
	}
	r.URL.Path = r2.Path
	r.RequestURI = r2.RequestURI()
	r.Host = id + GatewayDomain + ":" + port
	return id, true
}

// LoopbackOrigin is the host-independent base of id's site API on the gateway (http://127.0.0.1:<port>/p/<id>); ""
// outside gateway mode.
func (m *Manager) LoopbackOrigin(id string) string {
	id = strings.ToLower(id)
	if m.gatewayPort == 0 || !hexID(id) {
		return ""
	}
	return "http://127.0.0.1:" + strconv.Itoa(m.gatewayPort) + LoopbackPrefix + id
}

// GatewayOrigin is the local origin of id's preview in gateway mode (http://<id>.preview.localhost:<port>), whether
// it runs or not; "" outside gateway mode or for an id that is not a project id.
func (m *Manager) GatewayOrigin(id string) string {
	id = strings.ToLower(id)
	if m.gatewayPort == 0 || !hexID(id) {
		return ""
	}
	return "http://" + id + GatewayDomain + ":" + strconv.Itoa(m.gatewayPort)
}

// PublicSuffix is the configured public suffix ("" when off).
func (m *Manager) PublicSuffix() string { return m.publicSuffix }

func checkSuffix(suffix string) error {
	labels := strings.Split(suffix, ".")
	if len(labels) < 2 || len(suffix) > 200 || strings.HasSuffix(suffix, "localhost") {
		return fmt.Errorf("public preview suffix %q: want a DNS name such as preview.example.com", suffix)
	}
	for _, l := range labels {
		if l == "" || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
			return fmt.Errorf("public preview suffix %q: bad label %q", suffix, l)
		}
		for _, c := range l {
			if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
				return fmt.Errorf("public preview suffix %q: bad label %q", suffix, l)
			}
		}
	}
	return nil
}

// Gateway routes a request to the preview its Host names (gateway mode); unknown or stopped projects get 404.
func (m *Manager) Gateway() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, ok := m.gatewayID(r.Host)
		if !ok {
			id, ok = m.loopbackPath(r)
		}
		if !ok && m.sites != nil && m.sites.ServeSite(w, r) {
			return
		}
		if !ok && r.URL.Path == AskPath && m.publicSuffix != "" {
			m.ask(w, r)
			return
		}
		var s *server
		if ok {
			var starting bool
			s, starting = m.reviveFor(id)
			if s == nil && starting {
				// Wanted up but not ready (still building, or failed): ask the client to come back.
				w.Header().Set("Retry-After", "5")
				w.Header().Set("content-type", "text/html; charset=utf-8")
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(startingPage))
				return
			}
		}
		if ok && (s == nil || s.base().Status == "exited") && m.wake != nil && siteAPIPath(r) {
			if b := bearerOf(r); b != "" && m.wake(id, b) {
				s = m.lookup(id)
			} else if b != "" && m.Status(id).Status == "starting" {
				w.Header().Set("Retry-After", "5")
				w.Header().Set("content-type", "text/html; charset=utf-8")
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(startingPage))
				return
			}
		}
		if s == nil {
			w.Header().Set("content-type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(notRunningPage))
			return
		}
		s.handle.ServeHTTP(w, r)
	})
}

// reviveFor answers the server for id, asking the revive hook first when it does not run, has exited, or has not yet
// been seen ready (a managed site's /mcp caller waits for the build instead of getting the building page). The hook
// answers false at once for a project the owner did not ask to keep up, which marks the server warm so later requests
// skip the hook. starting reports a start that is still going when nothing can serve yet.
func (m *Manager) reviveFor(id string) (s *server, starting bool) {
	s = m.lookup(id)
	if m.revive == nil || (s != nil && s.base().Status != "exited" && s.warm.Load()) {
		return s, false
	}
	if m.revive(id) {
		if s = m.lookup(id); s != nil {
			s.warm.Store(true)
		}
		return s, false
	}
	if s = m.lookup(id); s != nil {
		s.warm.Store(true)
		return s, false
	}
	return nil, m.Status(id).Status == "starting"
}

func (m *Manager) lookup(id string) *server {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.projects[id]
}

// ask answers AskPath: 200 only for <id>.<publicSuffix> of a preview this gateway runs, or for a verified custom domain
// of a published site (SiteRouter.AllowCert).
func (m *Manager) ask(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "GET", http.StatusMethodNotAllowed)
		return
	}
	domain := r.URL.Query().Get("domain")
	id, ok := m.publicID(domain)
	if ok {
		s, _ := m.reviveFor(id)
		ok = s != nil && s.base().Status != "exited"
	} else if m.sites != nil {
		ok = m.sites.AllowCert(domain)
	}
	if !ok {
		http.Error(w, "no such preview", http.StatusNotFound)
		return
	}
	w.WriteHeader(http.StatusOK)
}

// gatewayID is the project id of "<id>.preview.localhost:<gatewayPort>", or of "<id>.<publicSuffix>" (no port, or 443)
// on a public gateway.
func (m *Manager) gatewayID(hostport string) (string, bool) {
	if id, ok := m.publicID(hostport); ok {
		return id, true
	}
	h, port, err := net.SplitHostPort(hostport)
	if err != nil || port != strconv.Itoa(m.gatewayPort) {
		return "", false
	}
	id, ok := strings.CutSuffix(strings.ToLower(h), GatewayDomain)
	if !ok || !hexID(id) {
		return "", false
	}
	return id, true
}

// publicID is the project id of "<id>.<publicSuffix>" (no port, or :443); false when the public gateway is off.
func (m *Manager) publicID(hostport string) (string, bool) {
	if m.publicSuffix == "" {
		return "", false
	}
	h := strings.ToLower(hostport)
	if hh, port, err := net.SplitHostPort(h); err == nil {
		if port != "443" {
			return "", false
		}
		h = hh
	}
	id, ok := strings.CutSuffix(strings.TrimSuffix(h, "."), "."+m.publicSuffix)
	if !ok || !hexID(id) {
		return "", false
	}
	return id, true
}

// hexID: project ids are lower-case hex, one DNS label.
func hexID(id string) bool {
	if id == "" || len(id) > 63 {
		return false
	}
	for _, c := range id {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// New returns a Manager. log may be nil.
func New(log func(string)) *Manager {
	if log == nil {
		log = func(string) {}
	}
	return &Manager{log: log, projects: map[string]*server{}}
}

type server struct {
	id      string
	warm    atomic.Bool // the revive hook has answered for this server (gateway mode)
	cmd     *exec.Cmd
	done    chan struct{}
	devPort int
	ln      net.Listener // nil in gateway mode
	http    *http.Server // nil in gateway mode
	handle  http.Handler
	origin  string // http://127.0.0.1:<proxy port>, or http://<id>.preview.localhost:<gateway port>
	// publicHost is <id>.<publicSuffix> on a public gateway (ADR 0018), else "".
	publicHost string
	session    string // cookie value
	out        *tailBuffer
	mu         sync.Mutex
	status     string // starting | running | exited
	ready      bool
	err        string
	grants     map[string]time.Time
	stopping   bool
	// publicOrigin: forward the browser's origin and keep the app's own security headers (templates.Profile).
	publicOrigin bool
	// dir is the project folder; fp answers the build inputs' fingerprint text of this runner; rec is the host's own
	// build recorder (a Vite dev server: the host watches and checks it), nil when the dev loop (cargo-dev, go-dev)
	// writes the state itself; cancel ends the host's watcher.
	dir    string
	fp     func(string) string
	rec    *buildstate.Recorder
	cancel context.CancelFunc
}

// base is the state without asking the dev server anything (safe under the manager's lock).
func (s *server) base() host.PreviewStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := host.PreviewStatus{Status: s.status, Ready: s.ready, Error: s.err}
	if s.status != "exited" {
		st.URL = s.origin + "/"
	}
	return st
}

// snapshot is base plus, for a PublicOrigin project, the cargo-dev build state (one short request to the dev port).
func (s *server) snapshot() host.PreviewStatus {
	st := s.base()
	s.mu.Lock()
	pub, alive := s.publicOrigin, s.status != "exited"
	s.mu.Unlock()
	tracked := s.tracked()
	if !pub {
		if tracked != nil {
			if !alive && tracked.Phase == buildstate.Building {
				// The dev server died in the middle of a build (the recorder's last write may be older than the exit).
				cp := *tracked
				cp.Phase, cp.Error = buildstate.Failed, "the dev server exited"
				tracked = &cp
			}
			st.Build = &host.PreviewBuild{State: string(tracked.Phase), Step: tracked.Step, Compiled: tracked.Compiled, Tracked: tracked, CurrentFingerprint: s.currentFingerprint()}
		}
		return st
	}
	st.Log = s.out.Tail()
	if !alive {
		st.Build = &host.PreviewBuild{State: "failed", Log: lastLines(st.Log, 30), Tracked: tracked}
		return st
	}
	// A Cargo preview answers HTTP from its first second (the build status page holds the port), so "running" and
	// "ready" alone say nothing about the site: the cargo-dev status tells building, failed or the site itself.
	b := s.probeBuild()
	b.Tracked = tracked
	if tracked != nil {
		b.CurrentFingerprint = s.currentFingerprint()
		// The build state machine knows what the status page cannot: a rebuild behind a site that still runs, or a
		// failed rebuild (the old site keeps answering, so the page alone would say ready).
		switch tracked.Phase {
		case buildstate.Building:
			if b.State == "ready" {
				b.State, b.Step, b.Compiled = "building", tracked.Step, tracked.Compiled
			}
		case buildstate.Failed:
			b.State = "failed"
			if b.Log == "" {
				b.Log = tracked.Error
			}
		}
	}
	st.Build = &b
	switch b.State {
	case "building":
		st.Status, st.Ready = "starting", false
	case "failed":
		st.Status, st.Ready = "running", false
	default:
		st.Status, st.Ready = "running", true
	}
	return st
}

// tracked is the build state machine's state: the host's own recorder, or the file the dev loop writes in the project
// folder; nil when there is none yet.
func (s *server) tracked() *buildstate.State {
	if s.rec != nil {
		st := s.rec.State()
		return &st
	}
	if s.dir == "" {
		return nil
	}
	st, err := buildstate.Read(s.dir)
	if err != nil {
		return nil
	}
	return &st
}

func (s *server) currentFingerprint() string {
	if s.fp == nil || s.dir == "" {
		return ""
	}
	return buildstate.Hash(s.fp(s.dir))
}

// probeBuild asks the cargo-dev loop (cargodev.StatusPath on the dev port) where it is: JSON while the build status
// page holds the port, anything else is the running site, no answer is the site still starting.
func (s *server) probeBuild() host.PreviewBuild {
	client := &http.Client{Timeout: 800 * time.Millisecond}
	res, err := client.Get("http://127.0.0.1:" + strconv.Itoa(s.devPort) + cargodev.StatusPath)
	if err != nil {
		return host.PreviewBuild{State: "building", Step: "Starting the site"}
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusOK && strings.HasPrefix(res.Header.Get("content-type"), "application/json") {
		var j struct {
			Building bool   `json:"building"`
			Failed   bool   `json:"failed"`
			Step     string `json:"step"`
			Compiled int    `json:"compiled"`
			Log      string `json:"log"`
		}
		if json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&j) == nil {
			if j.Failed {
				return host.PreviewBuild{State: "failed", Step: j.Step, Compiled: j.Compiled, Log: j.Log}
			}
			return host.PreviewBuild{State: "building", Step: j.Step, Compiled: j.Compiled}
		}
	}
	return host.PreviewBuild{State: "ready"}
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// Status answers the project's preview state ("stopped" when none).
func (m *Manager) Status(id string) host.PreviewStatus {
	m.mu.Lock()
	s := m.projects[id]
	m.mu.Unlock()
	if s == nil {
		return host.PreviewStatus{Status: "stopped"}
	}
	return s.snapshot()
}

func freePort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port, nil
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// Ensure starts the project's dev server and proxy unless they run.
func (m *Manager) Ensure(id, dir string, p templates.Profile) (host.PreviewStatus, error) {
	if len(p.Dev) == 0 {
		return host.PreviewStatus{}, errors.New("the template has no dev server")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if s := m.projects[id]; s != nil {
		if st := s.base(); st.Status != "exited" {
			return st, nil
		}
		m.stopLocked(id)
	}
	devPort, err := freePort()
	if err != nil {
		return host.PreviewStatus{}, err
	}
	var ln net.Listener
	proxyPort := m.gatewayPort
	origin := "http://" + id + GatewayDomain + ":" + strconv.Itoa(proxyPort)
	if m.gatewayPort == 0 {
		if ln, err = net.Listen("tcp", "127.0.0.1:0"); err != nil {
			return host.PreviewStatus{}, err
		}
		proxyPort = ln.Addr().(*net.TCPAddr).Port
		origin = "http://127.0.0.1:" + strconv.Itoa(proxyPort)
	}
	closeLn := func() {
		if ln != nil {
			ln.Close()
		}
	}
	// The HMR client connects where the browser opened the page: the proxy port over ws, or, on a public gateway,
	// the TLS edge on 443 over wss (a page opened through the SSH tunnel then has no HMR; it still loads).
	hmrPort, hmrProtocol, publicHost := proxyPort, "ws", ""
	if m.publicSuffix != "" {
		hmrPort, hmrProtocol, publicHost = 443, "wss", id+"."+m.publicSuffix
	}
	argv := templates.Expand(p.Dev, devPort, hmrPort)
	var extra []string
	for k, v := range p.DevEnv {
		v = strings.ReplaceAll(strings.ReplaceAll(v, "{origin}", origin), "{hmrProtocol}", hmrProtocol)
		extra = append(extra, k+"="+templates.Expand([]string{v}, devPort, hmrPort)[0])
	}
	extra = append(extra, "PORT="+strconv.Itoa(devPort))
	// The dev server runs the project's vite.config (code the agent can write): isolated from the server (package
	// isolate), like the install.
	full, env, mode, err := isolate.Command(argv, isolate.Spec{Dir: dir, Env: append(append([]string{}, p.Env...), extra...), Writable: p.Writable, ReadOnly: p.ReadOnly})
	if err != nil {
		closeLn()
		return host.PreviewStatus{}, err
	}
	cmd := procgroup.Command(full[0], full[1:]...)
	cmd.Dir = dir
	cmd.Env = env
	out := &tailBuffer{max: 16 << 10}
	cmd.Stdout, cmd.Stderr = out, out
	// The build state (package buildstate): a dev loop that builds (cargo-dev, go-dev) writes it in the project folder
	// from inside the jail; for a Vite dev server the host is the recorder. Either way it starts idle: the state file
	// of an earlier run must not be taken for this one.
	fp := fingerprintFor(p.Runner)
	var rec *buildstate.Recorder
	var vw *viteWatch
	switch p.Runner {
	case "vite-bun":
		rec = buildstate.New(dir, "vite", func() string { return viteFingerprint(dir) })
		rec.Begin("Starting the dev server")
		vw = &viteWatch{dir: dir, base: "http://127.0.0.1:" + strconv.Itoa(devPort), rec: rec, client: &http.Client{Timeout: 20 * time.Second}, poll: time.Second}
		sink := &viteLineSink{rec: rec}
		vw.sink = sink
		cmd.Stdout, cmd.Stderr = io.MultiWriter(out, sink), io.MultiWriter(out, sink)
	case "cargo":
		buildstate.New(dir, "cargo-dev", nil)
	case "go-templ":
		buildstate.New(dir, "go-dev", nil)
	}
	procgroup.Prepare(cmd)
	if err := cmd.Start(); err != nil {
		closeLn()
		return host.PreviewStatus{}, fmt.Errorf("start %s: %v", argv[0], err)
	}
	procgroup.Attach(cmd)
	s := &server{
		id: id, cmd: cmd, done: make(chan struct{}), devPort: devPort, ln: ln, out: out,
		origin: origin, publicHost: publicHost, session: randomHex(24), status: "starting",
		grants: map[string]time.Time{}, publicOrigin: p.PublicOrigin,
		dir: dir, fp: fp, rec: rec,
	}
	s.handle = s.handler()
	if ln != nil {
		s.http = &http.Server{Handler: s.handle, ReadHeaderTimeout: 30 * time.Second}
		go func() { _ = s.http.Serve(ln) }()
	}
	var watchCtx context.Context
	if vw != nil {
		watchCtx, s.cancel = context.WithCancel(context.Background())
	}
	go func() {
		err := cmd.Wait()
		s.mu.Lock()
		s.status, s.ready = "exited", false
		if !s.stopping {
			s.err = strings.TrimSpace(fmt.Sprintf("dev server exited (%v)\n%s", err, out.String()))
		}
		s.mu.Unlock()
		if s.cancel != nil {
			s.cancel()
		}
		s.mu.Lock()
		stopping := s.stopping
		s.mu.Unlock()
		if s.rec != nil && !stopping {
			s.rec.Fail("the dev server exited (" + errText(err) + ")\n" + out.String())
		}
		close(s.done)
	}()
	if vw != nil {
		go vw.run(watchCtx, s.waitDevAnswer)
	}
	go s.waitReady()
	m.projects[id] = s
	m.log(fmt.Sprintf("preview %s: %s (%s, dev 127.0.0.1:%d, proxy %s)", id, strings.Join(argv, " "), mode, devPort, s.origin))
	return s.base(), nil
}

func errText(err error) string {
	if err == nil {
		return "exit 0"
	}
	return err.Error()
}

// fingerprintFor is the build-input fingerprint function of a runner (nil when the runner has none).
func fingerprintFor(runner string) func(string) string {
	switch runner {
	case "vite-bun":
		return viteFingerprint
	case "cargo":
		return cargodev.StateFingerprint
	case "go-templ":
		return godev.Fingerprint
	}
	return nil
}

// waitDevAnswer waits until the dev server answers HTTP on its port (or ctx ends, or the wait runs out).
func (s *server) waitDevAnswer(ctx context.Context) bool {
	client := &http.Client{Timeout: 3 * time.Second}
	deadline := time.Now().Add(readyWait)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return false
		case <-s.done:
			return false
		case <-time.After(300 * time.Millisecond):
		}
		if res, err := client.Get("http://127.0.0.1:" + strconv.Itoa(s.devPort) + "/"); err == nil {
			res.Body.Close()
			return true
		}
	}
	if s.rec != nil {
		s.rec.FailText("the dev server did not answer within " + readyWait.String())
	}
	return false
}

func (s *server) waitReady() {
	client := &http.Client{Timeout: 3 * time.Second}
	deadline := time.Now().Add(readyWait)
	for time.Now().Before(deadline) {
		select {
		case <-s.done:
			return
		case <-time.After(300 * time.Millisecond):
		}
		res, err := client.Get("http://127.0.0.1:" + strconv.Itoa(s.devPort) + "/")
		if err != nil {
			continue
		}
		res.Body.Close()
		if s.publicOrigin {
			// The build status page answers at once; a cold Rust build takes minutes and must not use up the wait.
			if b := s.probeBuild(); b.State == "building" {
				deadline = time.Now().Add(readyWait)
				continue
			}
		}
		s.mu.Lock()
		if s.status == "starting" {
			s.status, s.ready = "running", true
		}
		s.mu.Unlock()
		return
	}
	s.mu.Lock()
	if s.status == "starting" {
		s.err = "the dev server did not answer within " + readyWait.String() + "\n" + s.out.String()
	}
	s.mu.Unlock()
}

// Grant mints a one-time URL for the project's preview.
func (m *Manager) Grant(id string) (string, time.Time, error) {
	m.mu.Lock()
	s := m.projects[id]
	m.mu.Unlock()
	if s == nil {
		return "", time.Time{}, errors.New("the preview is not running; press Play first")
	}
	tok := randomHex(24)
	exp := time.Now().Add(grantTTL)
	s.mu.Lock()
	for t, e := range s.grants {
		if time.Now().After(e) {
			delete(s.grants, t)
		}
	}
	s.grants[tok] = exp
	s.mu.Unlock()
	return s.origin + "/?" + GrantParam + "=" + tok, exp, nil
}

// GrantPublic mints a one-time URL on the public gateway, https://<id>.<publicSuffix>/?__buildy_grant=... (ADR 0018);
// ok is false when the public gateway is off (the caller uses Grant).
func (m *Manager) GrantPublic(id string) (string, time.Time, bool, error) {
	if m.publicSuffix == "" {
		return "", time.Time{}, false, nil
	}
	u, exp, err := m.Grant(id)
	if err != nil {
		return "", time.Time{}, true, err
	}
	m.mu.Lock()
	s := m.projects[id]
	m.mu.Unlock()
	if s == nil || s.publicHost == "" {
		return "", time.Time{}, true, errors.New("the preview is not running; press Play first")
	}
	return "https://" + s.publicHost + strings.TrimPrefix(u, s.origin), exp, true, nil
}

// Stop stops the project's dev server and proxy.
func (m *Manager) Stop(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stopLocked(id)
}

func (m *Manager) stopLocked(id string) {
	s := m.projects[id]
	if s == nil {
		return
	}
	delete(m.projects, id)
	s.mu.Lock()
	s.stopping = true
	s.mu.Unlock()
	if s.cancel != nil {
		s.cancel()
	}
	procgroup.Stop(s.cmd, s.done, 5*time.Second)
	if s.http == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	_ = s.http.Shutdown(ctx)
	cancel()
	_ = s.http.Close()
}

// StopAll stops every dev server (app exit).
func (m *Manager) StopAll() {
	m.mu.Lock()
	ids := make([]string, 0, len(m.projects))
	for id := range m.projects {
		ids = append(ids, id)
	}
	m.mu.Unlock()
	var wg sync.WaitGroup
	for _, id := range ids {
		wg.Add(1)
		go func(id string) { defer wg.Done(); m.Stop(id) }(id)
	}
	wg.Wait()
}

// takeGrant consumes a valid grant.
func (s *server) takeGrant(tok string) bool {
	if tok == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	exp, ok := s.grants[tok]
	if !ok {
		return false
	}
	delete(s.grants, tok)
	return time.Now().Before(exp)
}

// isPublicHost: h is this preview's public name (no port, or :443).
func (s *server) isPublicHost(h string) bool {
	if s.publicHost == "" {
		return false
	}
	h = strings.TrimSuffix(strings.ToLower(h), ":443")
	return strings.TrimSuffix(h, ".") == s.publicHost
}

func (s *server) hostAllowed(h string) bool {
	if s.isPublicHost(h) {
		return true
	}
	u, _ := url.Parse(s.origin)
	if strings.HasSuffix(u.Hostname(), GatewayDomain) {
		return strings.EqualFold(h, u.Host)
	}
	port := u.Port()
	return h == "127.0.0.1:"+port || h == "localhost:"+port || h == "[::1]:"+port
}

func (s *server) sameOrigin(r *http.Request) bool {
	if r.Header.Get("Sec-Fetch-Site") == "same-origin" {
		return true
	}
	for _, v := range []string{r.Header.Get("Origin"), r.Header.Get("Referer")} {
		if v == "" || v == "null" {
			continue
		}
		u, err := url.Parse(v)
		if err == nil && u.Scheme == "http" && s.hostAllowed(u.Host) {
			return true
		}
	}
	return false
}

func (s *server) hasCookie(r *http.Request) bool {
	for _, name := range []string{cookieName, cookieName + "_lax"} {
		if c, err := r.Cookie(name); err == nil && subtle.ConstantTimeCompare([]byte(c.Value), []byte(s.session)) == 1 {
			return true
		}
	}
	return false
}

// allowFraming lets the Studio iframe show the preview: a site that sets X-Frame-Options or CSP frame-ancestors for
// production (the Go templ starter sends X-Frame-Options: DENY and frame-ancestors 'none') would otherwise be
// refused in the frame ("refused to connect"). The gateway only serves a request with a grant, its session cookie or a
// same-origin mark, so dropping these two protections here does not open the preview to other pages.
func allowFraming(res *http.Response) error {
	res.Header.Del("X-Frame-Options")
	for _, name := range []string{"Content-Security-Policy", "Content-Security-Policy-Report-Only"} {
		vals := res.Header.Values(name)
		if len(vals) == 0 {
			continue
		}
		res.Header.Del(name)
		for _, v := range vals {
			var keep []string
			for _, d := range strings.Split(v, ";") {
				if f := strings.Fields(d); len(f) > 0 && strings.EqualFold(f[0], "frame-ancestors") {
					continue
				}
				keep = append(keep, strings.TrimSpace(d))
			}
			if out := strings.Join(keep, "; "); strings.TrimSpace(out) != "" {
				res.Header.Add(name, out)
			}
		}
	}
	return nil
}

const deniedPage = `<!doctype html><meta charset="utf-8"><title>Preview locked</title>
<body style="font:16px system-ui;padding:32px;background:#111;color:#eee">
<h1 style="font-size:20px">This preview link has expired</h1>
<p>Open the preview again from VibeChat (Preview → Play, or “Open in new tab”).</p></body>`

const startingPage = `<!doctype html><meta charset="utf-8"><title>Starting</title>
<body style="font:16px system-ui;padding:32px;background:#111;color:#eee">
<h1 style="font-size:20px">This site is starting</h1>
<p>It was restarted with the server. Try again in a few seconds.</p></body>`

const notRunningPage = `<!doctype html><meta charset="utf-8"><title>No preview</title>
<body style="font:16px system-ui;padding:32px;background:#111;color:#eee">
<h1 style="font-size:20px">This preview is not running</h1>
<p>Start it from VibeChat (Preview → Play).</p></body>`

// dropPreviewCookies keeps the preview's own session cookies away from the dev server (project code must not see the
// secret that opens the preview) and leaves every other cookie of the app in place: a site's own sign-in session
// (the Go starter's site_session) has to reach the app.
func dropPreviewCookies(r *http.Request) {
	all := r.Cookies()
	r.Header.Del("Cookie")
	for _, c := range all {
		if c.Name == cookieName || c.Name == cookieName+"_lax" {
			continue
		}
		r.AddCookie(c)
	}
}

func (s *server) handler() http.Handler {
	target, _ := url.Parse("http://127.0.0.1:" + strconv.Itoa(s.devPort))
	rp := httputil.NewSingleHostReverseProxy(target)
	base := rp.Director
	rp.Director = func(r *http.Request) {
		pub := publicOrigin(r)
		base(r)
		r.Host = target.Host
		dropPreviewCookies(r)
		if s.publicOrigin {
			// The app sees the origin the browser opened: absolute URLs (vendor_asset) and its CSRF Origin check
			// use it. X-Forwarded-For is added by the proxy; the app trusts only this loopback peer.
			r.Header.Set("X-Forwarded-Host", strings.TrimPrefix(strings.TrimPrefix(pub, "https://"), "http://"))
			r.Header.Set("X-Forwarded-Proto", publicScheme(pub))
			return
		}
		if o := r.Header.Get("Origin"); o != "" {
			r.Header.Set("Origin", target.Scheme+"://"+target.Host)
		}
	}
	if !s.publicOrigin {
		// Dev servers (Vite, Go) are shown in the Studio iframe. An app that sets its own frame and cookie policy is not
		// weakened: it opens in its own window (Preview > open in a new window).
		rp.ModifyResponse = allowFraming
	}
	rp.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		w.Header().Set("content-type", "text/html; charset=utf-8")
		w.Header().Set("retry-after", "1")
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`<!doctype html><meta charset="utf-8"><meta http-equiv="refresh" content="1"><body style="font:16px system-ui;padding:32px;background:#111;color:#eee">Starting the dev server…</body>`))
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.hostAllowed(r.Host) {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}
		// A public request (through the TLS edge) proves itself with the grant or the cookie only: on the internet
		// Sec-Fetch-Site, Origin and Referer are whatever the client writes (ADR 0018).
		public := s.isPublicHost(r.Host)
		q := r.URL.Query()
		tok := q.Get(GrantParam)
		ok := s.takeGrant(tok)
		if ok {
			for _, c := range []*http.Cookie{
				{Name: cookieName, Value: s.session, Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteNoneMode, Partitioned: true},
				{Name: cookieName + "_lax", Value: s.session, Path: "/", HttpOnly: true, Secure: public, SameSite: http.SameSiteLaxMode},
			} {
				http.SetCookie(w, c)
			}
		}
		if !ok && siteAPIPath(r) {
			// The site's own API (managed mode, ADR 0017/0018): /mcp and /api/v1 reach the site without the preview's
			// session, which enforces its own bearer tokens and public read rules. On a public name and on the local
			// names alike (an MCP client such as Cursor on the desktop posts to http://<id>.preview.localhost:<port>/mcp
			// with a bearer token, no grant, cookie or Origin); the Host was checked above and the director drops the
			// preview's cookies.
			rp.ServeHTTP(w, r)
			return
		}
		if !ok && !s.hasCookie(r) && (public || !s.sameOrigin(r)) {
			w.Header().Set("content-type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(deniedPage))
			return
		}
		if tok != "" {
			q.Del(GrantParam)
			r.URL.RawQuery = q.Encode()
		}
		rp.ServeHTTP(w, r)
	})
}

// siteAPIPath: the request is for the site's own API, /mcp or /api/v1 (exact, or below), on a clean path. A path that
// a later normalization could move elsewhere ("/api/v1/../admin", "//", an encoded slash or dot) does not count, so it
// stays behind the preview's auth.
func siteAPIPath(r *http.Request) bool {
	p := r.URL.Path
	if p == "" || strings.Contains(p, "//") || strings.Contains(p, "\\") {
		return false
	}
	if raw := strings.ToLower(r.URL.RawPath); strings.Contains(raw, "%2f") || strings.Contains(raw, "%2e") || strings.Contains(raw, "%5c") {
		return false
	}
	if c := path.Clean(p); c != p && c+"/" != p {
		return false
	}
	for _, root := range []string{"/mcp", "/api/v1"} {
		if p == root || strings.HasPrefix(p, root+"/") {
			return true
		}
	}
	return false
}

// tailBuffer keeps the last max bytes written.
type tailBuffer struct {
	mu  sync.Mutex
	max int
	buf bytes.Buffer
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf.Write(p)
	if over := t.buf.Len() - t.max; over > 0 {
		t.buf.Next(over)
	}
	return len(p), nil
}

// Tail is everything kept (the last max bytes).
func (t *tailBuffer) Tail() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.buf.String()
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	s := t.buf.String()
	if i := strings.LastIndexByte(s, '\n'); i > 0 && len(s) > 4000 {
		s = s[len(s)-4000:]
	}
	return s
}
