package live

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/buildytech/vibechat-desktop/server/internal/isolate"
)

// TestHelperSite is the fake production site (re-executed test binary): it serves on SERVER_PORT, answers only its
// APP_URL host like the Laravel starters in production, and reports what it saw.
func TestHelperSite(t *testing.T) {
	if os.Getenv("VIBECHAT_FAKE_SITE") == "" {
		t.Skip("helper")
	}
	if os.Getenv("VIBECHAT_FAKE_SITE") == "crash" {
		fmt.Println("boot failed: no database")
		os.Exit(3)
	}
	want := strings.TrimPrefix(os.Getenv("APP_URL"), "https://")
	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.Host != want {
			http.Error(w, "wrong host", http.StatusNotFound)
			return
		}
		fmt.Fprintf(w, "site %s env=%s proto=%s fwdhost=%s", r.URL.Path, os.Getenv("APP_ENV"), r.Header.Get("X-Forwarded-Proto"), r.Header.Get("X-Forwarded-Host"))
	})
	_ = http.ListenAndServe(os.Getenv("SERVER_HOST")+":"+os.Getenv("SERVER_PORT"), nil)
}

func spec(t *testing.T, mode string) Spec {
	return Spec{
		ID: "p1", Dir: t.TempDir(), Host: "blog.example.org", Wait: 20 * time.Second,
		Argv: []string{os.Args[0], "-test.run=^TestHelperSite$"},
		Iso:  isolate.Spec{Env: []string{"VIBECHAT_FAKE_SITE=" + mode, "APP_ENV=production", "APP_URL=https://blog.example.org"}},
	}
}

func get(t *testing.T, h http.Handler, host, path string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "http://"+host+path, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	b, _ := io.ReadAll(rec.Body)
	return rec.Code, string(b)
}

func TestStartServesTheDomainAndStops(t *testing.T) {
	m := New(func(s string) { t.Log(s) })
	t.Cleanup(m.StopAll)
	if err := m.Start(context.Background(), spec(t, "1")); err != nil {
		t.Fatal(err)
	}
	h := m.Handler("p1")
	if h == nil || !m.Running("p1") {
		t.Fatal("not running")
	}
	code, body := get(t, h, "blog.example.org", "/about")
	if code != 200 || !strings.Contains(body, "site /about env=production proto=https fwdhost=blog.example.org") {
		t.Fatalf("%d %q", code, body)
	}
	m.Stop("p1")
	if m.Running("p1") || m.Handler("p1") != nil {
		t.Fatal("still running after Stop")
	}
	if code, body = get(t, h, "blog.example.org", "/"); code != http.StatusServiceUnavailable || !strings.Contains(body, "starting") {
		t.Fatalf("stopped proxy: %d %q", code, body)
	}
}

func TestFailedStartKeepsTheRunningSite(t *testing.T) {
	m := New(func(s string) { t.Log(s) })
	t.Cleanup(m.StopAll)
	if err := m.Start(context.Background(), spec(t, "1")); err != nil {
		t.Fatal(err)
	}
	err := m.Start(context.Background(), spec(t, "crash"))
	if err == nil || !strings.Contains(err.Error(), "boot failed: no database") {
		t.Fatalf("want the crash output, got %v", err)
	}
	if code, _ := get(t, m.Handler("p1"), "blog.example.org", "/"); code != 200 {
		t.Fatalf("the old site should still serve, got %d", code)
	}
}
