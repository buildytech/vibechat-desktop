// Package agenttools is the offline toolchain of the coding agent's shell and of the native dev loops (ADR 0011).
// The agent's shell has no network (the SDK sandbox, or Pi's nested jail), so everything a project's own checks need
// is provisioned by the host, which has network, and shown to the agent read-only:
//
//   - Rust: the pinned toolchain and the shared CARGO_HOME with the crates `cargo fetch` brought in (ADR 0005), cargo
//     offline (CARGO_NET_OFFLINE), and one writable CARGO_TARGET_DIR for the agents (AgentTargetDir), so `cargo check`
//     and `cargo test` are warm across sessions instead of compiling every crate in each new worktree;
//   - the C headers (/usr/include: the SDK sandbox does not open them by itself, and build scripts of bundled C code,
//     ring or SQLite, need them);
//   - make and rg: system packages (the .deb depends on make and recommends ripgrep; the setup wizard and
//     `ensure-rust` install them); for the Cursor agent the bridge's own rg as well (CURSOR_RIPGREP_PATH);
//   - the standalone Tailwind CLI, pinned and SHA-256 checked (TailwindVersion), downloaded into the tools cache when
//     a project with a CSS step (scripts/css.sh) installs, and passed as TAILWIND / TAILWIND_VERSION, which the
//     starters' scripts/css.sh read before they would download one;
//   - ui8px (the starters' 8px class gate): the pinned CLI (ui8px.go) is carried by the host binary, unpacked into the
//     tools cache and checked against its tree digest, and passed as UI8PX; it runs on the shell's `node`;
//   - Go (PocketBase templ at ./cmd/site, or a root main.go as in fastygo/laravel-starter): the pinned
//     toolchain read-only, the module cache read-only with GOPROXY=off and GOFLAGS=-mod=mod, a writable
//     build cache of the agents' own.
//
// Nothing here holds a secret: these are paths and pinned versions.
package agenttools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/buildytech/vibechat-desktop/internal/gopin"
	"github.com/buildytech/vibechat-desktop/server/internal/golock"
	"github.com/buildytech/vibechat-desktop/server/internal/isolate"
)

// TailwindVersion is the standalone Tailwind CLI the host provides (the starters pin the same release in
// scripts/css.sh, with the same checksums).
const TailwindVersion = "4.3.5"

// TailwindAsset is one pinned release asset of the standalone CLI.
type TailwindAsset struct {
	Name   string
	SHA256 string
}

// TailwindAssets are the official assets of TailwindVersion per GOOS/GOARCH (sha256 from the release's sha256sums.txt,
// https://github.com/tailwindlabs/tailwindcss/releases/tag/v4.3.5).
var TailwindAssets = map[string]TailwindAsset{
	"linux/amd64":   {"tailwindcss-linux-x64", "e47695cee3f0d90623a91f3939b08bdee610eb5ad99340adff9d4145b284d6cc"},
	"linux/arm64":   {"tailwindcss-linux-arm64", "ffcd0d21dbd7c605dc12743ff0c0b47debc963c86b399674084c1c8f2c96ecad"},
	"darwin/arm64":  {"tailwindcss-macos-arm64", "f3f4f5d1727e2b693b8f1c9a1492b5dd87008c86ea286bee1589cb458e6235fc"},
	"darwin/amd64":  {"tailwindcss-macos-x64", "a63702686a3ed048b3135d84a73be49ea9d47f880c9b20e54b3ef60934ad8cdf"},
	"windows/amd64": {"tailwindcss-windows-x64.exe", "2803583268c53f4713e89943e211081fddb186c0a4a7d07b5c342c6ae853ec95"},
}

// tailwindMax caps a download (the assets are about 110 MB).
const tailwindMax = 256 << 20

// TailwindURL is where an asset of TailwindVersion is downloaded from (github.com, release assets: both in the egress
// allowlist already).
func TailwindURL(asset string) string {
	return "https://github.com/tailwindlabs/tailwindcss/releases/download/v" + TailwindVersion + "/" + asset
}

// Tailwind is this machine's pinned asset (false on a platform without one).
func Tailwind() (TailwindAsset, bool) {
	a, ok := TailwindAssets[runtime.GOOS+"/"+runtime.GOARCH]
	return a, ok
}

