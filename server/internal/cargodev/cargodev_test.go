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

// The CSS step (ADR 0011): scripts/css.sh runs before the first cargo build; a style change reruns it without a cargo
// build and the site serves the new CSS; a failing step fails the build and the site keeps running. Neither the
// Cargo.lock the first build writes nor the CSS the step writes counts as a change.
func TestCSSStepBeforeBuildAndOnStyleChange(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("needs python3 for the fake site")
	}
	dir := t.TempDir()
	cargo := filepath.Join(t.TempDir(), "cargo")
	write(t, cargo, `#!/bin/sh
case "$1" in
build) [ -f Cargo.lock ] || echo "# lock" > Cargo.lock; echo b >> builds.txt; echo "    Finished dev" ;;
run) exec python3 -m http.server "$PORT" --bind 127.0.0.1 --directory site ;;
esac
`)
	_ = os.Chmod(cargo, 0o755)
	write(t, filepath.Join(dir, "Cargo.toml"), "[package]\n")
	write(t, filepath.Join(dir, "src/main.rs"), "fn main() {}\n")
	write(t, filepath.Join(dir, "Cargo.lock"), "# lock\n") // `cargo fetch` at install writes it before the first build
	write(t, filepath.Join(dir, "site/index.html"), "<p class=\"brand\">hi</p>")
	write(t, filepath.Join(dir, "styles/brand.css"), ".brand{color:red}")
	write(t, filepath.Join(dir, "storage/app.sqlite"), "data")
	write(t, filepath.Join(dir, "scripts/css.sh"), `set -eu
OUT=site/ui.css
echo "tailwind=${TAILWIND:-none}"
echo run >> css-runs.txt
grep -q BROKEN styles/brand.css && { echo "CssSyntaxError: Unexpected } in brand.css" >&2; exit 1; }
cat styles/*.css > $OUT
`)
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
	waitFor(t, "the site with the built CSS", func() bool {
		code, body := get(t, base+"/ui.css")
		return code == 200 && strings.Contains(body, "color:red")
	})
	first := waitPhase(t, dir, buildstate.Ready)
	// The step rewrote site/ui.css during the build: that output is not an input, so the build is up to date.
	if first.SourceFingerprint != buildstate.Hash(StateFingerprint(dir)) {
		t.Fatalf("a fresh build is not up to date: recorded %s, now %s\n%s", first.SourceFingerprint, buildstate.Hash(StateFingerprint(dir)), StateFingerprint(dir))
	}
	count := func(f string) int {
		b, _ := os.ReadFile(filepath.Join(dir, f))
		return strings.Count(string(b), "\n")
	}
	// Several polls later: still one build and one CSS run (the lock file and the CSS output are not changes), and the
	// site's data folder does not count either.
	write(t, filepath.Join(dir, "storage/app.sqlite"), "more data")
	time.Sleep(800 * time.Millisecond)
	if b, c := count("builds.txt"), count("css-runs.txt"); b != 1 || c != 1 {
		t.Fatalf("after the first start: %d builds, %d CSS runs; want 1 and 1", b, c)
	}
	if log := buildstate.ReadLog(dir, 1<<20); !strings.Contains(log, "$ bash scripts/css.sh") || strings.Index(log, "$ bash scripts/css.sh") > strings.Index(log, "cargo build") {
		t.Fatalf("build.log (the CSS step comes before cargo build):\n%s", log)
	}

	// A style edit: the CSS step only, no cargo build, the new CSS is served, the build is ready again.
	write(t, filepath.Join(dir, "styles/brand.css"), ".brand{color:blue}")
	if first.SourceFingerprint == buildstate.Hash(StateFingerprint(dir)) {
		t.Fatal("a style-only edit left the build looking up to date")
	}
	waitFor(t, "the rebuilt CSS", func() bool {
		_, body := get(t, base+"/ui.css")
		return strings.Contains(body, "color:blue")
	})
	st := waitPhase(t, dir, buildstate.Ready)
	if st.BuildID != 2 || count("builds.txt") != 1 || count("css-runs.txt") != 2 {
		t.Fatalf("after a style edit: build %d, %d cargo builds, %d CSS runs", st.BuildID, count("builds.txt"), count("css-runs.txt"))
	}
	if st.SourceFingerprint == first.SourceFingerprint || st.SourceFingerprint != buildstate.Hash(StateFingerprint(dir)) {
		t.Fatalf("after the style rebuild the recorded fingerprint must be the new one and current: %s then %s, now %s",
			first.SourceFingerprint, st.SourceFingerprint, buildstate.Hash(StateFingerprint(dir)))
	}
	// A broken stylesheet: the build fails with the step's error, the site keeps the last CSS.
	write(t, filepath.Join(dir, "styles/brand.css"), ".brand{color:green}} BROKEN")
	failed := waitPhase(t, dir, buildstate.Failed)
	if !strings.Contains(failed.Error, "CssSyntaxError") || failed.LastGood == nil || failed.LastGood.BuildID != 2 {
		t.Fatalf("failed CSS step: %+v", failed)
	}
	if _, body := get(t, base+"/ui.css"); !strings.Contains(body, "color:blue") {
		t.Fatalf("the site lost its CSS: %s", body)
	}
	// A Rust edit runs the CSS step and then cargo build (classes can live in code).
	write(t, filepath.Join(dir, "styles/brand.css"), ".brand{color:black}")
	write(t, filepath.Join(dir, "src/main.rs"), "fn main() { /* edit */ }\n")
	waitFor(t, "a rebuild with the CSS step", func() bool {
		_, body := get(t, base+"/ui.css")
		return strings.Contains(body, "color:black") && count("builds.txt") == 2
	})
	waitPhase(t, dir, buildstate.Ready)
}

