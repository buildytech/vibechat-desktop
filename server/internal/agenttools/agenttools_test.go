package agenttools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestEnsureTailwindChecksTheDownload(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("exec bit")
	}
	body := []byte("#!/bin/sh\necho tailwindcss v" + TailwindVersion + "\n")
	sum := sha256.Sum256(body)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(body) }))
	defer srv.Close()
	ctx := context.Background()

	cache := t.TempDir()
	bad := TailwindAsset{Name: "tailwindcss-linux-x64", SHA256: strings.Repeat("0", 64)}
	if _, err := ensureTailwind(ctx, cache, bad, srv.URL, srv.Client(), nil); err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Fatalf("a wrong checksum must fail: %v", err)
	}
	if TailwindReady(cache) {
		t.Fatal("a file that failed the check is in place")
	}
	if left, _ := filepath.Glob(filepath.Join(cache, ".tailwind-*")); len(left) != 0 {
		t.Fatalf("leftovers: %v", left)
	}
	good := TailwindAsset{Name: bad.Name, SHA256: hex.EncodeToString(sum[:])}
	p, err := ensureTailwind(ctx, cache, good, srv.URL, srv.Client(), nil)
	if err != nil || p != TailwindPath(cache) || !TailwindReady(cache) {
		t.Fatalf("ensure: %q %v", p, err)
	}
	// Present: no second download (the server is gone).
	srv.Close()
	if _, err := ensureTailwind(ctx, cache, good, srv.URL, srv.Client(), nil); err != nil {
		t.Fatalf("second ensure downloaded again: %v", err)
	}
}

func TestPinnedTailwindMatchesTheStarters(t *testing.T) {
	// scripts/css.sh of fastyrusty/starter and fastygo/laravel-starter pin the same release and checksums.
	if TailwindVersion != "4.3.5" || TailwindAssets["linux/amd64"].SHA256 != "e47695cee3f0d90623a91f3939b08bdee610eb5ad99340adff9d4145b284d6cc" ||
		TailwindAssets["linux/arm64"].SHA256 != "ffcd0d21dbd7c605dc12743ff0c0b47debc963c86b399674084c1c8f2c96ecad" {
		t.Fatal("Tailwind pin changed: update the starters' scripts/css.sh pins too")
	}
	for k, a := range TailwindAssets {
		if len(a.SHA256) != 64 || !strings.HasPrefix(a.Name, "tailwindcss-") {
			t.Errorf("%s: %+v", k, a)
		}
	}
	if u := TailwindURL("tailwindcss-linux-x64"); u != "https://github.com/tailwindlabs/tailwindcss/releases/download/v4.3.5/tailwindcss-linux-x64" {
		t.Fatal(u)
	}
}

