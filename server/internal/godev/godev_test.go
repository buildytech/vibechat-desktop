package godev

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/buildytech/vibechat-desktop/server/internal/buildstate"
)

// phaseIs waits for the state file of dir to say phase and answers it.
func phaseIs(t *testing.T, dir string, phase buildstate.Phase) buildstate.State {
	t.Helper()
	var st buildstate.State
	for end := time.Now().Add(60 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		if got, err := buildstate.Read(dir); err == nil && got.Phase == phase {
			return got
		}
	}
	st, _ = buildstate.Read(dir)
	t.Fatalf("want phase %s, state %+v", phase, st)
	return st
}

const siteMain = `package main

import (
	"flag"
	"net/http"
	"os"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "dev" {
		os.Args = append(os.Args[:1], os.Args[2:]...)
	}
	addr := flag.String("http", "127.0.0.1:8090", "")
	preset := flag.String("preset", "", "")
	flag.Parse()
	http.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok")) })
	http.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(MSG + " " + *preset + " " + os.Getenv("SITE_DATA_DIR"))) })
	_ = http.ListenAndServe(*addr, nil)
}
`

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func get(port int) (int, string) {
	resp, err := http.Get("http://127.0.0.1:" + strconv.Itoa(port) + "/")
	if err != nil {
		return 0, ""
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func waitFor(t *testing.T, port int, code int, body string) {
	t.Helper()
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		if c, b := get(port); c == code && strings.Contains(b, body) {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	c, b := get(port)
	t.Fatalf("want %d %q, got %d %q", code, body, c, b)
}

func write(t *testing.T, dir, name, body string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	// mtime granularity: make every write a visible change
	later := time.Now().Add(time.Duration(time.Now().UnixNano()%1000+1) * time.Millisecond)
	_ = os.Chtimes(p, later, later)
}

// TestRunBuildsServesAndRebuilds: first build fails → the log is served (500); a fix → the site (preset from the
// Makefile, data in .vibechat/pb_data); an edit → rebuilt; a broken edit → the previous site keeps serving.
func TestRunBuildsServesAndRebuilds(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go is required")
	}
	if runtime.GOOS == "windows" {
		t.Skip("Go projects run on the Linux server")
	}
	dir := t.TempDir()
	write(t, dir, "go.mod", "module example.com/site\n\ngo 1.22\n")
	write(t, dir, "Makefile", "PRESET ?= shop\n")
	write(t, dir, "cmd/site/main.go", siteMain)
	write(t, dir, "cmd/site/msg.go", "package main\n\nconst MSG = \n") // broken
	port := freePort(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, Options{Dir: dir, Port: port, Cache: t.TempDir(), Poll: 200 * time.Millisecond, Out: io.Discard})
	}()
	defer func() {
		cancel()
		<-done
	}()
	waitFor(t, port, http.StatusInternalServerError, "The Go build failed")
	first := phaseIs(t, dir, buildstate.Failed)
	if first.BuildID != 1 || first.Error == "" || !strings.Contains(first.Error, "msg.go") || first.LastGood != nil {
		t.Fatalf("first build: %+v", first)
	}
	write(t, dir, "cmd/site/msg.go", "package main\n\nconst MSG = \"v1\"\n")
	waitFor(t, port, http.StatusOK, "v1 shop "+filepath.Join(dir, ".vibechat/pb_data"))
	if ready := phaseIs(t, dir, buildstate.Ready); ready.BuildID != 2 || ready.Error != "" || ready.LastGood == nil || ready.LastGood.BuildID != 2 {
		t.Fatalf("ready: %+v", ready)
	}
	write(t, dir, "cmd/site/msg.go", "package main\n\nconst MSG = \"v2\"\n")
	waitFor(t, port, http.StatusOK, "v2")
	write(t, dir, "cmd/site/msg.go", "package main\n\nconst MSG = v3 broken\n")
	failed := phaseIs(t, dir, buildstate.Failed)
	waitFor(t, port, http.StatusOK, "v2")
	if failed.BuildID != 4 || failed.LastGood == nil || failed.LastGood.BuildID != 3 || failed.SourceFingerprint != buildstate.Hash(Fingerprint(dir)) {
		t.Fatalf("broken edit: %+v", failed)
	}
	if log := buildstate.ReadLog(dir, 1<<20); !strings.Contains(log, "$ go build") || !strings.Contains(log, "=== build #4 failed") || !strings.Contains(log, "msg.go") {
		t.Fatalf("build.log:\n%s", log)
	}
}

func TestFingerprintIgnoresGeneratedAndOutput(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "a.go", "package a")
	before := Fingerprint(dir)
	write(t, dir, "a_templ.go", "package a")
	write(t, dir, "sections_gen.go", "package a")
	write(t, dir, ".vibechat/bin/site", "x")
	write(t, dir, ".git/HEAD", "x")
	write(t, dir, "storage/app/database.sqlite", "x")
	write(t, dir, ".tools/tailwindcss-4.3.5", "x")
	if Fingerprint(dir) != before {
		t.Fatal("generated files or output changed the fingerprint")
	}
	write(t, dir, "b.templ", "x")
	if Fingerprint(dir) == before {
		t.Fatal("a source change did not change the fingerprint")
	}
	if !templStale(dir) {
		t.Fatal("b.templ has no b_templ.go: stale")
	}
}

