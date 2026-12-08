package host

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/buildytech/vibechat-desktop/server/internal/live"
	"github.com/buildytech/vibechat-desktop/server/internal/store"
)

// fakeDNS answers TXT and A/AAAA from maps (a name missing is "no such host").
type fakeDNS struct {
	txt map[string][]string
	a   map[string][]string
	aaa map[string][]string
}

func (f *fakeDNS) LookupTXT(_ context.Context, name string) ([]string, error) {
	if v, ok := f.txt[name]; ok {
		return v, nil
	}
	return nil, errors.New("no such host")
}

func (f *fakeDNS) LookupIP(_ context.Context, network, host string) ([]net.IP, error) {
	m := f.a
	if network == "ip6" {
		m = f.aaa
	}
	var out []net.IP
	for _, s := range m[host] {
		out = append(out, net.ParseIP(s))
	}
	if len(out) == 0 {
		return nil, errors.New("no such host")
	}
	return out, nil
}

func sitesHost(t *testing.T) (*Host, *fakeDNS) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "data"))
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"p1", "p2"} {
		if err := st.PutProject(store.Project{ID: id, Name: id, Path: filepath.Join(dir, id), CreatedAt: store.Now(), UpdatedAt: store.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	dns := &fakeDNS{txt: map[string][]string{}, a: map[string][]string{"sites.example.net": {"192.0.2.10"}}, aaa: map[string][]string{}}
	h := New(Options{Seam: pinnedSeam(t), Version: "test", Store: st, Sites: &SitesOptions{
		Target: "sites.example.net", StudioHosts: []string{"app.example.net"}, PreviewSuffix: "preview.example.org",
		Tier: "regular", Live: live.New(nil), Resolver: dns,
	}})
	return h, dns
}

func dcall(t *testing.T, h *Host, method, path, body string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, "/runtime/v1"+path, strings.NewReader(body))
	req.Header.Set("content-type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func TestNormalizeDomain(t *testing.T) {
	h, _ := sitesHost(t)
	good := map[string]string{
		" HTTPS://Blog.Example.COM/path ":                   "blog.example.com",
		"example.com.":                                      "example.com",
		"\u043f\u0440\u0438\u043c\u0435\u0440.\u0440\u0444": "xn--e1afmkfd.xn--p1ai",
		"www.example.co.uk":                                 "www.example.co.uk",
		"cname-test.example.net":                            "cname-test.example.net", // a sibling of the Studio: allowed (same-site note)
	}
	for in, want := range good {
		got, err := h.normalizeDomain(in)
		if err != nil || got != want {
			t.Errorf("%q: got %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "localhost", "a.localhost", "192.0.2.1", "co.uk", "com", "bad_name.example.com",
		"-x.example.com", "app.example.net", "x.app.example.net", "sites.example.net", "abc.preview.example.org"} {
		if got, err := h.normalizeDomain(bad); err == nil {
			t.Errorf("%q: accepted as %q", bad, got)
		}
	}
	if !h.sameSiteWithStudio("cname-test.example.net") || h.sameSiteWithStudio("blog.example.org") {
		t.Error("same-site note")
	}
}

func TestDomainFlow(t *testing.T) {
	h, dns := sitesHost(t)
	code, out := dcall(t, h, "GET", "/projects/p1/domains", "")
	if code != 200 || out["available"] != true || out["target"] != "sites.example.net" || out["domain"] != nil || out["canPublish"] != false {
		t.Fatalf("%d %v", code, out)
	}
	if code, _ = dcall(t, h, "POST", "/projects/p1/domains", `{"host":"localhost"}`); code != 400 {
		t.Fatalf("bad host: %d", code)
	}
	code, out = dcall(t, h, "POST", "/projects/p1/domains", `{"host":"Blog.Example.org"}`)
	dom := out["domain"].(map[string]any)
	if code != 200 || dom["host"] != "blog.example.org" || dom["status"] != "pending" || dom["apex"] != false {
		t.Fatalf("%d %v", code, out)
	}
	recs := dom["records"].([]any)
	cname, txt := recs[0].(map[string]any), recs[1].(map[string]any)
	if cname["type"] != "CNAME" || cname["value"] != "sites.example.net" || txt["name"] != "_buildy-verify.blog.example.org" ||
		!strings.HasPrefix(txt["value"].(string), "buildy-verify=") {
		t.Fatalf("records %v", recs)
	}
	// Nothing in DNS yet: still pending, with the reasons.
	_, out = dcall(t, h, "POST", "/projects/p1/domains/verify", "{}")
	dom = out["domain"].(map[string]any)
	if dom["status"] != "pending" || !strings.Contains(dom["error"].(string), "TXT record") || !strings.Contains(dom["error"].(string), "no CNAME or A record") {
		t.Fatalf("%v", dom)
	}
	// Routed elsewhere, then an AAAA: refused with the reason.
	dns.txt["_buildy-verify.blog.example.org"] = []string{txt["value"].(string)}
	dns.a["blog.example.org"] = []string{"198.51.100.7"}
	_, out = dcall(t, h, "POST", "/projects/p1/domains/verify", "{}")
	if e := out["domain"].(map[string]any)["error"].(string); !strings.Contains(e, "points at 198.51.100.7") {
		t.Fatal(e)
	}
	dns.a["blog.example.org"] = []string{"192.0.2.10"}
	dns.aaa["blog.example.org"] = []string{"2001:db8::1"}
	_, out = dcall(t, h, "POST", "/projects/p1/domains/verify", "{}")
	if e := out["domain"].(map[string]any)["error"].(string); !strings.Contains(e, "AAAA") {
		t.Fatal(e)
	}
	delete(dns.aaa, "blog.example.org")
	_, out = dcall(t, h, "POST", "/projects/p1/domains/verify", "{}")
	if out["domain"].(map[string]any)["status"] != "verified" {
		t.Fatalf("%v", out)
	}
	// Verified but the project is not managed: Publish is refused, and the domain serves nothing (no certificate).
	if out["canPublish"] != false || !strings.Contains(out["publishBlocked"].(string), "managed") {
		t.Fatalf("%v", out)
	}
	if code, _ = dcall(t, h, "POST", "/projects/p1/publish", "{}"); code != http.StatusConflict {
		t.Fatalf("publish: %d", code)
	}
	if h.AllowCert("blog.example.org") {
		t.Fatal("certificate for a domain that is not published")
	}
	// A published record (as after Publish) gets a certificate; the site does not run here, so the gateway answers
	// 503 and never the preview.
	if err := h.opts.Store.PutSite("p1", store.Site{Published: true, Host: "blog.example.org"}); err != nil {
		t.Fatal(err)
	}
	if !h.AllowCert("blog.example.org") || h.AllowCert("other.example.org") || h.AllowCert("www.blog.example.org") {
		t.Fatal("AllowCert")
	}
	if c := serve(t, h, "blog.example.org", "/"); c != http.StatusServiceUnavailable {
		t.Fatalf("not running: %d", c)
	}
	if c := serve(t, h, "other.example.org", "/"); c != 0 {
		t.Fatalf("a foreign name was answered: %d", c)
	}
	// Another project verifies the same domain: it moves (last write wins), the first project loses it.
	if code, _ = dcall(t, h, "POST", "/projects/p2/domains", `{"host":"blog.example.org"}`); code != 200 {
		t.Fatal(code)
	}
	doms, _ := h.opts.Store.Domains()
	dns.txt["_buildy-verify.blog.example.org"] = []string{"buildy-verify=" + doms["p2"].Token}
	_, out = dcall(t, h, "POST", "/projects/p2/domains/verify", "{}")
	if out["domain"].(map[string]any)["status"] != "verified" {
		t.Fatalf("%v", out)
	}
	if _, out = dcall(t, h, "GET", "/projects/p1/domains", ""); out["domain"] != nil {
		t.Fatalf("p1 kept the domain: %v", out)
	}
	// Unpublish and remove.
	if code, out = dcall(t, h, "POST", "/projects/p2/unpublish", "{}"); code != 200 || out["site"].(map[string]any)["state"] != "off" {
		t.Fatalf("%d %v", code, out)
	}
	if code, out = dcall(t, h, "POST", "/projects/p2/domains/remove", "{}"); code != 200 || out["domain"] != nil {
		t.Fatalf("%d %v", code, out)
	}
}

func TestApexAndWWW(t *testing.T) {
	h, dns := sitesHost(t)
	_, out := dcall(t, h, "POST", "/projects/p1/domains", `{"host":"example.org"}`)
	dom := out["domain"].(map[string]any)
	if dom["apex"] != true || dom["www"] != "www.example.org" {
		t.Fatalf("%v", dom)
	}
	recs := dom["records"].([]any)
	if a := recs[0].(map[string]any); a["type"] != "A" || a["value"] != "192.0.2.10" {
		t.Fatalf("%v", recs)
	}
	if w := recs[len(recs)-1].(map[string]any); w["purpose"] != "www" || w["name"] != "www.example.org" {
		t.Fatalf("%v", recs)
	}
	doms, _ := h.opts.Store.Domains()
	dns.txt["_buildy-verify.example.org"] = []string{"buildy-verify=" + doms["p1"].Token}
	dns.a["example.org"] = []string{"192.0.2.10"}
	if _, out = dcall(t, h, "POST", "/projects/p1/domains/verify", "{}"); out["domain"].(map[string]any)["status"] != "verified" {
		t.Fatalf("%v", out)
	}
	_ = h.opts.Store.PutSite("p1", store.Site{Published: true, Host: "example.org"})
	if h.AllowCert("www.example.org") {
		t.Fatal("www certificate without a www record")
	}
	dns.a["www.example.org"] = []string{"192.0.2.10"}
	// A refusal is remembered for a minute (no DNS lookup per handshake), then the new record counts.
	if h.AllowCert("www.example.org") {
		t.Fatal("the refusal was not remembered")
	}
	h.sites.wwwMu.Lock()
	h.sites.wwwNo["www.example.org"] = time.Now().Add(-2 * time.Minute)
	h.sites.wwwMu.Unlock()
	if !h.AllowCert("www.example.org") {
		t.Fatal("www certificate refused")
	}
	req := httptest.NewRequest(http.MethodGet, "http://www.example.org/blog?x=1", nil)
	rec := httptest.NewRecorder()
	if !h.ServeSite(rec, req) || rec.Code != http.StatusPermanentRedirect || rec.Header().Get("Location") != "https://example.org/blog?x=1" {
		t.Fatalf("%d %s", rec.Code, rec.Header().Get("Location"))
	}
}

func TestDomainsOffWithoutSites(t *testing.T) {
	h := testHost(t, pinnedSeam(t))
	req := httptest.NewRequest(http.MethodGet, "http://blog.example.org/", nil)
	if h.ServeSite(httptest.NewRecorder(), req) || h.AllowCert("blog.example.org") {
		t.Fatal("a host without sites answered a custom domain")
	}
}

func serve(t *testing.T, h *Host, host, path string) int {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "http://"+host+path, nil)
	rec := httptest.NewRecorder()
	if !h.ServeSite(rec, req) {
		return 0
	}
	return rec.Code
}
