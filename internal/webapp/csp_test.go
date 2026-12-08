package webapp

import (
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestCSPHashesTheInlineScriptOnly(t *testing.T) {
	body := "(function(){var a=1})()"
	site := fstest.MapFS{"index.html": {Data: []byte(`<html><head><script>` + body + `</script><script type="module" src="/assets/x.js"></script></head></html>`)}}
	sum := sha256.Sum256([]byte(body))
	want := "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
	csp := CSP(site, []string{"https://*.preview.example.org"})
	if !strings.Contains(csp, "script-src 'self' "+want+";") {
		t.Fatalf("csp: %s", csp)
	}
	for _, d := range []string{"frame-src 'self' https://*.preview.example.org", "object-src 'none'", "connect-src 'self'", "frame-ancestors 'self'"} {
		if !strings.Contains(csp, d) {
			t.Fatalf("missing %q in %s", d, csp)
		}
	}
	rec := httptest.NewRecorder()
	WithCSP(Handler(site), csp).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/p/abc", nil))
	if rec.Header().Get("content-security-policy") != csp || rec.Header().Get("x-content-type-options") != "nosniff" {
		t.Fatalf("headers: %v", rec.Header())
	}
}
