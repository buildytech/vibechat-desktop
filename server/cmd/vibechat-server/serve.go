package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	vibechat "github.com/buildytech/vibechat-desktop"
	"github.com/buildytech/vibechat-desktop/internal/appid"
	"github.com/buildytech/vibechat-desktop/internal/privfile"
	"github.com/buildytech/vibechat-desktop/internal/webapp"
	"github.com/buildytech/vibechat-desktop/protocol/auth"
	assets "github.com/buildytech/vibechat-desktop/server"
	"github.com/buildytech/vibechat-desktop/server/internal/credentials"
	"github.com/buildytech/vibechat-desktop/server/internal/host"
	"github.com/buildytech/vibechat-desktop/server/internal/hostwire"
	"github.com/buildytech/vibechat-desktop/server/internal/isolate"
	"github.com/buildytech/vibechat-desktop/server/internal/preview"
	"github.com/buildytech/vibechat-desktop/server/internal/providers"
	"github.com/buildytech/vibechat-desktop/server/internal/rustinstall"
	"github.com/buildytech/vibechat-desktop/server/internal/sandbox"
	"github.com/buildytech/vibechat-desktop/server/internal/templates"
)

func envOr(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

// loopbackAddr checks that addr is a loopback IP literal with a port: the server has no TLS and trusts the tunnel.
func loopbackAddr(addr string) (int, error) {
	h, ps, err := net.SplitHostPort(addr)
	if err != nil {
		return 0, err
	}
	ip := net.ParseIP(h)
	if ip == nil || !ip.IsLoopback() {
		return 0, fmt.Errorf("%s is not a loopback address: the server listens on 127.0.0.1 only (the desktop app reaches it through SSH)", addr)
	}
	port, err := strconv.Atoi(ps)
	if err != nil || port <= 0 || port > 65535 {
		return 0, fmt.Errorf("%s: bad port", addr)
	}
	return port, nil
}

// instanceID is the install's stable random id (hello.instanceId), made on first start.
func instanceID(p paths) (string, error) {
	if raw, err := privfile.Read(p.instanceID()); err == nil {
		if id := strings.TrimSpace(string(raw)); len(id) >= 16 {
			return id, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	id := hex.EncodeToString(b)
	return id, privfile.Write(p.instanceID(), []byte(id+"\n"))
}

// checkSeamAuth: the session constants of the pinned contract are the ones internal/auth speaks.
func checkSeamAuth(s host.Seam) error {
	a := s.Auth
	if a.SessionPath != auth.SessionPath || a.Cookie != auth.SessionCookie || a.TicketParam != auth.TicketParam ||
		time.Duration(a.TicketTTLSeconds)*time.Second != auth.TicketTTL {
		return fmt.Errorf("host-seam.json auth %+v does not match internal/auth", a)
	}
	return nil
}

// apiHandler is the server's front door: the session exchange, the seam and the Studio bundle, all behind the host
// token (hello and the session exchange are public), on loopback Host names only.
func apiHandler(s host.Seam, seam http.Handler, ta *auth.TokenAuth, studio http.Handler) http.Handler {
	return apiHandlerOpts(s, seam, ta, studio, browserOpts{})
}

// browserOpts is the private-browser profile (ADR 0003): the owner's domain(s) behind their TLS reverse proxy and the
// token sign-in form. Both off by default: the desktop app reaches the server through its SSH tunnel only.
type browserOpts struct {
	Hosts []string
	Login bool
	// TrustedProxies: peers whose X-Forwarded-For names the client of a sign-in attempt (VIBECHAT_TRUSTED_PROXIES).
	TrustedProxies []netip.Prefix
}

func apiHandlerOpts(s host.Seam, seam http.Handler, ta *auth.TokenAuth, studio http.Handler, o browserOpts) http.Handler {
	mux := http.NewServeMux()
	mux.Handle(s.Auth.SessionPath, ta.SessionHandler())
	if o.Login {
		mux.Handle(auth.LoginPath, ta.LoginHandlerOpts(auth.LoginOptions{Hosts: o.Hosts, TrustedProxies: o.TrustedProxies}))
	}
	ta.SessionRoutes(mux, o.Login)
	mux.Handle("/", host.Middleware(s.Prefix, seam)(studio))
	hello := s.Prefix + "/host/hello"
	public := func(r *http.Request) bool {
		return (r.URL.Path == hello && r.Method == http.MethodGet) || r.URL.Path == s.Auth.SessionPath ||
			(o.Login && r.URL.Path == auth.LoginPath) || r.URL.Path == auth.LogoutPath
	}
	guarded := auth.MiddlewareHosts(ta, s.Prefix, public, o.Hosts, mux)
	// hello without a session on one of the owner's domains (the edge's /healthz) says only that the server is up:
	// no version, instance id or capabilities for strangers. On a loopback Host (the desktop app's tunnel, the
	// provisioning check) it stays the full HostHello the app needs before it signs in.
	inner := http.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == hello && r.Method == http.MethodGet && !auth.LoopbackHost(r.Host) && auth.AllowedHost(r.Host, o.Hosts) {
			if _, err := ta.Authenticate(r); err != nil {
				w.Header().Set("content-type", "application/json")
				w.Header().Set("cache-control", "no-store")
				_, _ = w.Write([]byte(`{"ok":true,"status":"ok"}` + "\n"))
				return
			}
		}
		guarded.ServeHTTP(w, r)
	}))
	if o.Login || len(o.Hosts) > 0 {
		inner = sameSiteGuard(inner)
	}
	if !o.Login {
		return inner
	}
	// A browser without a session goes to the sign-in form instead of a plain 401.
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/" && auth.AllowedHost(r.Host, o.Hosts) {
			if _, err := ta.Authenticate(r); err != nil {
				http.Redirect(w, r, auth.LoginPath, http.StatusSeeOther)
				return
			}
		}
		inner.ServeHTTP(w, r)
	})
}