// Cache is the server user's tools cache (VIBECHAT_TOOLS_CACHE, else ~/.cache/vibechat-tools; "" without a home).
func Cache() string {
	if d := os.Getenv("VIBECHAT_TOOLS_CACHE"); d != "" {
		return d
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".cache", "vibechat-tools")
}

// TailwindPath is where the pinned CLI lives in cache (it may not exist yet).
func TailwindPath(cache string) string {
	name := "tailwindcss-" + TailwindVersion
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return filepath.Join(cache, name)
}

// TailwindReady reports whether the pinned CLI is in cache (a file, executable).
func TailwindReady(cache string) bool {
	st, err := os.Stat(TailwindPath(cache))
	return err == nil && st.Mode().IsRegular() && (runtime.GOOS == "windows" || st.Mode().Perm()&0o111 != 0)
}

// EnsureTailwind puts the pinned CLI into cache: nothing when it is there; else download, check size and SHA-256,
// and rename it into place. Concurrent callers wait for each other. It answers the binary's path.
func EnsureTailwind(ctx context.Context, cache string, client *http.Client, log func(string)) (string, error) {
	if cache == "" {
		return "", errors.New("no tools cache (the server user has no home folder)")
	}
	a, ok := Tailwind()
	if !ok {
		return "", fmt.Errorf("no pinned Tailwind CLI for %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	return ensureTailwind(ctx, cache, a, TailwindURL(a.Name), client, log)
}

func ensureTailwind(ctx context.Context, cache string, a TailwindAsset, url string, client *http.Client, log func(string)) (string, error) {
	dst := TailwindPath(cache)
	if TailwindReady(cache) {
		return dst, nil
	}
	if err := os.MkdirAll(cache, 0o755); err != nil {
		return "", err
	}
	release, err := golock.Lock(ctx, filepath.Join(cache, "tailwind.lock.d"))
	if err != nil {
		return "", err
	}
	defer release()
	if TailwindReady(cache) { // another caller finished while we waited
		return dst, nil
	}
	if log == nil {
		log = func(string) {}
	}
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Minute}
	}
	log("tools: downloading Tailwind " + TailwindVersion + " (" + a.Name + ")")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download %s: %s", url, resp.Status)
	}
	f, err := os.CreateTemp(cache, ".tailwind-*")
	if err != nil {
		return "", err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, tailwindMax+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", err
	}
	if n > tailwindMax {
		return "", fmt.Errorf("download %s: larger than %d bytes", url, tailwindMax)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != a.SHA256 {
		return "", fmt.Errorf("download %s: sha256 %s, want %s", url, got, a.SHA256)
	}
	if err := os.Chmod(tmp, 0o755); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, dst); err != nil {
		return "", err
	}
	log("tools: Tailwind " + TailwindVersion + " at " + dst)
	return dst, nil
}

// UI8PXScript is the starters' ui8px gate, run with bash from the project folder.
const UI8PXScript = "scripts/ui8px.sh"

// HasUI8PXStep reports a project with the ui8px gate script.
func HasUI8PXStep(dir string) bool {
	st, err := os.Stat(filepath.Join(dir, UI8PXScript))
	return err == nil && st.Mode().IsRegular()
}

// HasCSSStep reports a project whose CSS is built by its own script (the starters' scripts/css.sh).
func HasCSSStep(dir string) bool {
	st, err := os.Stat(filepath.Join(dir, CSSScript))
	return err == nil && st.Mode().IsRegular()
}

// CSSScript is the project's CSS step, run with bash from the project folder.
const CSSScript = "scripts/css.sh"

// TailwindEnv tells a project's CSS script to use the provided CLI instead of downloading one.
func TailwindEnv(cache string) []string {
	if cache == "" {
		return nil
	}
	return []string{"TAILWIND=" + TailwindPath(cache), "TAILWIND_VERSION=" + TailwindVersion}
}

// AgentTargetDir is the agents' shared CARGO_TARGET_DIR under the Rust cache: writable for the agent's shell, never used
// by the preview (which builds in the project's own target/). One for all projects keeps a small server's disk in
// check; Cargo locks it, so two agents' builds take turns.
func AgentTargetDir(rustCache string) string { return filepath.Join(rustCache, "agent-target") }

