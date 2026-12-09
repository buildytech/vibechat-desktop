package remote

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDomainSetupAddsTheServerAddress(t *testing.T) {
	d, err := domainSetup(DomainInput{PreviewSuffix: "Preview.Example.net", SitesTarget: "sites.example.net"}, "203.0.113.5:2222")
	if err != nil {
		t.Fatal(err)
	}
	if d.PreviewSuffix != "preview.example.net" || len(d.Addresses) != 1 || d.Addresses[0] != "203.0.113.5" {
		t.Errorf("%+v", d)
	}
	if _, err := domainSetup(DomainInput{PreviewSuffix: "preview.example.net"}, "203.0.113.5"); err == nil {
		t.Error("no sites name accepted")
	}
}

func TestDomainRoute(t *testing.T) {
	m, _, _ := provisionManager(t)
	if d := m.Domain(); d.State != "idle" || len(d.Steps) != 3 || d.Steps[1].ID != "domain" || len(d.Steps[1].Subs) != 4 {
		t.Fatalf("%+v", d)
	}
	h := m.Middleware(http.NotFoundHandler())
	for body, want := range map[string]int{
		`{"previewSuffix":"preview.example.net"}`:                                   400, // no sites name
		`{"previewSuffix":"preview.example.net","sitesTarget":"sites.example.net"}`: 400, // no server connected
		`{`: 400,
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("POST", "/runtime/v1/desktop/domain", strings.NewReader(body)))
		if rec.Code != want {
			t.Errorf("%s: %d %s", body, rec.Code, rec.Body)
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/runtime/v1/desktop/domain", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"state":"idle"`) {
		t.Errorf("GET: %d %s", rec.Code, rec.Body)
	}
}
