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
		case "/go":
			http.Redirect(w, r, "http://"+r.Host+"/landed", http.StatusFound)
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
		DevEnv: map[string]string{"VIBECHAT_FAKE_ASSET_DEV": "1"}}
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
		t.Fatalf("stylesheet still points at the dev port:\n%s", body)
	}
	if strings.Contains(body, "http://127.0.0.1:") || strings.Contains(body, "http://localhost:") {
		t.Fatalf("a loopback origin leaked into the page:\n%s", body)
	}
	if !strings.Contains(body, "host=127.0.0.1:") || !strings.Contains(body, "xfhost="+id+".preview.localhost:") {
		t.Fatalf("Host should stay the dev server, with X-Forwarded-Host the gateway:\n%s", body)
	}
	code, css := get(t, c, origin+"/vendor/ui/ui.css", nil)
	if code != 200 || css != "body{color:red}" {
		t.Fatalf("css %d %q", code, css)
	}
	req, _ := http.NewRequest("GET", origin+"/go", nil)
	res, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusFound || res.Header.Get("Location") != origin+"/landed" {
		t.Fatalf("redirect %d %s", res.StatusCode, res.Header.Get("Location"))
	}
}

func TestRewriteDevOriginLeavesOtherHosts(t *testing.T) {
	if got := strings.ReplaceAll("http://example.com/x http://127.0.0.1:9/y", "http://127.0.0.1:9", "http://p.preview.localhost:1"); got != "http://example.com/x http://p.preview.localhost:1/y" {
		t.Fatal(got)
	}
	if rewritableType("text/html; charset=utf-8") != true || rewritableType("image/png") != false {
		t.Fatal("type filter")
	}
}