// AgentGoBuildCache is the agents' own GOCACHE (writable); the module cache stays read-only.
func AgentGoBuildCache(goCache string) string { return filepath.Join(goCache, "agent-build") }

// Toolchain is what the agent's shell gets on top of the server's environment and its sandbox paths.
type Toolchain struct {
	Env      []string // KEY=VALUE for the agent's shell
	Read     []string // folders and files the shell reads (read-only), existing only
	Write    []string // folders the shell writes (created)
	Tailwind string   // the CLI's path when it is in the cache, else ""
	UI8PX    string   // the ui8px entry file when it is unpacked in the cache, else ""
	Cargo    bool     // the pinned cargo is installed
	Go       bool     // the pinned go is installed
}

// Agent is the toolchain of the agent's shell now: rustRoots are the pinned toolchain roots (rustinstall.Roots) and
// cargoReady says whether the pinned cargo is installed. It creates the writable folders. Safe to call per run (it
// only stats paths and makes folders).
func Agent(rustCache string, rustRoots []string, cargoReady bool, goCache, toolsCache string) Toolchain {
	var t Toolchain
	addRead := func(p string) {
		if p == "" {
			return
		}
		if _, err := os.Stat(p); err == nil {
			t.Read = append(t.Read, p)
		}
	}
	// C headers for build scripts (cc-rs) of bundled C code.
	addRead("/usr/include")
	addRead("/usr/local/include")
	if rustCache != "" {
		for _, r := range rustRoots {
			addRead(r)
		}
		addRead(isolate.CargoHome(rustCache))
		t.Env = append(t.Env, "CARGO_HOME="+isolate.CargoHome(rustCache), "CARGO_NET_OFFLINE=true", "CARGO_TERM_COLOR=never",
			"CARGO_BUILD_JOBS="+strconv.Itoa(isolate.CargoJobs()))
		t.Cargo = cargoReady
		// Set whether or not Rust is installed yet: the bridge keeps the environment it started with, and Rust may
		// arrive with the first Cargo project afterwards.
		target := AgentTargetDir(rustCache)
		if os.MkdirAll(target, 0o755) == nil {
			t.Write = append(t.Write, target)
			t.Env = append(t.Env, "CARGO_TARGET_DIR="+target)
		}
	}
	if toolsCache != "" {
		t.Env = append(t.Env, TailwindEnv(toolsCache)...)
		if TailwindReady(toolsCache) {
			t.Tailwind = TailwindPath(toolsCache)
			addRead(t.Tailwind)
		}
		// ui8px is unpacked from the host binary (no network): cheap and atomic, so a server that never installed a
		// project with the script still has it for the next run.
		if _, err := EnsureUI8PX(context.Background(), toolsCache); err == nil {
			t.UI8PX = UI8PXEntry(toolsCache)
			addRead(UI8PXDir(toolsCache))
			t.Env = append(t.Env, UI8PXEnv(toolsCache)...)
		}
	}
	if st, err := os.Stat(filepath.Join(gopin.Bin, "go")); err == nil && st.Mode().IsRegular() {
		t.Go = true
		addRead(gopin.Root)
		if goCache != "" {
			addRead(filepath.Join(goCache, "mod"))
			build := AgentGoBuildCache(goCache)
			if os.MkdirAll(build, 0o755) == nil {
				t.Write = append(t.Write, build)
			}
			t.Env = append(t.Env, "GOMODCACHE="+filepath.Join(goCache, "mod"), "GOCACHE="+build, "GOPROXY=off",
				"GOFLAGS=-mod=mod", "GOTOOLCHAIN=local", "GOTELEMETRY=off")
		}
	}
	return t
}

// GoPackage is the package a Go project's preview builds, from the project's files (the same rule as godev):
// "./cmd/site" when cmd/site/main.go exists (PocketBase templ), otherwise "." (a root main.go, as in
// fastygo/laravel-starter).
func GoPackage(dir string) string {
	if _, err := os.Stat(filepath.Join(dir, "cmd", "site", "main.go")); err == nil {
		return "./cmd/site"
	}
	return "."
}

