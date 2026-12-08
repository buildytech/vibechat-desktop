package preview

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type fakeSites struct{ seen []string }

func (f *fakeSites) ServeSite(w http.ResponseWriter, r *http.Request) bool {
	f.seen = append(f.seen, r.Host)
	if r.Host != "blog.example.org" {
		return false
	}
	_, _ = w.Write([]byte("production"))
	return true
}

func (f *fakeSites) AllowCert(domain string) bool { return domain == "blog.example.org" }

// TestGatewaySites (ADR 0020): a custom domain goes to the published site, never to a preview; preview names never
// reach the site router; the TLS ask approves a verified published domain and nothing else.
func TestGatewaySites(t *testing.T) {
	m := NewGateway(func(s string) { t.Log(s) }, 18121)
	if err := m.SetPublicSuffix("preview.example.test"); err != nil {
		t.Fatal(err)
	}
	f := &fakeSites{}
	m.SetSites(f)
	gw := m.Gateway()
	do := func(host, path string) (int, string) {
		req := httptest.NewRequest(http.MethodGet, "http://x"+path, nil)
		req.Host = host
		rec := httptest.NewRecorder()
		gw.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	if code, body := do("blog.example.org", "/"); code != 200 || body != "production" {
		t.Fatalf("custom domain: %d %q", code, body)
	}
	const id = "aa11aa11aa11aa11aa11aa11aa11aa11"
	if code, body := do(id+".preview.example.test", "/"); code != http.StatusNotFound || !strings.Contains(body, "not running") {
		t.Fatalf("preview name: %d %q", code, body)
	}
	for _, h := range f.seen {
		if strings.Contains(h, "preview") {
			t.Fatalf("a preview name reached the site router: %v", f.seen)
		}
	}
	ask := func(domain string) int {
		code, _ := do("10.0.0.1:18121", AskPath+"?domain="+domain)
		return code
	}
	if ask("blog.example.org") != 200 {
		t.Fatal("ask refused a published domain")
	}
	if ask("other.example.org") != http.StatusNotFound || ask(id+".preview.example.test") != http.StatusNotFound {
		t.Fatal("ask approved a name it must not")
	}
	// The ask path on a custom domain is the site's business (served by the router), never the gateway's answer.
	if code, body := do("blog.example.org", AskPath+"?domain=evil.example"); code != 200 || body != "production" {
		t.Fatalf("ask on the custom domain: %d %q", code, body)
	}
}
