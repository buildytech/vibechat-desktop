package host

import (
	"slices"
	"strings"
	"testing"

	"github.com/buildytech/vibechat-desktop/server/internal/cargodev"
	"github.com/buildytech/vibechat-desktop/server/internal/store"
	"github.com/buildytech/vibechat-desktop/server/internal/templates"
)

// Phase 8: the Rust starter (fastyrusty/starter) with crates/managed is switchable; its managed tools get the Cargo
// features of the PostgreSQL driver, and its release build passes them too. Go projects are unchanged.
func TestManagedRustStarterGetsTheCargoFeatures(t *testing.T) {
	dir := t.TempDir()
	p := store.Project{ID: "p1", Path: dir}
	rust := templates.Profile{ID: "rust", Runner: "cargo", Tool: "cargo", Build: []string{"cargo", "build", "--release"}}
	goTpl := templates.Profile{ID: "go", Runner: "go-templ", Tool: "go"}

	if err := starterSupported(p, rust); err == nil || !strings.Contains(err.Error(), managedRustAddon) {
		t.Fatalf("no add-on: %v", err)
	}
	// The adapter and the add-on decide, not the name: a site made from the starter (fastyrusty/goitgarage) counts.
	put(t, dir, "buildy.template.json", `{"name":"fastyrusty-goitgarage"}`)
	put(t, dir, managedRustAddon, "//! add-on\n")
	if err := starterSupported(p, rust); err != nil {
		t.Fatalf("site on the rust starter: %v", err)
	}
	// The Rust manifest does not make a Go project switchable, nor another runner.
	if err := starterSupported(p, goTpl); err == nil {
		t.Fatal("go runner with the rust manifest")
	}
	if err := starterSupported(p, templates.Profile{ID: "vite", Runner: "bun"}); err == nil || !strings.Contains(err.Error(), "Laravel starters") {
		t.Fatalf("other runner: %v", err)
	}

	feat := cargodev.EnvFeatures + "=" + managedCargoFeatures
	if env := managedToolEnv(siteBuild{cargo: rustManaged(rust)}, "postgres://u@h/p_1", "ru"); !slices.Contains(env, feat) || !slices.Contains(env, "BUILDY_MANAGED=1") ||
		!slices.Contains(env, "BUILDY_LOCALE=ru") || !slices.Contains(env, "DB_CONNECTION=postgres") {
		t.Fatalf("rust env: %v", env)
	}
	if env := managedToolEnv(siteBuild{cargo: rustManaged(goTpl)}, "postgres://u@h/p_1", ""); slices.ContainsFunc(env, func(s string) bool { return strings.HasPrefix(s, cargodev.EnvFeatures+"=") }) {
		t.Fatalf("go env has cargo features: %v", env)
	}
}
