package server

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"testing/fstest"

	"github.com/buildytech/vibechat-desktop/server/internal/agenttools"
	"github.com/buildytech/vibechat-desktop/server/internal/isolate"
	"github.com/buildytech/vibechat-desktop/server/internal/rustinstall"
	"github.com/buildytech/vibechat-desktop/server/internal/templates"
)

// The pinned buildytech/templates: templates.json lists the templates (picker order, the first is the default) and
// templates/<id> holds each one. A template whose runner this build knows needs no code here, only a pin bump.
//
//go:embed third_party/templates/templates.json
var templatesManifest []byte

//go:embed all:third_party/templates/templates
var templatesFiles embed.FS

// manifest is templates.json (schemaVersion 1).
type manifest struct {
	SchemaVersion int `json:"schemaVersion"`
	Templates     []struct {
		ID          string   `json:"id"`
		Dir         string   `json:"dir"`
		Name        string   `json:"name"`
		Stack       string   `json:"stack"`
		Description string   `json:"description"`
		Runner      string   `json:"runner"`
		Aliases     []string `json:"aliases"`
	} `json:"templates"`
}

// runners are the run profiles this build knows. Dependencies are installed by the host, isolated from the server
// (package isolate) and without lifecycle scripts (--ignore-scripts: package.json is code the agent can write); the
// dev server, isolated the same way, binds 127.0.0.1 on a host-chosen port and its HMR client talks to the preview proxy port.
func runners() map[string]templates.Profile {
	viteDev := []string{"bun", "x", "vite", "--host", "127.0.0.1", "--port", "{port}", "--strictPort"}
	viteEnv := map[string]string{"HMR_CLIENT_PORT": "{hmrPort}", "HMR_PROTOCOL": "{hmrProtocol}", "BROWSER": "none"}
	goCache := isolate.GoCache()
	var goEnv, goWritable []string
	if goCache != "" {
		goEnv, goWritable = isolate.GoEnv(goCache), []string{goCache}
	}
	// The CSS step of the native dev loops (scripts/css.sh, ADR 0011) uses the host's pinned Tailwind CLI, read-only.
	toolsEnv, toolsRO := cssTools()
	goEnv = append(goEnv, toolsEnv...)
	return map[string]templates.Profile{
		"vite-bun": {Runner: "vite-bun", Tool: "bun", Install: []string{"bun", "install", "--ignore-scripts"}, Dev: viteDev, DevEnv: viteEnv, Build: []string{"bun", "run", "build"}},
		// go-templ (ADR 0005): the modules come from the Go proxy into the shared cache; the dev loop is the server's
		// own `go-dev` (templ generate + go build, one build at a time, then the site on {port}; rebuilt on change).
		"go-templ": {
			Runner: "go-templ", Tool: "go", Env: goEnv, Writable: goWritable, ReadOnly: toolsRO,
			Install: []string{"go", "mod", "download"},
			Dev:     []string{"{self}", "go-dev", "--port", "{port}"},
			Build:   []string{"go", "build", "-o", ".vibechat/bin/site", "./cmd/site"},
		},
		// cargo (ADR 0005): any Cargo project (imported as a ZIP into Empty). The toolchain is installed on first use
		// (host.InstallDeps); crates come from crates.io into the shared CARGO_HOME; target/ stays in the project. The
		// dev loop is the server's own `cargo-dev` (cargo build, then cargo run with PORT; a status page while it
		// compiles; rebuilt when Rust sources or manifests change).
		"cargo": cargoRunner(),
		// none: a blank workspace (no project files). Enabled, but install and the dev server do not run.
		"none": {Runner: "none"},
	}
}

// cargoRunner is the cargo run profile: the toolchain roots (system, then the server's own) read-only, their bin
// folders first on PATH, the shared CARGO_HOME read-write.
func cargoRunner() templates.Profile {
	p := templates.Profile{
		Runner: "cargo", Tool: "cargo",
		Install: []string{"cargo", "fetch"},
		Dev:     []string{"{self}", "cargo-dev", "--port", "{port}"},
		// The site learns its public URL (it only serves that host in production) and trusts the preview proxy
		// on loopback, exactly: never "*".
		DevEnv:       map[string]string{"APP_URL": "{origin}", "TRUSTED_PROXIES": "127.0.0.1"},
		Build:        []string{"cargo", "build", "--release"},
		PublicOrigin: true,
	}
	cache := isolate.RustCache()
	if cache == "" {
		return p
	}
	var roots, bins []string
	if rel, ok := rustinstall.Pinned(); ok {
		for _, r := range rustinstall.Roots(isolate.RustUserRoot(cache)) {
			roots, bins = append(roots, r), append(bins, rustinstall.Bin(r, rel))
		}
	}
	p.Env, p.Writable, p.ReadOnly = isolate.RustEnv(cache, bins), []string{isolate.CargoHome(cache)}, roots
	toolsEnv, toolsRO := cssTools()
	p.Env, p.ReadOnly = append(p.Env, toolsEnv...), append(p.ReadOnly, toolsRO...)
	return p
}

