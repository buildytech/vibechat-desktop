package preview

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestPublicGateway (ADR 0018): <id>.<suffix> reaches the preview with a grant or its Secure cookie only (the
// browser-only same-origin marks are forgeable on the internet); the localhost names keep their rules; the TLS ask
// answers only for a running preview.
func TestPublicGateway(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	addr := ln.Addr().String()
	dir := t.TempDir()
	m := NewGateway(func(s string) { t.Log(s) }, port)
	if err := m.SetPublicSuffix("Preview.Example.Test."); err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: m.Gateway()}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	t.Cleanup(m.StopAll)

	const a, b = "aa11aa11aa11aa11aa11aa11aa11aa11", "bb22bb22bb22bb22bb22bb22bb22bb22"
	if _, err := m.Ensure(a, dir, fakeProfile()); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for !m.Status(a).Ready {
		if time.Now().After(deadline) {
			t.Fatalf("never ready: %+v", m.Status(a))
		}
		time.Sleep(100 * time.Millisecond)
	}
	ps := strconv.Itoa(port)
	pub := a + ".preview.example.test"
	// The status URL stays the tunnel name.
	if got := m.Status(a).URL; got != "http://"+a+".preview.localhost:"+ps+"/" {
		t.Fatalf("status url %s", got)
	}
	tr := &http.Transport{DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}}
	c := &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	// do sends to the gateway with an explicit Host (the edge passes the public name on, no port).
	do := func(host, path string, hdr map[string]string) (*http.Response, string) {
		t.Helper()
		req, _ := http.NewRequest("GET", "http://"+addr+path, nil)
		req.Host = host
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		res, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		body, _ := io.ReadAll(res.Body)
		return res, string(body)
	}

	for _, hdr := range []map[string]string{
		nil,
		{"Sec-Fetch-Site": "same-origin"},
		{"Origin": "https://" + pub},
		{"Referer": "https://" + pub + "/"},
		{"Origin": "http://" + pub},
	} {
		if res, _ := do(pub, "/", hdr); res.StatusCode != 403 {
			t.Fatalf("public without grant or cookie %v: %d", hdr, res.StatusCode)
		}
	}
	grant, _, on, err := m.GrantPublic(a)
	if err != nil || !on || !strings.HasPrefix(grant, "https://"+pub+"/?"+GrantParam+"=") {
		t.Fatalf("grant %q %v %v", grant, on, err)
	}
	gu, _ := url.Parse(grant)
	res, body := do(pub, "/?"+gu.RawQuery, nil)
	if res.StatusCode != 200 || !strings.Contains(body, "hmr=443") || !strings.Contains(body, "proto=wss") || strings.Contains(body, GrantParam) {
		t.Fatalf("granted: %d %s", res.StatusCode, body)
	}
	var session string
	for _, ck := range res.Cookies() {
		if !ck.Secure || !ck.HttpOnly || ck.Domain != "" {
			t.Fatalf("cookie %s must be Secure, HttpOnly and host-only: %+v", ck.Name, ck)
		}
		session = ck.Value
	}
	if session == "" {
		t.Fatal("no session cookie")
	}
	if res, _ := do(pub, "/?"+gu.RawQuery, nil); res.StatusCode != 403 {
		t.Fatal("a grant opened the preview twice")
	}
	for _, name := range []string{cookieName, cookieName + "_lax"} {
		res, body := do(pub+":443", "/src/main.ts", map[string]string{"Cookie": name + "=" + session})
		if res.StatusCode != 200 || strings.Contains(body, session) {
			t.Fatalf("cookie %s: %d %s", name, res.StatusCode, body)
		}
	}
	if res, _ := do(pub, "/", map[string]string{"Cookie": cookieName + "=" + strings.Repeat("0", len(session))}); res.StatusCode != 403 {
		t.Fatal("a wrong cookie opened the preview")
	}
	// The site's own API passes without the preview's session (the site checks its bearer tokens); nothing else does.
	for _, pth := range []string{"/mcp", "/mcp/", "/mcp/sse", "/api/v1", "/api/v1/entries", "/api/v1/entries?page=2"} {
		if res, body := do(pub, pth, nil); res.StatusCode != 200 || !strings.Contains(body, "page /") {
			t.Errorf("site API %s: %d %s", pth, res.StatusCode, body)
		}
	}
	for _, pth := range []string{"/api/v1/../admin", "/mcp/../admin", "/api/v1%2f..%2fadmin", "/api/v1/%2e%2e/admin", "//api/v1/x", "/api/v2", "/mcpx", "/api", "/admin"} {
		if res, _ := do(pub, pth, nil); res.StatusCode != 403 {
			t.Errorf("%s without session: %d, want 403", pth, res.StatusCode)
		}
	}
	// The site's API answers on the tunnel name too (an MCP client on the desktop): the site checks its tokens.
	if res, _ := do(a+".preview.localhost:"+ps, "/api/v1/entries", nil); res.StatusCode != 200 {
		t.Errorf("site API on the tunnel name: %d", res.StatusCode)
	}
	// The tunnel name keeps the same-origin rule (browser headers cannot be forged through the SSH tunnel's origin).
	if res, _ := do(a+".preview.localhost:"+ps, "/", map[string]string{"Sec-Fetch-Site": "same-origin"}); res.StatusCode != 200 {
		t.Fatalf("localhost same-origin: %d", res.StatusCode)
	}
	// Wrong names: another port, another suffix, not a project, not running.
	for _, h := range []string{pub + ":8443", a + ".preview.example.test.evil", a + ".evil.example.test", "evil.preview.example.test", b + ".preview.example.test"} {
		if res, _ := do(h, "/", map[string]string{"Cookie": cookieName + "=" + session}); res.StatusCode != 404 {
			t.Errorf("%s: %d, want 404", h, res.StatusCode)
		}
	}
	// On-demand TLS ask (the edge calls it on the gateway's own address).
	ask := func(domain string) int {
		res, _ := do(addr, AskPath+"?domain="+url.QueryEscape(domain), nil)
		return res.StatusCode
	}
	if code := ask(pub); code != 200 {
		t.Fatalf("ask running: %d", code)
	}
	for _, d := range []string{b + ".preview.example.test", "evil.preview.example.test", a + ".preview.localhost", a + ".other.test", "", "preview.example.test"} {
		if code := ask(d); code != 404 {
			t.Errorf("ask %q: %d, want 404", d, code)
		}
	}
	// A preview name never reaches the ask: the path goes to the (locked) preview.
	if res, _ := do(pub, AskPath+"?domain="+pub, nil); res.StatusCode != 403 {
		t.Fatalf("ask through a preview name: %d", res.StatusCode)
	}
	m.Stop(a)
	if code := ask(pub); code != 404 {
		t.Fatalf("ask after stop: %d", code)
	}
}

