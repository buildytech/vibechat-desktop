package cssstep

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEnvDropsAMissingTailwind(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "tailwindcss-4.3.5")
	if got := Env([]string{"A=1", "TAILWIND=" + bin, "TAILWIND_VERSION=4.3.5"}); strings.Join(got, " ") != "A=1 TAILWIND_VERSION=4.3.5" {
		t.Fatalf("missing binary kept: %v", got)
	}
	_ = os.WriteFile(bin, []byte("x"), 0o755)
	if got := Env([]string{"TAILWIND=" + bin}); len(got) != 1 {
		t.Fatalf("present binary dropped: %v", got)
	}
}

func TestInput(t *testing.T) {
	for _, n := range []string{"brand.css", "home.html", "main.rs", "compose.json", "page.templ", "x.jinja"} {
		if !Input(n) {
			t.Errorf("%s is a CSS input", n)
		}
	}
	for _, n := range []string{"app.sqlite", "Cargo.lock", "logo.png", "notes.txt"} {
		if Input(n) {
			t.Errorf("%s is not a CSS input", n)
		}
	}
}

func TestRunUsesTheProjectScript(t *testing.T) {
	dir := t.TempDir()
	if Has(dir) {
		t.Fatal("no script yet")
	}
	_ = os.MkdirAll(filepath.Join(dir, "scripts"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "scripts/css.sh"), []byte("echo built > out.css\n"), 0o644) // not executable: run with bash
	var out bytes.Buffer
	if err := Run(context.Background(), dir, &out); err != nil {
		t.Fatalf("%v %s", err, out.String())
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "out.css")); string(b) != "built\n" || !strings.Contains(out.String(), "$ bash scripts/css.sh") {
		t.Fatalf("out.css %q, output %q", b, out.String())
	}
	_ = os.WriteFile(filepath.Join(dir, "scripts/css.sh"), []byte("echo boom >&2; exit 3\n"), 0o644)
	out.Reset()
	if err := Run(context.Background(), dir, &out); err == nil || !strings.Contains(out.String(), "boom") {
		t.Fatalf("a failing script: %v %q", err, out.String())
	}
}

func TestOutputIsTheScriptsOUTLine(t *testing.T) {
	dir := t.TempDir()
	if Output(dir) != "" {
		t.Fatal("no script, no output")
	}
	_ = os.MkdirAll(filepath.Join(dir, "scripts"), 0o755)
	script := func(body string) { _ = os.WriteFile(filepath.Join(dir, "scripts", "css.sh"), []byte(body), 0o755) }
	script("#!/usr/bin/env bash\nset -e\nOUT=crates/ui/assets/ui8kit.css\nif x; then OUT=other; fi\n")
	if got, want := Output(dir), filepath.Join(dir, "crates", "ui", "assets", "ui8kit.css"); got != want {
		t.Fatalf("output %q, want %q", got, want)
	}
	script("OUT=\"resources/assets/ui8kit.css\"\n")
	if got := Output(dir); !strings.HasSuffix(got, filepath.Join("resources", "assets", "ui8kit.css")) {
		t.Fatalf("quoted: %q", got)
	}
	for _, bad := range []string{"OUT=$HOME/x.css\n", "OUT=../x.css\n", "OUT=/etc/x.css\n", "echo none\n"} {
		script(bad)
		if Output(dir) != "" {
			t.Fatalf("%q must not name an output", bad)
		}
	}
}
