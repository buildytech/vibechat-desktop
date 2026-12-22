package remote

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/buildytech/vibechat-desktop/internal/webapp"
)

// rigStudio is the bundled Studio handler the test rig's Manager serves (nil: every path goes through the tunnel).
var rigStudio http.Handler

func TestSessionPathIsUnderTheAPIPrefix(t *testing.T) {
	if SessionPath != "/v1/auth/session" {
		t.Fatalf("SessionPath = %q, want /v1/auth/session", SessionPath)
	}
}

// TestBundledStudioServedLocally: when connected, "/" and client routes get the bundled Studio from the app itself,
// while /v1/host/hello and /v1/auth/session?ticket=… (with its Set-Cookie) still go through the tunnel.
func TestBundledStudioServedLocally(t *testing.T) {
	const page = "<!doctype html><title>bundled studio</title>"
	rigStudio = webapp.Handler(fstest.MapFS{
		"index.html":    {Data: []byte(page)},
		"assets/app.js": {Data: []byte("console.log(1)")},
	})
	t.Cleanup(func() { rigStudio = nil })
	r := newRig(t, 1)
	if conn := r.connect(testToken); conn.Problem != nil {
		t.Fatalf("connect: %+v", conn.Problem)
	}
	u := r.navigated()
	origin := u[:strings.Index(u, "/v1/auth/")]
	c := browser(t)
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := c.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 200 || !strings.Contains(res.Header.Get("Set-Cookie"), "=") {
		t.Fatalf("session exchange through the tunnel: %d cookie=%q", res.StatusCode, res.Header.Get("Set-Cookie"))
	}
	get := func(path string) (int, string) {
		res, err := c.Get(origin + path)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(res.Body)
		res.Body.Close()
		return res.StatusCode, string(b)
	}
	for _, p := range []string{"/", "/p/abc", "/settings"} {
		if code, body := get(p); code != 200 || body != page {
			t.Fatalf("GET %s: %d %q, want the bundled Studio", p, code, body)
		}
	}
	if code, body := get("/assets/app.js"); code != 200 || body != "console.log(1)" {
		t.Fatalf("asset: %d %q", code, body)
	}
	if code, body := get("/v1/host/hello"); code != 200 || strings.Contains(body, "bundled studio") {
		t.Fatalf("hello through the tunnel: %d %q", code, body)
	}
	if code, _ := get("/v1/host/capabilities"); code != 200 {
		t.Fatalf("seam with the session cookie: %d", code)
	}
}
