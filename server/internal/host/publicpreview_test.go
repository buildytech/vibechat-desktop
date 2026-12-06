package host

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// publicFake is a preview with a public gateway (ADR 0018).
type publicFake struct {
	fakePreview
	on bool
}

func (f *publicFake) Grant(string) (string, time.Time, error) {
	return "http://p.preview.localhost:18121/?__buildy_grant=t", time.Now().Add(time.Minute), nil
}

func (f *publicFake) GrantPublic(string) (string, time.Time, bool, error) {
	if !f.on {
		return "", time.Time{}, false, nil
	}
	return "https://p.preview.example.test/?__buildy_grant=t", time.Now().Add(time.Minute), true, nil
}

// TestPreviewGrantPublicByHost: a Studio reached through the owner's domain gets the public preview name; the tunnel
// (a loopback Host) keeps *.preview.localhost; no public suffix keeps it everywhere.
func TestPreviewGrantPublicByHost(t *testing.T) {
	fp := &publicFake{fakePreview: fakePreview{st: PreviewStatus{Status: "running"}}, on: true}
	e := newEnv(t, pinnedSeam(t), true)
	e.host.opts.Preview = fp
	id := mustProject(t, e, "site")["id"].(string)
	grant := func(host string) string {
		req := httptest.NewRequest("POST", "/runtime/v1/projects/"+id+"/preview/grant", strings.NewReader(""))
		req.Host = host
		rec := httptest.NewRecorder()
		e.host.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("%s: %d %s", host, rec.Code, rec.Body)
		}
		return rec.Body.String()
	}
	if b := grant("app.example.test"); !strings.Contains(b, "https://p.preview.example.test/") {
		t.Fatalf("domain: %s", b)
	}
	for _, h := range []string{"127.0.0.1:18120", "localhost:4000", "[::1]:18120"} {
		if b := grant(h); !strings.Contains(b, "p.preview.localhost:18121") {
			t.Fatalf("%s: %s", h, b)
		}
	}
	fp.on = false
	if b := grant("app.example.test"); !strings.Contains(b, "p.preview.localhost:18121") {
		t.Fatalf("no suffix: %s", b)
	}
}
