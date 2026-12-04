package preview

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/buildytech/vibechat-desktop/server/internal/templates"
)

// TestHelperAssetDevServer is a fake site that emits absolute asset URLs the way Laravel Rust
// does (from X-Forwarded-Host when present, else Host) and a Host-only redirect.
func TestHelperAssetDevServer(t *testing.T) {
	if os.Getenv("VIBECHAT_FAKE_ASSET_DEV") != "1" {
		t.Skip("helper")
	}
	port := os.Args[len(os.Args)-1]
	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/vendor/ui/ui.css":
			w.Header().Set("content-type", "text/css; charset=utf-8")
			_, _ = io.WriteString(w, "body{color:red}")
			return
		case "/echo":
			w.Header().Set("X-Frame-Options", "SAMEORIGIN")
			w.Header().Set("Content-Security-Policy", "frame-ancestors 'self'")
			w.Header().Add("Set-Cookie", "app_session=1; Path=/; HttpOnly; SameSite=Lax")
			fmt.Fprintf(w, "origin=%s xff=%q appurl=%s tp=%s", r.Header.Get("Origin"), r.Header.Get("X-Forwarded-For"), os.Getenv("APP_URL"), os.Getenv("TRUSTED_PROXIES"))
			return
		}
		host := r.Header.Get("X-Forwarded-Host")
		if host == "" {
			host = r.Host
		}
		proto := r.Header.Get("X-Forwarded-Proto")
		if proto == "" {
			proto = "http"
		}
		w.Header().Set("content-type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<link rel="stylesheet" href="%s://%s/vendor/ui/ui.css"> host=%s xfhost=%s also=http://%s/vendor/ui/ui.css`,
			proto, host, r.Host, r.Header.Get("X-Forwarded-Host"), r.Host)
	})
	_ = http.ListenAndServe("127.0.0.1:"+port, nil)
}

func assetProfile() templates.Profile {
	return templates.Profile{ID: "fake-asset", Dev: []string{os.Args[0], "-test.run=^TestHelperAssetDevServer$", "--", "{port}"},
		DevEnv:       map[string]string{"VIBECHAT_FAKE_ASSET_DEV": "1", "APP_URL": "{origin}", "TRUSTED_PROXIES": "127.0.0.1"},
		PublicOrigin: true}
}

func TestGatewayRewritesAbsoluteAssetURLs(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	addr := ln.Addr().String()
	m := NewGateway(func(s string) { t.Log(s) }, port)
	srv := &http.Server{Handler: m.Gateway()}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	t.Cleanup(m.StopAll)

	const id = "cc33cc33cc33cc33cc33cc33cc33cc33"
	if _, err := m.Ensure(id, t.TempDir(), assetProfile()); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for !m.Status(id).Ready {
		if time.Now().After(deadline) {
			t.Fatalf("never ready: %+v", m.Status(id))
		}
		time.Sleep(100 * time.Millisecond)
	}
	origin := "http://" + id + ".preview.localhost:" + strconv.Itoa(port)
	tr := &http.Transport{DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}}
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Transport: tr, Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	grant, _, err := m.Grant(id)
	if err != nil {
		t.Fatal(err)
	}
	code, body := get(t, c, grant, nil)
	if code != 200 {
		t.Fatalf("page %d %s", code, body)
	}
	if !strings.Contains(body, `href="`+origin+`/vendor/ui/ui.css"`) {
		t.Fatalf("stylesheet does not use the browser's origin:\n%s", body)
	}
	if !strings.Contains(body, "host=127.0.0.1:") || !strings.Contains(body, "xfhost="+id+".preview.localhost:") {
		t.Fatalf("Host stays the dev server, X-Forwarded-Host is the gateway origin:\n%s", body)
	}
	code, css := get(t, c, origin+"/vendor/ui/ui.css", nil)
	if code != 200 || css != "body{color:red}" {
		t.Fatalf("css %d %q", code, css)
	}
	// The app's own security headers and cookies pass untouched, Origin reaches it as the browser sent it,
	// the app learns its public URL, and trusts the loopback proxy only.
	req, _ := http.NewRequest("GET", origin+"/echo", nil)
	req.Header.Set("Origin", origin)
	res, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	echo := string(b)
	if res.Header.Get("X-Frame-Options") != "SAMEORIGIN" || !strings.Contains(res.Header.Get("Content-Security-Policy"), "frame-ancestors 'self'") {
		t.Fatalf("frame headers were changed: %v", res.Header)
	}
	if c := res.Header.Values("Set-Cookie"); len(c) != 1 || !strings.Contains(c[0], "SameSite=Lax") {
		t.Fatalf("app cookie changed: %v", c)
	}
	for _, want := range []string{"origin=" + origin, "xff=\"127.0.0.1\"", "appurl=" + origin, "tp=127.0.0.1"} {
		if !strings.Contains(echo, want) {
			t.Fatalf("echo lacks %s: %s", want, echo)
		}
	}
	if strings.Contains(echo, "tp=*") {
		t.Fatal("proxy trust must be the exact loopback address")
	}
}

func TestPublicOriginPrefersTheFrontProxy(t *testing.T) {
	r, _ := http.NewRequest("GET", "http://a.preview.localhost:8091/", nil)
	if got := publicOrigin(r); got != "http://a.preview.localhost:8091" {
		t.Fatal(got)
	}
	r.Header.Set("X-Forwarded-Proto", "HTTPS")
	r.Header.Set("X-Forwarded-Host", "a.preview.example.com, other")
	if got := publicOrigin(r); got != "https://a.preview.example.com" {
		t.Fatal(got)
	}
}
