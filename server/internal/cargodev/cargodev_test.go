package cargodev

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/buildytech/vibechat-desktop/server/internal/buildstate"
)

// waitPhase waits until the state file of dir says phase and answers it.
func waitPhase(t *testing.T, dir string, phase buildstate.Phase) buildstate.State {
	t.Helper()
	var st buildstate.State
	waitFor(t, "build phase "+string(phase), func() bool {
		var err error
		st, err = buildstate.Read(dir)
		return err == nil && st.Phase == phase
	})
	return st
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestFingerprintWatchesBuildInputsOnly(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "Cargo.toml"), "[package]\n")
	write(t, filepath.Join(dir, "src/main.rs"), "fn main() {}\n")
	write(t, filepath.Join(dir, "resources/views/home.html"), "<p>a</p>")
	base := Fingerprint(dir)
	if !strings.Contains(base, "main.rs") || strings.Contains(base, "home.html") {
		t.Fatalf("fingerprint:\n%s", base)
	}
	// Templates, build output and VCS do not rebuild (templates are read from disk in debug).
	write(t, filepath.Join(dir, "resources/views/home.html"), "<p>changed</p>")
	write(t, filepath.Join(dir, "target/debug/build/x.rs"), "x")
	write(t, filepath.Join(dir, ".git/a.rs"), "x")
	if Fingerprint(dir) != base {
		t.Fatal("a template or target/ change changed the fingerprint")
	}
	for _, f := range []string{"src/main.rs", "Cargo.lock", "migrations/1.sql", "build.rs"} {
		write(t, filepath.Join(dir, f), "// changed "+f)
		if Fingerprint(dir) == base {
			t.Fatalf("%s did not change the fingerprint", f)
		}
		base = Fingerprint(dir)
	}
}

func freePort(t *testing.T) int {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func get(t *testing.T, url string) (int, string) {
	res, err := http.Get(url)
	if err != nil {
		return 0, err.Error()
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

func waitFor(t *testing.T, what string, f func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		if f() {
			return
		}
	}
	t.Fatalf("timed out: %s", what)
}

// A fake cargo: `build` reports a compile step, waits for the test's go-ahead file, fails while src/main.rs has
// "BROKEN"; `run` serves the folder with python3 on $PORT.
const fakeCargo = `#!/bin/sh
cd "$PWD"
case "$1" in
build)
  echo "   Compiling demo v0.1.0"
  while [ ! -f go ]; do sleep 0.05; done
  if grep -q BROKEN src/main.rs; then echo "error[E0425]: cannot find value" >&2; exit 101; fi
  echo "    Finished dev"
  ;;
run)
  exec python3 -m http.server "$PORT" --bind 127.0.0.1 --directory site
  ;;
esac
`

func TestRunShowsStatusThenSiteThenFailure(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("needs python3 for the fake site")
	}
	dir := t.TempDir()
	cargo := filepath.Join(t.TempDir(), "cargo")
	write(t, cargo, fakeCargo)
	_ = os.Chmod(cargo, 0o755)
	write(t, filepath.Join(dir, "Cargo.toml"), "[package]\n")
	write(t, filepath.Join(dir, "src/main.rs"), "fn main() {}\n")
	write(t, filepath.Join(dir, "site/index.html"), "hello from the site")
	port := freePort(t)
	base := "http://127.0.0.1:" + strconv.Itoa(port)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, Options{Dir: dir, Port: port, Lock: filepath.Join(t.TempDir(), "lock"), Poll: 100 * time.Millisecond, Out: io.Discard, Cargo: cargo})
	}()
	defer func() {
		cancel()
		<-done
	}()

	// While the first build runs: 503 with the status page, and the JSON status names the step.
	waitFor(t, "the status page", func() bool {
		code, body := get(t, base+"/")
		return code == http.StatusServiceUnavailable && strings.Contains(body, "Compiling demo")
	})
	if code, body := get(t, base+StatusPath); code != 200 || !strings.Contains(body, `"building":true`) || !strings.Contains(body, `"compiled":1`) {
		t.Fatalf("status %d %s", code, body)
	}
	// The state file says the same, with the start time and what is being built; nothing is finished yet.
	building := waitPhase(t, dir, buildstate.Building)
	if building.BuildID != 1 || building.StartedAt == "" || building.FinishedAt != "" || building.SourceFingerprint != buildstate.Hash(Fingerprint(dir)) {
		t.Fatalf("building: %+v", building)
	}
	write(t, filepath.Join(dir, "go"), "")
	waitFor(t, "the site", func() bool {
		code, body := get(t, base+"/")
		return code == 200 && strings.Contains(body, "hello from the site")
	})
	ready := waitPhase(t, dir, buildstate.Ready)
	if ready.BuildID != 1 || ready.FinishedAt == "" || ready.Error != "" || ready.LastGood == nil || ready.LastGood.BuildID != 1 || ready.SourceFingerprint != building.SourceFingerprint {
		t.Fatalf("ready: %+v", ready)
	}

	// A broken edit: the previous build keeps serving, and the state says the new build failed, why, and which build
	// the running site came from.
	write(t, filepath.Join(dir, "src/main.rs"), "BROKEN\n")
	failed := waitPhase(t, dir, buildstate.Failed)
	if code, body := get(t, base+"/"); code != 200 || !strings.Contains(body, "hello") {
		t.Fatalf("after a failed rebuild: %d %s", code, body)
	}
	if failed.BuildID != 2 || !strings.Contains(failed.Error, "E0425") || failed.LastGood == nil || failed.LastGood.BuildID != 1 ||
		failed.SourceFingerprint == ready.SourceFingerprint || failed.SourceFingerprint != buildstate.Hash(Fingerprint(dir)) {
		t.Fatalf("failed: %+v", failed)
	}
	if log := buildstate.ReadLog(dir, 1<<20); !strings.Contains(log, "=== build #1 ready") || !strings.Contains(log, "=== build #2 started") ||
		!strings.Contains(log, "error[E0425]") || !strings.Contains(log, "=== build #2 failed") || strings.Contains(log, "hello from the site") {
		t.Fatalf("build.log:\n%s", log)
	}
	// A fixed edit: rebuilt and served again.
	write(t, filepath.Join(dir, "src/main.rs"), "fn main() { /* fixed */ }\n")
	write(t, filepath.Join(dir, "site/index.html"), "hello again")
	waitFor(t, "the rebuilt site", func() bool {
		code, body := get(t, base+"/")
		return code == 200 && strings.Contains(body, "hello again")
	})
	if again := waitPhase(t, dir, buildstate.Ready); again.BuildID != 3 || again.Error != "" || again.LastGood.BuildID != 3 {
		t.Fatalf("fixed: %+v", again)
	}
}