func TestPublicSuffixChecks(t *testing.T) {
	m := NewGateway(nil, 18121)
	for _, bad := range []string{"localhost", "preview.localhost", "example", "a..b", "-a.example", "a_b.example", "a.example:443", "*.example.com"} {
		if err := m.SetPublicSuffix(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if err := m.SetPublicSuffix("preview.app.buildy.tw"); err != nil || m.PublicSuffix() != "preview.app.buildy.tw" {
		t.Fatal(err, m.PublicSuffix())
	}
	if err := New(nil).SetPublicSuffix("preview.app.buildy.tw"); err == nil {
		t.Fatal("per-project proxies took a public suffix")
	}
	// Off: no public grants, no ask.
	off := NewGateway(nil, 18121)
	if _, _, on, _ := off.GrantPublic("aa"); on {
		t.Fatal("public grant without a suffix")
	}
	rec := &recorder{h: http.Header{}}
	req, _ := http.NewRequest("GET", "http://127.0.0.1:18121"+AskPath+"?domain=aa.preview.app.buildy.tw", nil)
	off.Gateway().ServeHTTP(rec, req)
	if rec.code != 404 {
		t.Fatalf("ask without a suffix: %d", rec.code)
	}
}

type recorder struct {
	h    http.Header
	code int
}

func (r *recorder) Header() http.Header         { return r.h }
func (r *recorder) Write(b []byte) (int, error) { return len(b), nil }
func (r *recorder) WriteHeader(c int)           { r.code = c }
