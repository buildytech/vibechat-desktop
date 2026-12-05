package host

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// Starter fixtures are minimal layouts of the current public ZIPs (see testdata/starters/README.md).
// Detect only (full import is covered live): the Go laravel starter is the go adapter, not templ.

func loadStarterFixture(t *testing.T, name string) *importInput {
	t.Helper()
	root := filepath.Join("testdata", "starters", name)
	var files []importFile
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		files = append(files, importFile{path: filepath.ToSlash(rel), data: data})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatalf("empty fixture %s", name)
	}
	return newImportInput(files)
}

func mustSelect(t *testing.T, in *importInput) importAdapter {
	t.Helper()
	a, err := selectImportAdapter(in)
	if err != nil {
		t.Fatalf("select: %v", err)
	}
	return a
}

func TestDetectCurrentStarterZips(t *testing.T) {
	// fastyrusty/starter @ ab4f44a6813babbf1aab56a8241b8c2ea0fb6fdc: Cargo.toml + ui8kit.config.json (minijinja).
	rust := mustSelect(t, loadStarterFixture(t, "fastyrusty-starter"))
	if rust.ID() != "rust" || rust.Runner() != "cargo" {
		t.Fatalf("fastyrusty/starter: got %s/%s, want rust/cargo", rust.ID(), rust.Runner())
	}

	// fastygo/laravel-starter @ 8090cafa9dbd912e2d596b5a27698d0b7fa2727d: go.mod + main.go + ui8kit.config.json (htmltemplate).
	goSt := mustSelect(t, loadStarterFixture(t, "fastygo-laravel-starter"))
	if goSt.ID() != "go" || goSt.Runner() != "go-templ" {
		t.Fatalf("fastygo/laravel-starter: got %s/%s, want go/go-templ", goSt.ID(), goSt.Runner())
	}
}

func TestDetectPriorityCargoGoOverVite(t *testing.T) {
	svelte := rustInput(map[string]string{
		"ui8kit.config.json": `{"framework":"svelte","runtime":"svelte","contractVersion":"2.0.0"}`,
		"package.json":       `{"name":"app"}`,
		"src/main.ts":        "export {}\n",
	})
	a := mustSelect(t, svelte)
	if a.ID() != "svelte" {
		t.Fatalf("plain Vite svelte: got %s", a.ID())
	}

	react := rustInput(map[string]string{
		"ui8kit.config.json": `{"framework":"react","runtime":"react","contractVersion":"2.0.0"}`,
		"package.json":       `{"name":"app"}`,
		"src/main.tsx":       "export {}\n",
	})
	a = mustSelect(t, react)
	if a.ID() != "react" {
		t.Fatalf("plain Vite react: got %s", a.ID())
	}

	// Cargo.toml + a svelte-looking config still goes to rust (starter markers win over Vite).
	cargoVite := rustInput(map[string]string{
		"Cargo.toml":         "[package]\nname = \"site\"\n",
		"ui8kit.config.json": `{"framework":"svelte","runtime":"svelte","contractVersion":"2.0.0"}`,
		"ui8kit.lock.json":   `{"lockVersion":2,"cli":"3.6.1","items":{}}`,
		"src/main.rs":        "fn main() {}\n",
	})
	a = mustSelect(t, cargoVite)
	if a.ID() != "rust" {
		t.Fatalf("Cargo.toml + svelte ui8kit.config.json: got %s", a.ID())
	}

	// go.mod + root main.go + a svelte-looking config still goes to go (not Vite).
	goVite := rustInput(map[string]string{
		"go.mod":             "module app\n\ngo 1.27\n",
		"ui8kit.config.json": `{"framework":"svelte","runtime":"svelte","contractVersion":"2.0.0"}`,
		"main.go":            "package main\nfunc main() {}\n",
	})
	a = mustSelect(t, goVite)
	if a.ID() != "go" {
		t.Fatalf("go.mod + main.go + svelte ui8kit.config.json: got %s", a.ID())
	}

	// go.mod + cmd/site/main.go (the PocketBase templ starter) stays templ, even with a UI8Kit config.
	templVite := rustInput(map[string]string{
		"go.mod":             "module app\n\ngo 1.27\n",
		"ui8kit.config.json": `{"framework":"svelte","runtime":"svelte","contractVersion":"2.0.0"}`,
		"cmd/site/main.go":   "package main\nfunc main() {}\n",
	})
	a = mustSelect(t, templVite)
	if a.ID() != "templ" {
		t.Fatalf("go.mod + cmd/site + svelte ui8kit.config.json: got %s", a.ID())
	}

	// Both Cargo.toml and go.mod: neither backend adapter claims it, and Vite must not either.
	both := rustInput(map[string]string{
		"Cargo.toml":         "[package]\nname = \"site\"\n",
		"go.mod":             "module app\n\ngo 1.27\n",
		"ui8kit.config.json": `{"framework":"svelte","runtime":"svelte","contractVersion":"2.0.0"}`,
	})
	if (rustAdapter{}).Detect(both) || (templAdapter{}).Detect(both) || (viteAdapter{"svelte"}).Detect(both) {
		t.Fatal("Cargo.toml + go.mod must not be claimed by rust, templ or vite")
	}
	if _, err := selectImportAdapter(both); err == nil {
		t.Fatal("Cargo.toml + go.mod: want a refusal, not a silent claim")
	}
}
