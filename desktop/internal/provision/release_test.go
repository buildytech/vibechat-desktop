package provision

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestReleaseTagOf(t *testing.T) {
	_, sums := ReleaseURLs("0.2.44")
	repo, tag, ok := releaseTagOf(sums)
	if !ok || repo != "buildytech/vibechat-desktop" || tag != "v0.2.44" {
		t.Fatalf("%s: %q %q %v", sums, repo, tag, ok)
	}
	for _, u := range []string{"http://10.0.0.1:8099/SHA256SUMS", "https://github.com/buildytech/vibechat-desktop/releases/latest/download/SHA256SUMS"} {
		if _, _, ok := releaseTagOf(u); ok {
			t.Errorf("%s: treated as a release URL", u)
		}
	}
}

func TestCheckReleasePublished(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/o/r/releases/tags/v1.0.0":
			_, _ = w.Write([]byte(`{"draft":false,"assets":[{"name":"vibechat-server-linux-amd64.deb"},{"name":"SHA256SUMS"}]}`))
		case "/repos/o/r/releases/tags/v1.0.1": // published, but the .deb is not attached
			_, _ = w.Write([]byte(`{"draft":false,"assets":[{"name":"SHA256SUMS"}]}`))
		case "/repos/o/r/releases/tags/v1.0.2":
			_, _ = w.Write([]byte(`{"draft":true,"assets":[{"name":"vibechat-server-linux-amd64.deb"},{"name":"SHA256SUMS"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	want := []string{"vibechat-server-linux-amd64.deb", "SHA256SUMS"}
	for tag, exp := range map[string]releaseState{"v1.0.0": releasePublished, "v1.0.1": releaseMissing, "v1.0.2": releaseMissing, "v9.9.9": releaseMissing} {
		if got := checkReleasePublished(context.Background(), srv.URL, "o/r", tag, want...); got != exp {
			t.Errorf("%s: got %d want %d", tag, got, exp)
		}
	}
}

// The host's download of SHA256SUMS / the .deb: a 404 on a GitHub release URL names the unpublished release.
func TestFetchReleaseFile404Message(t *testing.T) {
	dir := t.TempDir()
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) }))
	defer gh.Close()
	run := func(url string) (int, string) {
		cmd := exec.Command("bash", "-c", "set -euo pipefail\n"+fetchReleaseFile+"\nfetch_release_file \"$1\" \"$2\"\n", "_", url, filepath.Join(dir, "out"))
		out, err := cmd.CombinedOutput()
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		}
		return code, string(out)
	}
	// The helper only words a 404 for https://github.com/…/releases/download/…; a local test server gets the plain failure.
	if code, out := run(gh.URL + "/SHA256SUMS"); code == 0 || strings.Contains(out, "not published yet") {
		t.Errorf("local 404: exit %d: %s", code, out)
	}
	if os.Getenv("VIBECHAT_TEST_NETWORK") != "" {
		code, out := run("https://github.com/buildytech/vibechat-desktop/releases/download/v0.0.0-none/SHA256SUMS")
		if code == 0 || !strings.Contains(out, "release v0.0.0-none is not published yet") {
			t.Errorf("github 404: exit %d: %s", code, out)
		}
	}
}

func TestReleaseGateStopsBeforeTheHostDownloads(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/v0.2.43") {
			_, _ = w.Write([]byte(`{"draft":false,"assets":[{"name":"vibechat-server-linux-amd64.deb"},{"name":"SHA256SUMS"}]}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer api.Close()
	next := func(context.Context) (bool, error) { return false, nil }
	for version, wantErr := range map[string]bool{"0.2.44": true, "0.2.43": false} {
		c := cfg()
		c.DebURL, c.SumsURL = ReleaseURLs(version)
		w := &wizard{cfg: c, releaseAPI: api.URL}
		_, err := w.releaseGate(next)(context.Background())
		if wantErr && (err == nil || !strings.Contains(err.Error(), "release v"+version+" is not published yet")) {
			t.Errorf("%s: err %v", version, err)
		}
		if !wantErr && err != nil {
			t.Errorf("%s: unexpected %v", version, err)
		}
	}
}
