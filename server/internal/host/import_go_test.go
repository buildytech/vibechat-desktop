package host

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/buildytech/vibechat-desktop/server/internal/templates"
)

func TestGoAdapterDetectAndValidate(t *testing.T) {
	a := goAdapter{}
	ok := rustInput(map[string]string{
		"go.mod":  "module app\n\ngo 1.27\n",
		"go.sum":  "example.com/x v1.0.0 h1:AAAA=\n",
		"main.go": "package main\n\nfunc main() {}\n",
	})
	if !a.Detect(ok) || a.ID() != "go" || a.Runner() != "go-templ" {
		t.Fatal("a root main.go project is not detected as go / go-templ")
	}
	if err := a.Validate(context.Background(), ok, templates.Profile{}); err != nil {
		t.Fatalf("validate: %v", err)
	}
	// The PocketBase templ starter keeps the templ adapter (cmd/site/main.go).
	if a.Detect(rustInput(map[string]string{"go.mod": "module app\n", "cmd/site/main.go": "package main\n"})) {
		t.Fatal("cmd/site/main.go must not be claimed as the root-main adapter")
	}
	if a.Detect(rustInput(map[string]string{"go.mod": "module app\n", "main.go": "package main\n", "Cargo.toml": "[package]\n"})) {
		t.Fatal("Cargo.toml next to go.mod is not this adapter")
	}
	for name, files := range map[string]map[string]string{
		"no go.sum":  {"go.mod": "module app\n\ngo 1.27\n", "main.go": "package main\n"},
		"no main.go": {"go.mod": "module app\n\ngo 1.27\n", "go.sum": "x\n"},
		"go too new": {"go.mod": "module app\n\ngo 1.28\n", "go.sum": "x\n", "main.go": "package main\n"},
		"go.work":    {"go.mod": "module app\n\ngo 1.27\n", "go.sum": "x\n", "main.go": "package main\n", "go.work": "go 1.27\nuse .\n"},
		"vendor":     {"go.mod": "module app\n\ngo 1.27\n", "go.sum": "x\n", "main.go": "package main\n", "vendor/modules.txt": "# x\n"},
	} {
		if err := a.Validate(context.Background(), rustInput(files), templates.Profile{}); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
	dir := t.TempDir()
	if err := a.Fill(dir, ok, templates.Profile{}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, ".gitignore")); !strings.Contains(string(b), ".vibechat/") {
		t.Fatalf(".gitignore: %q", b)
	}
}
