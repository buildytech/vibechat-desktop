package preview

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestGatewayRoutesByHost: one listener, previews by <projectId>.preview.localhost:<port>; grants and cookies stay per
// project; unknown, malformed or foreign Hosts never reach a dev server.
func TestGatewayRoutesByHost(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	addr := ln.Addr().String()
	dir := t.TempDir()
	m := NewGateway(func(s string) { t.Log(s) }, port)
	srv := &http.Server{Handler: m.Gateway()}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	t.Cleanup(m.StopAll)

	const a, b = "aa11aa11aa11aa11aa11aa11aa11aa11", "bb22bb22bb22bb22bb22bb22bb22bb22"
	for _, id := range []string{a, b} {
		if _, err := m.Ensure(id, dir, fakeProfile()); err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.Now().Add(20 * time.Second)
	for !m.Status(a).Ready || !m.Status(b).Ready {
		if time.Now().After(deadline) {
			t.Fatalf("never ready: %+v %+v", m.Status(a), m.Status(b))
		}
		time.Sleep(100 * time.Millisecond)
	}
	ps := strconv.Itoa(port)
	originA := "http://" + a + ".preview.localhost:" + ps
	if got := m.Status(a).URL; got != originA+"/" {
		t.Fatalf("url %s", got)
	}
	// Every name dials the gateway, as *.localhost does in a browser.
	tr := &http.Transport{DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}}
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Transport: tr, Jar: jar}
	bare := &http.Client{Transport: tr}

	if code, _ := get(t, bare, originA+"/", nil); code != 403 {
		t.Fatalf("no grant: %d", code)
	}
	grant, _, err := m.Grant(a)
	if err != nil || !strings.HasPrefix(grant, originA+"/?"+GrantParam+"=") {
		t.Fatalf("grant %q %v", grant, err)
	}
	code, body := get(t, c, grant, nil)
	if code != 200 || !strings.Contains(body, "hmr="+ps) || !strings.Contains(body, "host=127.0.0.1:") || strings.Contains(body, GrantParam) {
		t.Fatalf("granted: %d %s", code, body)
	}
	if code, _ := get(t, c, originA+"/src/main.ts", nil); code != 200 {
		t.Fatal("cookie refused")
	}
	originB := "http://" + b + ".preview.localhost:" + ps
	if code, _ := get(t, c, originB+"/", nil); code != 403 {
		t.Fatal("project a's session opened project b")
	}
	if code, _ := get(t, bare, originB+"/", map[string]string{"Referer": originA + "/"}); code != 403 {
		t.Fatal("a page of project a counted as same-origin for b")
	}
	if code, _ := get(t, bare, originB+"/", map[string]string{"Sec-Fetch-Site": "same-origin"}); code != 200 {
		t.Fatal("same-origin denied")
	}
	for _, h := range []string{
		"http://cc33cc33.preview.localhost:" + ps, // not running
		"http://evil.preview.localhost:" + ps,     // not a project id
		"http://" + a + ".preview.localhost.evil.example:" + ps,
		"http://127.0.0.1:" + ps,
		"http://" + a + ".preview.localhost:1", // another port
	} {
		if code, _ := get(t, bare, h+"/", map[string]string{"Sec-Fetch-Site": "same-origin"}); code != 404 {
			t.Errorf("%s: %d, want 404", h, code)
		}
	}
	// An MCP client on this machine (Cursor) posts to the site's API on the local name with its bearer token and
	// no grant, cookie or Origin: it reaches the site, which checks the token. A preview cookie is never passed on.
	for _, pth := range []string{"/mcp", "/api/v1/entries"} {
		req, _ := http.NewRequest("POST", originA+pth, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`))
		req.Header.Set("Authorization", "Bearer bty_test")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Cookie", cookieName+"=x; "+cookieName+"_lax=y; site_session=s")
		res, err := bare.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(res.Body)
		res.Body.Close()
		body := string(raw)
		if res.StatusCode != 200 || !strings.Contains(body, "page "+pth) || strings.Contains(body, cookieName) || !strings.Contains(body, "site_session=s") {
			t.Fatalf("local site API %s: %d %s", pth, res.StatusCode, body)
		}
	}
	for _, pth := range []string{"/", "/admin", "/mcp/../admin", "/api/v2"} {
		req, _ := http.NewRequest("POST", originA+pth, nil)
		res, err := bare.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != 403 {
			t.Fatalf("local %s without grant or cookie: %d, want 403", pth, res.StatusCode)
		}
	}
	m.Stop(a)
	if code, _ := get(t, c, originA+"/", nil); code != 404 {
		t.Fatalf("stopped preview: %d", code)
	}
	if code, _ := get(t, bare, originB+"/", map[string]string{"Sec-Fetch-Site": "same-origin"}); code != 200 {
		t.Fatal("stopping a stopped b")
	}
}

// A request for a project that does not run asks the revive hook (a managed site the owner wants up): the hook starts
// it and the request is served by it. A hook that says no leaves the 404.
func TestGatewayRevivesWantedProjects(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	addr := ln.Addr().String()
	dir := t.TempDir()
	m := NewGateway(func(s string) { t.Log(s) }, port)
	srv := &http.Server{Handler: m.Gateway()}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	t.Cleanup(m.StopAll)

	const wanted, other = "dd44dd44dd44dd44dd44dd44dd44dd44", "ee55ee55ee55ee55ee55ee55ee55ee55"
	var calls []string
	m.SetRevive(func(id string) bool {
		calls = append(calls, id)
		if id != wanted {
			return false
		}
		if _, err := m.Ensure(id, dir, fakeProfile()); err != nil {
			return false
		}
		deadline := time.Now().Add(20 * time.Second)
		for !m.Status(id).Ready {
			if time.Now().After(deadline) {
				return false
			}
			time.Sleep(50 * time.Millisecond)
		}
		return true
	})
	tr := &http.Transport{DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}}
	c := &http.Client{Transport: tr}
	ps := strconv.Itoa(port)
	same := map[string]string{"Sec-Fetch-Site": "same-origin"}
	if code, _ := get(t, c, "http://"+wanted+".preview.localhost:"+ps+"/", same); code != 200 {
		t.Fatalf("revived project: %d", code)
	}
	if code, _ := get(t, c, "http://"+other+".preview.localhost:"+ps+"/", same); code != 404 {
		t.Fatalf("project the hook refuses: %d", code)
	}
	// Running: no second revive.
	if code, _ := get(t, c, "http://"+wanted+".preview.localhost:"+ps+"/", same); code != 200 {
		t.Fatal("second request")
	}
	if len(calls) != 2 || calls[0] != wanted || calls[1] != other {
		t.Fatalf("revive calls: %v", calls)
	}
}

// A stopped project (revive says no) starts when a request to the site's own API carries a bearer token the wake
// hook accepts; without a token, with a refused one, or on another path it stays "not running".
func TestGatewayWakesOnTokenRequest(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	addr := ln.Addr().String()
	dir := t.TempDir()
	m := NewGateway(func(s string) { t.Log(s) }, port)
	srv := &http.Server{Handler: m.Gateway()}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	t.Cleanup(m.StopAll)

	const id = "ab12ab12ab12ab12ab12ab12ab12ab12"
	m.SetRevive(func(string) bool { return false })
	var woken []string
	m.SetWake(func(pid, bearer string) bool {
		woken = append(woken, bearer)
		if bearer != "good" {
			return false
		}
		if _, err := m.Ensure(pid, dir, fakeProfile()); err != nil {
			return false
		}
		deadline := time.Now().Add(20 * time.Second)
		for !m.Status(pid).Ready {
			if time.Now().After(deadline) {
				return false
			}
			time.Sleep(50 * time.Millisecond)
		}
		return true
	})
	tr := &http.Transport{DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}}
	c := &http.Client{Transport: tr}
	base := "http://" + id + ".preview.localhost:" + strconv.Itoa(port)
	if code, _ := get(t, c, base+"/mcp", nil); code != 404 {
		t.Fatalf("no token: %d", code)
	}
	if code, _ := get(t, c, base+"/mcp", map[string]string{"Authorization": "Bearer bad"}); code != 404 {
		t.Fatalf("refused token: %d", code)
	}
	if code, _ := get(t, c, base+"/admin", map[string]string{"Authorization": "Bearer good"}); code != 404 {
		t.Fatalf("not an API path: %d", code)
	}
	if code, _ := get(t, c, base+"/api/v1/../admin", map[string]string{"Authorization": "Bearer good"}); code == 200 {
		t.Fatalf("unclean API path woke the site")
	}
	if code, _ := get(t, c, base+"/mcp", map[string]string{"Authorization": "Bearer good"}); code != 200 {
		t.Fatalf("woken: %d", code)
	}
	if len(woken) != 2 || woken[0] != "bad" || woken[1] != "good" {
		t.Fatalf("wake calls: %v", woken)
	}
}

// http://127.0.0.1:<port>/p/<id>/mcp reaches the site's API without a *.localhost name (Windows MCP clients); other
// paths, unclean ones and proxied requests do not.
func TestGatewayLoopbackPathReachesTheSiteAPIOnly(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	dir := t.TempDir()
	m := NewGateway(func(s string) { t.Log(s) }, port)
	srv := &http.Server{Handler: m.Gateway()}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	t.Cleanup(m.StopAll)
	const id = "cd34cd34cd34cd34cd34cd34cd34cd34"
	if _, err := m.Ensure(id, dir, fakeProfile()); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for !m.Status(id).Ready {
		if time.Now().After(deadline) {
			t.Fatal("not ready")
		}
		time.Sleep(50 * time.Millisecond)
	}
	base := "http://127.0.0.1:" + strconv.Itoa(port)
	if got := m.LoopbackOrigin(id); got != base+"/p/"+id {
		t.Fatalf("origin %q", got)
	}
	c := &http.Client{}
	if code, _ := get(t, c, base+"/p/"+id+"/mcp", nil); code != 200 {
		t.Fatalf("/p/<id>/mcp: %d", code)
	}
	if code, _ := get(t, c, base+"/p/"+id+"/api/v1/entries", nil); code != 200 {
		t.Fatalf("/p/<id>/api/v1: %d", code)
	}
	for _, p := range []string{"/p/" + id + "/", "/p/" + id + "/admin", "/p/" + id + "/api/v1/../admin", "/p/" + id + "/mcpx", "/p/nothex/mcp"} {
		if code, _ := get(t, c, base+p, nil); code == 200 {
			t.Fatalf("%s reached the site", p)
		}
	}
	if code, _ := get(t, c, base+"/p/"+id+"/mcp", map[string]string{"X-Forwarded-For": "203.0.113.9"}); code == 200 {
		t.Fatal("a proxied request used the loopback path")
	}
}
