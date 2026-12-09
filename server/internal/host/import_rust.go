package host

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/buildytech/vibechat-desktop/internal/rustpin"
	"github.com/buildytech/vibechat-desktop/server/internal/golock"
	"github.com/buildytech/vibechat-desktop/server/internal/isolate"
	"github.com/buildytech/vibechat-desktop/server/internal/templates"
)

// The rust adapter (ADR 0005): any Cargo project (a Cargo.toml at the root and no go.mod), imported into an Empty
// project. A UI8Kit config next to it (fastyrusty/starter ships ui8kit.config.json / ui8kit.lock.json, framework
// minijinja) does not hand the ZIP to the Vite adapters: Cargo.toml wins. It is generic: no framework is assumed,
// the project is the ZIP (the host's rust profile has no files to fill in). Crates come from crates.io at install
// (cargo fetch, host side, with network); the build and the build scripts / proc macros run in the tools jail like
// every project tool. Verify is `cargo build` (the debug profile, the one the preview runs, so the first preview
// starts from a warm target/), then the project's own `bun run verify` when it also carries a package.json with one
// (a frontend next to the crate).

type rustAdapter struct{}

func (rustAdapter) ID() string     { return "rust" }
func (rustAdapter) Runner() string { return "cargo" }

func (rustAdapter) Detect(in *importInput) bool {
	_, cargo := in.by["Cargo.toml"]
	_, mod := in.by["go.mod"]
	return cargo && !mod
}

func (rustAdapter) DataPaths() []string {
	return []string{"resources/", "templates/", "static/", "public/", "assets/", "manifest.json"}
}

var rustVersionLine = regexp.MustCompile(`(?m)^\s*rust-version\s*=\s*"([0-9][0-9.]*)"`)

func (rustAdapter) Validate(_ context.Context, in *importInput, _ templates.Profile) error {
	if _, ok := in.by["Cargo.toml"]; !ok {
		return importFail(http.StatusBadRequest, "A Rust import needs Cargo.toml at the root")
	}
	for _, f := range in.files {
		if f.path == "target" || strings.HasPrefix(f.path, "target/") {
			return importFail(http.StatusBadRequest, "A Rust import must not include target/ (build output); export the sources only")
		}
		if path.Base(f.path) != "Cargo.toml" {
			continue
		}
		for _, m := range rustVersionLine.FindAllSubmatch(f.data, -1) {
			if need := string(m[1]); versionLess(rustpin.Toolchain, need) {
				return importFail(http.StatusBadRequest, f.path+": rust-version "+need+" is newer than this server's Rust "+rustpin.Toolchain)
			}
		}
	}
	return nil
}

// Fill keeps Cargo's build folder out of git (the ZIP has no other core to add).
func (rustAdapter) Fill(staging string, _ *importInput, _ templates.Profile) error {
	return templates.EnsureIgnored(staging, templates.CargoIgnore)
}

// Verify builds the project in the tools jail (one Cargo build at a time on the server), then runs the project's own
// `bun run verify` when it has one.
func (rustAdapter) Verify(ctx context.Context, dir string, tpl templates.Profile, log func(string)) (string, error) {
	var out bytes.Buffer
	err := func() error {
		release, err := golock.Lock(ctx, isolate.CargoHome(isolate.RustCache()))
		if err != nil {
			return err
		}
		defer release()
		progressOf(ctx).Phase("build")
		// A headless import builds headless (ADR 0024), the build its preview runs.
		argv := append([]string{"cargo", "build"}, siteBuildOf(ctx).cargoArgs(false)...)
		return runProjectTool(ctx, dir, argv, toolSpec(tpl), log, &out)
	}()
	if err != nil {
		return strings.TrimSpace(out.String()), err
	}
	if !hasVerifyScript(dir) {
		return strings.TrimSpace(out.String()), nil
	}
	if _, lerr := exec.LookPath("bun"); lerr != nil {
		out.WriteString("\npackage.json has a verify script; Bun is not installed, skipped\n")
		return strings.TrimSpace(out.String()), nil
	}
	if err := runProjectTool(ctx, dir, []string{"bun", "install", "--ignore-scripts"}, installSpec(), log, &out); err != nil {
		return strings.TrimSpace(out.String()), err
	}
	err = runProjectTool(ctx, dir, []string{"bun", "run", "verify"}, isolate.Spec{}, log, &out)
	return strings.TrimSpace(out.String()), err
}

// hasVerifyScript reports a package.json with a verify script (a missing package.json is not an error).
func hasVerifyScript(dir string) bool {
	raw, err := os.ReadFile(filepath.Join(dir, "package.json"))
	if err != nil {
		return false
	}
	var pkg struct {
		Scripts map[string]string `json:"scripts"`
	}
	return json.Unmarshal(raw, &pkg) == nil && pkg.Scripts["verify"] != ""
}
