package host

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/buildytech/vibechat-desktop/server/internal/templates"
)

func rustInput(files map[string]string) *importInput {
	in := &importInput{by: map[string][]byte{}}
	for p, b := range files {
		in.files = append(in.files, importFile{path: p, data: []byte(b)})
		in.by[p] = []byte(b)
	}
	return in
}

func TestRustAdapterDetectAndValidate(t *testing.T) {
	a := rustAdapter{}
	ok := rustInput(map[string]string{
		"Cargo.toml":           "[workspace]\nmembers = [\".\", \"crates/ui\"]\n[package]\nname = \"site\"\nrust-version = \"1.99\"\n",
		"crates/ui/Cargo.toml": "[package]\nname = \"ui\"\nrust-version = \"1.85.0\"\n",
		"src/main.rs":          "fn main() {}\n",
	})
	if !a.Detect(ok) || a.ID() != "rust" || a.Runner() != "cargo" {
		t.Fatal("a Cargo project is not detected as rust/cargo")
	}
	if err := a.Validate(context.Background(), ok, templates.Profile{}); err != nil {
		t.Fatalf("validate: %v", err)
	}
	// A UI8Kit config next to Cargo.toml (fastyrusty/starter) stays rust; a go.mod does not.
	if !a.Detect(rustInput(map[string]string{"Cargo.toml": "[package]\n", "ui8kit.config.json": "{}\n"})) {
		t.Fatal("a Cargo project with ui8kit.config.json must still be rust")
	}
	if a.Detect(rustInput(map[string]string{"Cargo.toml": "[package]\n", "go.mod": "module app\n"})) {
		t.Fatal("a go.mod next to Cargo.toml is not rust")
	}
	for name, files := range map[string]map[string]string{
		"newer rust-version": {"Cargo.toml": "[package]\nrust-version = \"9.0\"\n"},
		"target folder":      {"Cargo.toml": "[package]\n", "target/debug/site": "x"},
		"no root manifest":   {"crates/a/Cargo.toml": "[package]\n"},
	} {
		if err := a.Validate(context.Background(), rustInput(files), templates.Profile{}); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
	dir := t.TempDir()
	if err := a.Fill(dir, ok, templates.Profile{}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, ".gitignore")); !strings.Contains(string(b), "target/") {
		t.Fatalf(".gitignore: %q", b)
	}
}

func TestHasVerifyScriptWithoutPackageJSON(t *testing.T) {
	dir := t.TempDir()
	if hasVerifyScript(dir) {
		t.Fatal("no package.json must mean no verify script, not an error")
	}
	_ = os.WriteFile(filepath.Join(dir, "package.json"), []byte(`{"scripts":{"verify":"echo ok"}}`), 0o644)
	if !hasVerifyScript(dir) {
		t.Fatal("verify script not found")
	}
}