// cssTools is what a dev loop's CSS step needs from the host: TAILWIND / TAILWIND_VERSION and the tools cache read-only.
func cssTools() (env, ro []string) {
	cache := agenttools.Cache()
	if cache == "" {
		return nil, nil
	}
	return agenttools.TailwindEnv(cache), []string{cache}
}

// rustProfile is the host's own Rust profile (not in the templates catalog): the template of Cargo projects imported
// into Empty. No files (the ZIP is the project), not in the picker.
func rustProfile(r templates.Profile) templates.Profile {
	r.ID, r.Name, r.Stack, r.Hidden, r.Enabled = "rust", "Rust (Cargo)", "Rust · Cargo", true, true
	r.Description = "A Cargo project imported as a ZIP: cargo build, cargo run with PORT for the preview."
	r.Files = fstest.MapFS{}
	return r
}

// goProfile is the host's own Go profile (not in the templates catalog): a project with main.go at the root
// (fastygo/laravel-starter), imported into Empty. It reuses the go-templ runner (go-dev), which builds "." and
// starts `dev --port`. No files (the ZIP is the project), not in the picker. PublicOrigin so APP_URL is the preview
// origin, as for Cargo.
func goProfile(r templates.Profile) templates.Profile {
	r.ID, r.Name, r.Stack, r.Hidden, r.Enabled = "go", "Go", "Go · SQLite", true, true
	r.Description = "A Go project imported as a ZIP (main.go at the root): go build, go-dev with --port for the preview."
	r.Files = fstest.MapFS{}
	r.Build = []string{"go", "build", "-o", ".vibechat/bin/site", "."}
	r.DevEnv = map[string]string{"APP_URL": "{origin}", "TRUSTED_PROXIES": "127.0.0.1"}
	r.PublicOrigin = true
	return r
}

func sub(f fs.FS, dir string) fs.FS {
	s, err := fs.Sub(f, dir)
	if err != nil {
		panic(err)
	}
	return s
}

// Templates are the project templates of this build, in picker order. A template with a runner this build does not
// know is listed but disabled (the picker shows it as coming soon). A broken manifest is a build error (tests).
func Templates() []templates.Profile {
	ts, err := templatesFrom(templatesManifest, templatesFiles, "third_party/templates")
	if err != nil {
		panic(err)
	}
	return withBuiltins(ts)
}

// withBuiltins adds the host's own profiles the catalog does not have (a catalog entry with the same id wins).
func withBuiltins(ts []templates.Profile) []templates.Profile {
	have := map[string]bool{}
	for _, t := range ts {
		have[t.ID] = true
	}
	if !have["rust"] {
		ts = append(ts, rustProfile(runners()["cargo"]))
	}
	if !have["go"] {
		ts = append(ts, goProfile(runners()["go-templ"]))
	}
	return ts
}

func templatesFrom(raw []byte, files fs.FS, root string) ([]templates.Profile, error) {
	var m manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("templates.json: %w", err)
	}
	if m.SchemaVersion != 1 {
		return nil, fmt.Errorf("templates.json: schemaVersion %d (this build reads 1)", m.SchemaVersion)
	}
	run := runners()
	seen := map[string]bool{}
	out := make([]templates.Profile, 0, len(m.Templates))
	for _, t := range m.Templates {
		for _, id := range append([]string{t.ID}, t.Aliases...) {
			if id == "" || seen[id] {
				return nil, fmt.Errorf("templates.json: id or alias %q empty or used twice", id)
			}
			seen[id] = true
		}
		p := templates.Profile{ID: t.ID, Name: t.Name, Stack: t.Stack, Description: t.Description, Aliases: t.Aliases, Files: sub(files, root+"/"+t.Dir)}
		_, pkgErr := fs.Stat(files, root+"/"+t.Dir+"/package.json")
		switch t.Runner {
		case "none":
			if pkgErr == nil {
				return nil, fmt.Errorf("templates.json: %s: runner none must not ship package.json", t.ID)
			}
		case "go-templ":
			// A layer over the empty workspace (templates ADR 0004): layer.json pins the tree, fetched on first use.
			raw, err := fs.ReadFile(files, root+"/"+t.Dir+"/layer.json")
			if err != nil {
				return nil, fmt.Errorf("templates.json: %s: %s/layer.json missing", t.ID, t.Dir)
			}
			l, err := templates.ParseLayer(raw)
			if err != nil {
				return nil, fmt.Errorf("templates.json: %s: %w", t.ID, err)
			}
			if _, ok := l.Files["go.mod"]; !ok {
				return nil, fmt.Errorf("templates.json: %s: layer.json has no go.mod", t.ID)
			}
			p.Layer, p.Files = l, templates.LayerFS(l)
		default:
			if pkgErr != nil {
				return nil, fmt.Errorf("templates.json: %s: %s/package.json missing", t.ID, t.Dir)
			}
		}
		if r, ok := run[t.Runner]; ok {
			p.Enabled = true
			p.Runner, p.Tool, p.Env, p.Writable, p.ReadOnly = r.Runner, r.Tool, r.Env, r.Writable, r.ReadOnly
			p.Install, p.Dev, p.DevEnv, p.Build, p.PublicOrigin = r.Install, r.Dev, r.DevEnv, r.Build, r.PublicOrigin
		}
		out = append(out, p)
	}
	return out, nil
}