// Note is the toolchain part of the agent's host note: what is on PATH, that it is offline, how to run the checks, and
// that the host runs the CSS step itself. cargoProject / goProject / cssStep describe the project. goPkg is GoPackage
// of the project when goProject is set, else unused.
func (t Toolchain) Note(cargoProject, goProject, cssStep bool, hasMake, hasRg bool, goPkg string) string {
	return t.NoteWith(cargoProject, goProject, cssStep, false, hasMake, hasRg, false, goPkg)
}

// NoteWith is Note plus the ui8px gate: ui8Step says the project has scripts/ui8px.sh (the starters' gate) and hasNode
// that the shell resolves `node`, which the CLI runs on.
func (t Toolchain) NoteWith(cargoProject, goProject, cssStep, ui8Step bool, hasMake, hasRg, hasNode bool, goPkg string) string {
	var have []string
	if cargoProject {
		if t.Cargo {
			have = append(have, "cargo, rustc, rustfmt, clippy (offline: the crates of Cargo.lock are prefetched; CARGO_TARGET_DIR is a warm shared build folder)")
		} else {
			have = append(have, "no cargo yet (the host installs Rust with the first build)")
		}
	}
	if goProject {
		if t.Go {
			have = append(have, "go (offline: GOPROXY=off, modules of go.sum prefetched)")
		} else {
			have = append(have, "no go (`sudo vibechat-server ensure-go` on the server)")
		}
	}
	if hasMake {
		have = append(have, "make")
	}
	if hasRg {
		have = append(have, "rg")
	}
	if cssStep {
		if t.Tailwind != "" {
			have = append(have, "Tailwind "+TailwindVersion+" as $TAILWIND (scripts/css.sh uses it, no download)")
		} else {
			have = append(have, "no Tailwind CLI yet (the host downloads it with the next install)")
		}
	}
	if ui8Step {
		switch {
		case t.UI8PX == "":
			have = append(have, "no ui8px CLI (the host could not unpack it)")
		case !hasNode:
			have = append(have, "ui8px "+UI8PXVersion+" is provided but this shell has no node to run it")
		default:
			have = append(have, "ui8px "+UI8PXVersion+" as $UI8PX (`scripts/ui8px.sh` or `make ui8px` uses it, no clone or npm; or `$UI8PX lint <paths>`)")
		}
	}
	if len(have) == 0 {
		return ""
	}
	var b strings.Builder
	// The shell's network is the project's setting (ADR 0015) and has a note of its own (netpolicy.Note); this toolchain
	// works offline either way.
	b.WriteString("[VibeChat host note] Your toolchain works offline and needs no network; do not ask for approvals, " +
		"and do not search the disk for tools. On PATH: " + strings.Join(have, "; ") + ". ")
	switch {
	case cargoProject && hasMake:
		b.WriteString("Run the project's checks yourself: `make check`, `make test`, `make verify` (snapshots: `make snapshots`). ")
	case cargoProject:
		b.WriteString("Run the project's checks yourself: `cargo check`, `cargo test`, `scripts/verify.sh`. ")
	case goProject && goPkg == "./cmd/site":
		b.WriteString("Run the project's checks yourself: `go vet ./...`, `go test ./...`. " +
			"Build with `go build -o site ./cmd/site`. The preview starts `site dev --http 127.0.0.1:<port>` (PocketBase data in `.vibechat/pb_data`). ")
	case goProject && goPkg == ".":
		b.WriteString("Run the project's checks yourself: `go vet ./...`, `go test ./...`. " +
			"This project has `main.go` at the root, not `./cmd/site`. Build with `go build -o site .`. " +
			"Start a local site with `go run . dev --preset <preset> --port <port>` (SQLite in `storage/app`). ")
	case goProject:
		b.WriteString("Run the project's checks yourself: `go vet ./...`, `go test ./...`. ")
	}
	b.WriteString("Never pipe a check through `tail` or `head` without `set -o pipefail`. ")
	if cssStep {
		b.WriteString("After changing classes or styles run `scripts/css.sh` and keep the rebuilt CSS in your change; " +
			"the host also runs this CSS step before every preview build (it shows as a step in .vibechat/build.log). ")
	}
	b.WriteString("\n\n")
	return b.String()
}