// sameSiteGuard (private-browser profile, ADR 0018): previews live on sibling names of the owner's domain
// (<id>.preview.app.example), which browsers count as the same site, so the SameSite=Strict session cookie would ride
// along on a request a preview page (project code) sends to the Studio's origin. Requests the browser marks as coming
// from another origin of the site, or from another site, are refused unless they are plain top-level GET/HEAD
// navigations; without Fetch Metadata, a state-changing request whose Origin is not this host is refused. Clients
// that are not browsers (Bearer, the edge's health check) send none of these headers.
func sameSiteGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if crossOriginRefused(r) {
			w.Header().Set("content-type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte("cross-origin request refused\n"))
			return
		}
		next.ServeHTTP(w, r)
	})
}

func crossOriginRefused(r *http.Request) bool {
	safe := r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions
	switch r.Header.Get("Sec-Fetch-Site") {
	case "same-site", "cross-site":
		return !(r.Header.Get("Sec-Fetch-Mode") == "navigate" && (r.Method == http.MethodGet || r.Method == http.MethodHead))
	case "same-origin", "none":
		return false
	}
	if safe {
		return false
	}
	o := r.Header.Get("Origin")
	if o == "" {
		return false
	}
	u, err := url.Parse(o)
	return err != nil || !strings.EqualFold(u.Host, r.Host)
}

// previewFrameSources are the origins the Studio may frame: the loopback preview gateway and per-project ports (the
// desktop app's tunnel) and, with a public suffix, https://*.<suffix> (ADR 0018).
func previewFrameSources(publicSuffix string) []string {
	src := []string{"http://*.localhost:*", "http://localhost:*", "http://127.0.0.1:*"}
	if publicSuffix != "" {
		src = append(src, "https://*."+publicSuffix)
	}
	return src
}

func splitHosts(v string) []string {
	var out []string
	for _, h := range strings.Split(v, ",") {
		if h = strings.TrimSpace(h); h != "" {
			out = append(out, h)
		}
	}
	return out
}

// exitRestart is the exit code of a restart the server asked for (Apply of the providers): non-zero, so the unit's
// Restart=on-failure starts it again; 75 is EX_TEMPFAIL.
const exitRestart = 75

