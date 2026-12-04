package preview

import (
	"net"
	"net/http"
	"strings"
	"testing"

	"github.com/buildytech/vibechat-desktop/server/internal/cargodev"
)

// devPortServing starts a fake dev port: the cargo-dev status JSON (while building or failed), or the site itself.
func devPortServing(t *testing.T, h http.HandlerFunc) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return ln.Addr().(*net.TCPAddr).Port
}

func pubServer(port int) *server {
	return &server{devPort: port, publicOrigin: true, status: "running", ready: true, out: &tailBuffer{max: 16 << 10}, origin: "http://x.preview.localhost:1"}
}

// A Cargo preview answers HTTP from its first second (the build status page holds the port): the status must come from
// the cargo-dev status, not from "something answered".
func TestPublicOriginStatusFollowsTheBuild(t *testing.T) {
	state := `{"building":true,"failed":false,"step":"Compiling serde v1.0.2","compiled":41}`
	port := devPortServing(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == cargodev.StatusPath && state != "" {
			w.Header().Set("content-type", "application/json")
			_, _ = w.Write([]byte(state))
			return
		}
		w.WriteHeader(http.StatusNotFound) // the running site
	})
	s := pubServer(port)
	_, _ = s.out.Write([]byte("$ cargo build\n   Compiling serde v1.0.2\n"))

	st := s.snapshot()
	if st.Status != "starting" || st.Ready || st.Build == nil || st.Build.State != "building" || st.Build.Compiled != 41 || !strings.Contains(st.Log, "Compiling serde") {
		t.Fatalf("building: %+v %+v", st, st.Build)
	}
	state = `{"building":false,"failed":true,"step":"cargo build","compiled":3,"log":"error[E0425]: cannot find value"}`
	if st = s.snapshot(); st.Status != "running" || st.Ready || st.Build.State != "failed" || !strings.Contains(st.Build.Log, "E0425") {
		t.Fatalf("failed: %+v %+v", st, st.Build)
	}
	state = "" // the site answers every path, the status page is gone
	if st = s.snapshot(); st.Status != "running" || !st.Ready || st.Build.State != "ready" {
		t.Fatalf("ready: %+v %+v", st, st.Build)
	}
}

func TestPublicOriginSiteNotListeningYetIsBuilding(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	if st := pubServer(port).snapshot(); st.Build == nil || st.Build.State != "building" || st.Ready || !strings.Contains(st.Build.Step, "Starting") {
		t.Fatalf("%+v %+v", st, st.Build)
	}
	s := pubServer(port)
	s.status, s.err = "exited", "dev server exited (exit status 1)"
	if st := s.snapshot(); st.Build == nil || st.Build.State != "failed" || st.URL != "" {
		t.Fatalf("exited: %+v", st)
	}
}

// Vite and Go previews have no build state: nothing is probed (the port may answer anything).
func TestOtherRunnersHaveNoBuildState(t *testing.T) {
	s := pubServer(1)
	s.publicOrigin = false
	if st := s.snapshot(); st.Build != nil || st.Log != "" || st.Status != "running" || !st.Ready {
		t.Fatalf("%+v", st)
	}
}