func TestStyleFingerprintSkipsDataAndBuildOutput(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "crates/ui/styles/brand.css"), "a")
	write(t, filepath.Join(dir, "resources/views/home.html"), "a")
	base := StyleFingerprint(dir)
	if !strings.Contains(base, "brand.css") || !strings.Contains(base, "home.html") {
		t.Fatalf("style fingerprint:\n%s", base)
	}
	for _, f := range []string{"storage/x.json", "target/tools/a.css", ".vibechat/build.log", "node_modules/a/b.css", "README.txt"} {
		write(t, filepath.Join(dir, f), "x")
	}
	if StyleFingerprint(dir) != base {
		t.Fatalf("data, build output or other files changed the style fingerprint:\n%s", StyleFingerprint(dir))
	}
}

func TestStateFingerprintIncludesCSSInputs(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "Cargo.toml"), "[package]\n")
	write(t, filepath.Join(dir, "src/main.rs"), "fn main() {}\n")
	write(t, filepath.Join(dir, "crates/ui/styles/brand.css"), ".a{color:red}")
	write(t, filepath.Join(dir, "crates/ui/styles/index.css"), "@import \"tailwindcss\";")
	write(t, filepath.Join(dir, "ui8kit.config.json"), "{}")
	write(t, filepath.Join(dir, "crates/ui/assets/ui8kit.css"), "built")
	// No CSS step: the CSS files are not build inputs.
	plain := StateFingerprint(dir)
	write(t, filepath.Join(dir, "crates/ui/styles/brand.css"), ".a{color:blue}")
	if StateFingerprint(dir) != plain || StateFingerprint(dir) != Fingerprint(dir) {
		t.Fatal("a project without a CSS step must fingerprint its build inputs only")
	}
	write(t, filepath.Join(dir, "scripts/css.sh"), "#!/usr/bin/env bash\nOUT=crates/ui/assets/ui8kit.css\ntrue\n")
	base := StateFingerprint(dir)
	for _, f := range []string{"crates/ui/styles/brand.css", "crates/ui/styles/index.css", "ui8kit.config.json", "resources/views/home.html"} {
		write(t, filepath.Join(dir, f), "changed "+f)
		now := StateFingerprint(dir)
		if now == base {
			t.Fatalf("%s did not change the state fingerprint", f)
		}
		base = now
	}
	// The stylesheet the step writes is a result: rewriting it (new size, new mtime) changes nothing.
	write(t, filepath.Join(dir, "crates/ui/assets/ui8kit.css"), "built again, longer")
	if StateFingerprint(dir) != base {
		t.Fatal("the CSS step's output changed the state fingerprint")
	}
	// The loop's own detector still keeps the build inputs apart: a style edit is not a rebuild.
	b := Fingerprint(dir)
	write(t, filepath.Join(dir, "crates/ui/styles/brand.css"), "again")
	if Fingerprint(dir) != b {
		t.Fatal("a style edit changed the Rust build fingerprint")
	}
}

// A managed Rust starter builds and runs with its PostgreSQL features; without features the crate's defaults.
func TestCargoArgsCarryFeatures(t *testing.T) {
	plain := &loop{o: Options{}}
	if got := strings.Join(plain.cargoArgs("run", "--quiet"), " "); got != "run --quiet" {
		t.Fatalf("no features: %q", got)
	}
	l := &loop{o: Options{Features: " laravel-rust/database-postgres,fasty-admin/postgres "}}
	if got := strings.Join(l.cargoArgs("build"), " "); got != "build --features laravel-rust/database-postgres,fasty-admin/postgres" {
		t.Fatalf("features: %q", got)
	}
}