func TestFirstBuildFailureServesTheLog(t *testing.T) {
	dir := t.TempDir()
	cargo := filepath.Join(t.TempDir(), "cargo")
	write(t, cargo, fakeCargo)
	_ = os.Chmod(cargo, 0o755)
	write(t, filepath.Join(dir, "src/main.rs"), "BROKEN\n")
	write(t, filepath.Join(dir, "go"), "")
	port := freePort(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, Options{Dir: dir, Port: port, Lock: filepath.Join(t.TempDir(), "lock"), Poll: 100 * time.Millisecond, Out: io.Discard, Cargo: cargo})
	}()
	defer func() {
		cancel()
		<-done
	}()
	base := "http://127.0.0.1:" + strconv.Itoa(port)
	waitFor(t, "the failure page", func() bool {
		code, body := get(t, base+"/")
		return code == http.StatusInternalServerError && strings.Contains(body, "E0425")
	})
	if _, body := get(t, base+StatusPath); !strings.Contains(body, `"failed":true`) || !strings.Contains(body, `"log":`) || !strings.Contains(body, "E0425") {
		t.Fatalf("status (a failure carries the end of the log) %s", body)
	}
	st := waitPhase(t, dir, buildstate.Failed)
	if st.BuildID != 1 || !strings.HasPrefix(st.Error, "error[E0425]") || st.LastGood != nil || st.FinishedAt == "" {
		t.Fatalf("first build failed: %+v", st)
	}
}

// A site that dies while it starts fails the build too, with the site's own first output as the reason.
func TestSiteThatDiesOnStartFailsTheBuild(t *testing.T) {
	dir := t.TempDir()
	cargo := filepath.Join(t.TempDir(), "cargo")
	write(t, cargo, `#!/bin/sh
case "$1" in
build) echo "    Finished dev" ;;
run) echo "thread main panicked: no such table users" >&2; exit 1 ;;
esac
`)
	_ = os.Chmod(cargo, 0o755)
	write(t, filepath.Join(dir, "src/main.rs"), "fn main() {}\n")
	port := freePort(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, Options{Dir: dir, Port: port, Lock: filepath.Join(t.TempDir(), "lock"), Poll: 100 * time.Millisecond, Out: io.Discard, Cargo: cargo})
	}()
	defer func() {
		cancel()
		<-done
	}()
	st := waitPhase(t, dir, buildstate.Failed)
	if !strings.Contains(st.Error, "exited right after it started") || !strings.Contains(st.Error, "no such table users") {
		t.Fatalf("state: %+v", st)
	}
	if log := buildstate.ReadLog(dir, 1<<20); !strings.Contains(log, "no such table users") {
		t.Fatalf("build.log:\n%s", log)
	}
}

func TestSiteEnvIsTheDebugPreview(t *testing.T) {
	env := strings.Join(SiteEnv(4321), " ")
	for _, want := range []string{"PORT=4321", "HOST=127.0.0.1", "APP_ENV=local", "APP_DEBUG=true"} {
		if !strings.Contains(env, want) {
			t.Errorf("SiteEnv lacks %s: %s", want, env)
		}
	}
}