func serve(p paths, args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	listen := fs.String("listen", envOr("VIBECHAT_LISTEN", defaultListen), "API + Studio address (loopback only)")
	previewListen := fs.String("preview-listen", envOr("VIBECHAT_PREVIEW_LISTEN", defaultPreviewListen), "preview gateway address (loopback only)")
	allowedHosts := fs.String("allowed-host", os.Getenv("VIBECHAT_ALLOWED_HOSTS"), "private-browser: comma-separated domain(s) served by your TLS reverse proxy")
	previewSuffix := fs.String("preview-public-suffix", os.Getenv("VIBECHAT_PREVIEW_PUBLIC_SUFFIX"), "private-browser: previews also answer https://<id>.<suffix>/ behind your TLS edge (ADR 0018), e.g. preview.app.example.com")
	trustedProxies := fs.String("trusted-proxies", os.Getenv("VIBECHAT_TRUSTED_PROXIES"), "private-browser: comma-separated addresses/prefixes of the TLS edge whose X-Forwarded-For names the client (sign-in rate limit), e.g. 127.0.0.1 behind a local forwarder")
	sitesTarget := fs.String("sites-target", os.Getenv("VIBECHAT_SITES_TARGET"), "private-browser: custom domains of published sites CNAME to this name, whose A records are this server (ADR 0020), e.g. sites.example.com; needs --preview-public-suffix")
	sitesAddrs := fs.String("sites-addresses", os.Getenv("VIBECHAT_SITES_ADDRESSES"), "private-browser: the server's public IPv4 address(es) for apex custom domains (default: the A records of --sites-target)")
	browserLogin := fs.Bool("browser-login", os.Getenv("VIBECHAT_BROWSER_LOGIN") == "1", "private-browser: sign in with the host token in a browser form (/auth/login)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	fail := func(err error) int {
		log.Printf("vibechat-server: %v", err)
		return 1
	}
	if _, err := loopbackAddr(*listen); err != nil {
		return fail(err)
	}
	previewPort, err := loopbackAddr(*previewListen)
	if err != nil {
		return fail(err)
	}
	seam, err := host.LoadSeam(vibechat.HostSeam())
	if err != nil {
		return fail(err)
	}
	if err := checkSeamAuth(seam); err != nil {
		return fail(err)
	}
	ta, err := auth.LoadTokenAuth(p.tokenHash())
	if err != nil {
		return fail(err)
	}
	if err := ta.UseTOTPFile(filepath.Join(filepath.Dir(p.tokenHash()), "totp.json")); err != nil {
		return fail(err)
	}
	id, err := instanceID(p)
	if err != nil {
		return fail(fmt.Errorf("instance id: %w", err))
	}
	keys := p.keys()
	if err := keys.Check(); err != nil {
		log.Printf("cursor key not used: %v", err)
	}
	// Pi provider keys: from credential files into memory, never in this process's environment (and so never in a
	// child's or in /proc/<pid>/environ).
	creds, problems := credentials.Load(credentials.Dirs(p.data)...)
	for _, pr := range problems {
		log.Print(pr)
	}
	log.Printf("provider credentials: %s", creds.Describe())
	// The last log lines of this run, for Settings > Server when the journal is not readable.
	ring := newLogRing(2000)
	log.SetOutput(io.MultiWriter(log.Writer(), ring))
	logf := func(s string) { log.Print(s) }
	// Project tools (bun install, the dev server) never see the data folder: secrets, auth, other projects.
	isolate.Configure(isolate.Config{Hide: append([]string{p.data}, credentials.Dirs(p.data)...), Require: isolate.RequireFromEnv()})
	// Layer templates (the Go starter) are downloaded once per pinned commit, checked, and kept here.
	templates.SetCacheDir(filepath.Join(p.data, "cache", "templates"))
	switch mode, err := isolate.Mode(); {
	case mode == "":
		return fail(err)
	case err != nil:
		log.Printf("WARNING: project tools run with a clean environment only, not isolated from the data folder: %v", err)
	default:
		log.Printf("project tools: %s", mode)
	}
	// Rust projects (ADR 0005): the pinned toolchain's bin folders on PATH and the shared CARGO_HOME, so the agent's
	// shell (the bridge inherits this environment) runs cargo offline against the crates the host fetched.
	if cache := isolate.RustCache(); cache != "" {
		_ = os.Setenv("PATH", rustinstall.ServerPath(cache, os.Getenv("PATH")))
		for _, kv := range rustinstall.AgentEnv(cache) {
			k, v, _ := strings.Cut(kv, "=")
			_ = os.Setenv(k, v)
		}
	}
	// The container has Bun only: node → bun, so the checks' `#!/usr/bin/env node` tools run (agent and Studio).
	if node, err := sandbox.EnsureNode(exec.LookPath); err != nil {
		log.Printf("node: %v", err)
	} else if node != "" {
		log.Printf("node: %s", node)
	}
	gw := preview.NewGateway(logf, previewPort)
	if err := gw.SetPublicSuffix(*previewSuffix); err != nil {
		return fail(err)
	}
	if sfx := gw.PublicSuffix(); sfx != "" {
		log.Printf("preview gateway: public https://<id>.%s/ (TLS ask %s)", sfx, preview.AskPath)
		if h := preview.SameSiteAsStudio(sfx, splitHosts(*allowedHosts)); h != "" {
			log.Printf("preview gateway: %s is on the same site as the Studio (%s): previews are same-site with it; a separate registrable domain is stronger (docs/operations/preview-domain.md)", sfx, h)
		}
	}
	sites, err := sitesOptions(*sitesTarget, *sitesAddrs, gw.PublicSuffix(), splitHosts(*allowedHosts), logf)
	if err != nil {
		return fail(err)
	}
	cont, err := loadContour(p)
	if err != nil {
		return fail(fmt.Errorf("contour: %w", err))
	}
	log.Printf("contour: runtime %s%s", cont.RuntimeID(), map[bool]string{true: ", provider " + cont.Provider, false: ""}[cont.UsesPi()])
	// Settings > Agents > Pi > Providers (ADR 0026): edits contour.json and the data folder's credentials; Apply ends
	// this process with exitRestart so systemd (Restart=on-failure) starts it again with the saved contour.
	restartc := make(chan struct{}, 1)
	prov := providers.New(p.contourFile(), credentials.DataDir(p.data), creds, func(path string) error { return ownLikeData(p.data, path) },
		func() {
			select {
			case restartc <- struct{}{}:
			default:
			}
		})
	h, closeHost, err := hostwire.New(seam, hostwire.Config{
		DataDir: p.data, ProjectsDir: p.projects, Keys: keys, Preview: gw, Contour: cont,
		InstanceID: id, PreviewPort: previewPort, Tickets: ta,
		Diagnostics: newServerDiag(p, *listen, ring), Updater: newServerUpdate(p), Bearer: ta.Bearer,
		Managed: managedOptions(p), ProviderEnv: creds.Getenv, Sites: sites,
		Git:       &host.GitOptions{Dir: filepath.Join(p.data, "git"), Key: strings.TrimSpace(creds.Getenv("VIBECHAT_GITVAULT_KEY"))},
		Providers: prov,
	})
	if err != nil {
		return fail(err)
	}
	defer closeHost()
	// A managed site comes back by itself: the host starts it at boot, and the gateway starts it on the first request.
	gw.SetRevive(h.ReviveManaged)
	// A managed site the owner stopped starts on an API request (/mcp, /api/v1) with one of its active tokens.
	gw.SetWake(h.WakeManaged)
	if sites != nil {
		gw.SetSites(h)
	}
	if h.Capabilities().AgentUnsandboxed {
		log.Print("WARNING: the agent runs without the SDK sandbox on this machine; run `vibechat-server doctor`")
	}

	apiLn, err := net.Listen("tcp", *listen)
	if err != nil {
		return fail(err)
	}
	gwLn, err := net.Listen("tcp", *previewListen)
	if err != nil {
		apiLn.Close()
		return fail(err)
	}
	// No WriteTimeout: the event stream (SSE) and a long agent run stay open; idle keep-alives close.
	trusted, err := auth.ParseTrustedProxies(*trustedProxies)
	if err != nil {
		apiLn.Close()
		gwLn.Close()
		return fail(fmt.Errorf("trusted proxies: %w", err))
	}
	bo := browserOpts{Hosts: splitHosts(*allowedHosts), Login: *browserLogin, TrustedProxies: trusted}
	if bo.Login || len(bo.Hosts) > 0 {
		log.Printf("private-browser: hosts %v, browser sign-in %v, trusted proxies %v, two-factor %v", bo.Hosts, bo.Login, bo.TrustedProxies, ta.TOTPEnabled())
	}
	site := assets.Frontend()
	studio := webapp.WithCSP(webapp.Handler(site), webapp.CSP(site, previewFrameSources(gw.PublicSuffix())))
	api := &http.Server{Handler: apiHandlerOpts(seam, h, ta, studio, bo), ReadHeaderTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute}
	pv := &http.Server{Handler: gw.Gateway(), ReadHeaderTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute}
	errc := make(chan error, 2)
	go func() { errc <- api.Serve(apiLn) }()
	go func() { errc <- pv.Serve(gwLn) }()
	log.Printf("vibechat-server %s: api %s, preview gateway %s, data %s, instance %s", appid.Version, apiLn.Addr(), gwLn.Addr(), p.data, id)

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	code := 0
	select {
	case s := <-sig:
		log.Printf("vibechat-server: %v, stopping", s)
	case err := <-errc:
		log.Printf("vibechat-server: %v", err)
		code = 1
	case <-restartc:
		log.Printf("vibechat-server: restarting to apply the saved providers (exit %d; systemd starts the server again)", exitRestart)
		code = exitRestart
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = api.Shutdown(ctx)
	_ = pv.Shutdown(ctx)
	closeHost()
	return code
}