func TestAgentToolchain(t *testing.T) {
	rust, gocache, tools := t.TempDir(), t.TempDir(), t.TempDir()
	root := filepath.Join(rust, "toolchain")
	for _, d := range []string{root, filepath.Join(rust, "cargo")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(TailwindPath(tools), []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	tc := Agent(rust, []string{"/nonexistent/rust", root}, true, gocache, tools)
	env := strings.Join(tc.Env, "\n")
	for _, want := range []string{"CARGO_HOME=" + filepath.Join(rust, "cargo"), "CARGO_NET_OFFLINE=true",
		"CARGO_TARGET_DIR=" + AgentTargetDir(rust), "TAILWIND=" + TailwindPath(tools), "TAILWIND_VERSION=" + TailwindVersion} {
		if !strings.Contains(env, want) {
			t.Errorf("env lacks %s:\n%s", want, env)
		}
	}
	read := strings.Join(tc.Read, "\n")
	if !strings.Contains(read, root) || !strings.Contains(read, filepath.Join(rust, "cargo")) || !strings.Contains(read, TailwindPath(tools)) ||
		strings.Contains(read, "/nonexistent") {
		t.Errorf("read paths:\n%s", read)
	}
	if runtime.GOOS == "linux" {
		if _, err := os.Stat("/usr/include"); err == nil && !strings.Contains(read, "/usr/include") {
			t.Error("the C headers are not readable for the agent's build scripts")
		}
	}
	if len(tc.Write) == 0 || tc.Write[0] != AgentTargetDir(rust) {
		t.Errorf("write paths: %v", tc.Write)
	}
	if st, err := os.Stat(AgentTargetDir(rust)); err != nil || !st.IsDir() {
		t.Error("the agents' target folder is not made")
	}
	for _, p := range append(append([]string{}, tc.Read...), tc.Write...) {
		if strings.Contains(p, "secrets") || strings.Contains(p, "auth") {
			t.Errorf("a secret folder in the agent's paths: %s", p)
		}
	}
	// Rust not installed yet: the target dir is still set (the bridge keeps its environment), cargo is reported missing.
	none := Agent(rust, []string{root}, false, "", "")
	if none.Cargo || !strings.Contains(strings.Join(none.Env, " "), "CARGO_TARGET_DIR=") || none.Tailwind != "" {
		t.Errorf("not installed: %+v", none)
	}
}

func TestNote(t *testing.T) {
	tc := Toolchain{Cargo: true, Tailwind: "/x/tailwindcss-4.3.5"}
	n := tc.Note(true, false, true, true, true, "")
	for _, want := range []string{"[VibeChat host note]", "needs no network", "do not ask for approvals", "cargo", "make", "rg",
		"Tailwind 4.3.5", "make check", "pipefail", "scripts/css.sh", "build.log"} {
		if !strings.Contains(n, want) {
			t.Errorf("note lacks %q:\n%s", want, n)
		}
	}
	if strings.Contains(n, "/x/") {
		t.Errorf("the note carries a host path: %s", n)
	}
	if (Toolchain{}).Note(false, false, false, false, false, "") != "" {
		t.Error("a note with nothing in it")
	}
	if n := (Toolchain{}).Note(true, false, false, false, false, ""); !strings.Contains(n, "no cargo yet") || !strings.Contains(n, "cargo check") {
		t.Errorf("no cargo: %s", n)
	}
}

func TestNoteGoLayouts(t *testing.T) {
	tc := Toolchain{Go: true, Tailwind: "/x/tailwindcss-4.3.5"}
	root := tc.Note(false, true, true, true, true, ".")
	for _, want := range []string{"[VibeChat host note]", "needs no network", "go", "go vet", "go build -o site .",
		"go run . dev --preset", "--port", "storage/app", "not `./cmd/site`", "scripts/css.sh"} {
		if !strings.Contains(root, want) {
			t.Errorf("root main.go note lacks %q:\n%s", want, root)
		}
	}
	if strings.Contains(root, "go build -o site ./cmd/site") || strings.Contains(root, "pb_data") {
		t.Errorf("root main.go note must not use the PocketBase path:\n%s", root)
	}
	templ := tc.Note(false, true, false, false, true, "./cmd/site")
	for _, want := range []string{"go vet", "go build -o site ./cmd/site", "site dev --http", "pb_data"} {
		if !strings.Contains(templ, want) {
			t.Errorf("templ note lacks %q:\n%s", want, templ)
		}
	}
	if strings.Contains(templ, "go build -o site .") && !strings.Contains(templ, "go build -o site ./cmd/site") {
		t.Errorf("templ note lost ./cmd/site:\n%s", templ)
	}
	if strings.Contains(templ, "storage/app") || strings.Contains(templ, "go run . dev") {
		t.Errorf("templ note must not use the laravel-starter path:\n%s", templ)
	}
}

func TestGoPackage(t *testing.T) {
	dir := t.TempDir()
	if GoPackage(dir) != "." {
		t.Fatalf("empty dir: %q", GoPackage(dir))
	}
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if GoPackage(dir) != "." {
		t.Fatalf("root main.go: %q", GoPackage(dir))
	}
	if err := os.MkdirAll(filepath.Join(dir, "cmd", "site"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cmd", "site", "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if GoPackage(dir) != "./cmd/site" {
		t.Fatalf("cmd/site wins: %q", GoPackage(dir))
	}
}

func TestHasCSSStep(t *testing.T) {
	dir := t.TempDir()
	if HasCSSStep(dir) {
		t.Fatal("empty")
	}
	_ = os.MkdirAll(filepath.Join(dir, "scripts"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, CSSScript), []byte("#!/bin/sh\n"), 0o644)
	if !HasCSSStep(dir) {
		t.Fatal("scripts/css.sh not found")
	}
}