func TestBuildingPageWaitUi(t *testing.T) {
	for _, want := range []string{
		"Building the Go site",
		"templ generate, go build",
		"prefers-reduced-motion",
		`role="status"`,
		"aria-busy",
		"elapsed",
		"This page reloads by itself",
	} {
		if !strings.Contains(buildingPage, want) {
			t.Fatalf("building page: missing %q", want)
		}
	}
	if strings.Contains(buildingPage, "BUILDY_LOCALES") || !strings.Contains(buildingPage, `"ru":{`) || !strings.Contains(buildingPage, `"en":{`) {
		t.Fatal("building page: the locales were not put into the script")
	}
	if strings.Contains(buildingPage, "percent complete") || strings.Contains(buildingPage, "% complete") {
		t.Fatal("building page must not invent a percentage")
	}
}

func TestSitePackage(t *testing.T) {
	dir := t.TempDir()
	if sitePackage(dir) != "." {
		t.Fatal("empty dir: want .")
	}
	write(t, dir, "main.go", "package main\n")
	if sitePackage(dir) != "." {
		t.Fatal("root main.go: want .")
	}
	write(t, dir, "cmd/site/main.go", "package main\n")
	if sitePackage(dir) != "./cmd/site" {
		t.Fatal("cmd/site/main.go must win")
	}
}

const rootMain = `package main

import (
	"fmt"
	"net/http"
	"os"
)

func main() {
	port := "0"
	for i, a := range os.Args {
		if a == "--port" && i+1 < len(os.Args) {
			port = os.Args[i+1]
		}
	}
	http.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200); fmt.Fprint(w, "ok") })
	http.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "root "+os.Getenv("PORT")) })
	_ = http.ListenAndServe("127.0.0.1:"+port, nil)
}
`

// TestRunRootMainServesWithPort: a project with main.go at the root (laravel-starter layout) is
// built as "." and started with `dev --port N`.
func TestRunRootMainServesWithPort(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go is required")
	}
	if runtime.GOOS == "windows" {
		t.Skip("Go projects run on the Linux server")
	}
	dir := t.TempDir()
	write(t, dir, "go.mod", "module example.com/site\n\ngo 1.22\n")
	write(t, dir, "Makefile", "PRESET ?= corporate\n")
	write(t, dir, "main.go", rootMain)
	port := freePort(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, Options{Dir: dir, Port: port, Cache: t.TempDir(), Poll: 200 * time.Millisecond, Out: io.Discard})
	}()
	defer func() {
		cancel()
		<-done
	}()
	waitFor(t, port, http.StatusOK, "root")
	if ready := phaseIs(t, dir, buildstate.Ready); ready.Error != "" {
		t.Fatalf("ready: %+v", ready)
	}
}

func TestFingerprintFollowsCSSInputsButNotTheStepOutput(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "main.go", "package main")
	write(t, dir, "scripts/css.sh", "#!/usr/bin/env bash\nOUT=resources/assets/ui8kit.css\ntrue\n")
	write(t, dir, "resources/css/brand.css", "a")
	write(t, dir, "ui8kit.config.json", "{}")
	write(t, dir, "resources/assets/ui8kit.css", "built")
	base := Fingerprint(dir)
	write(t, dir, "resources/assets/ui8kit.css", "built again, longer")
	if Fingerprint(dir) != base {
		t.Fatal("the CSS step's output changed the fingerprint")
	}
	for _, f := range []string{"resources/css/brand.css", "ui8kit.config.json"} {
		write(t, dir, f, "changed "+f)
		if Fingerprint(dir) == base {
			t.Fatalf("%s did not change the fingerprint", f)
		}
		base = Fingerprint(dir)
	}
}

func TestPresetFromDotEnvWinsOverMakefile(t *testing.T) {
	dir := t.TempDir()
	if got := presetFor(dir); got != "" {
		t.Fatalf("no files: %q", got)
	}
	write(t, dir, "Makefile", "PRESET ?= corporate\n")
	if got := presetFor(dir); got != "corporate" {
		t.Fatalf("Makefile only: %q", got)
	}
	write(t, dir, ".env", "APP_NAME=x\n# APP_PRESET=shop\nAPP_PRESET=\"blog\" # chosen\n")
	if got := presetFor(dir); got != "blog" {
		t.Fatalf(".env: %q", got)
	}
	write(t, dir, ".env", "APP_PRESET=\n")
	if got := presetFor(dir); got != "corporate" {
		t.Fatalf("empty APP_PRESET falls back to the Makefile: %q", got)
	}
}
