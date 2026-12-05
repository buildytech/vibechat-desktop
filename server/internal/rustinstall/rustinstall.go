// Package rustinstall installs the pinned Rust toolchain (internal/rustpin) for Cargo projects: lazily, the first time
// a Rust project needs it, into the server user's Rust cache (no root), or ahead of time with
// `vibechat-server ensure-rust` (root: into /opt/vibechat/rust, plus the C compiler rustc links with). rustup-init is
// pinned by size and SHA-256; it installs the minimal profile with rustfmt and clippy into a staging folder that is
// checked (the toolchain's rustc reports the pinned version) and swapped in. ADR 0005.
package rustinstall

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/buildytech/vibechat-desktop/internal/rustpin"
	"github.com/buildytech/vibechat-desktop/server/internal/golock"
	"github.com/buildytech/vibechat-desktop/server/internal/isolate"
	"github.com/buildytech/vibechat-desktop/server/internal/procgroup"
)

// Release is what Ensure installs (rustpin by default; tests replace it).
type Release struct {
	Toolchain  string
	Triple     string
	Init       string // rustup-init URL
	SHA256     string
	Size       int64
	Profile    string
	Components []string
}

// Pinned is this build's release for this machine (false on a platform without a pinned rustup-init).
func Pinned() (Release, bool) {
	i, ok := rustpin.Init()
	if !ok {
		return Release{}, false
	}
	return Release{Toolchain: rustpin.Toolchain, Triple: i.Triple, Init: i.URL, SHA256: i.SHA256, Size: i.Size,
		Profile: rustpin.Profile, Components: rustpin.Components}, true
}

// Bin is the bin folder of rel's toolchain under root (a rustup home): cargo, rustc, rustfmt, cargo-clippy.
func Bin(root string, rel Release) string {
	return filepath.Join(root, "toolchains", rel.Toolchain+"-"+rel.Triple, "bin")
}

// Installed answers the version rustc under root reports ("" when the toolchain is missing or incomplete).
func Installed(root string, rel Release) string {
	bin := Bin(root, rel)
	for _, tool := range append([]string{"cargo"}, toolsOf(rel)...) {
		if st, err := os.Stat(filepath.Join(bin, tool)); err != nil || st.IsDir() {
			return ""
		}
	}
	cmd := procgroup.Command(filepath.Join(bin, "rustc"), "--version")
	cmd.Env = isolate.CleanEnv(os.Environ())
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	// "rustc 1.100.1 (20ddd0171 2026-11-25)"
	f := strings.Fields(string(out))
	if len(f) < 2 || f[0] != "rustc" {
		return ""
	}
	return f[1]
}

func toolsOf(rel Release) []string {
	var out []string
	for _, c := range rel.Components {
		switch c {
		case "rustfmt":
			out = append(out, "rustfmt")
		case "clippy":
			out = append(out, "cargo-clippy")
		}
	}
	return out
}

// Roots are where a toolchain may live, in PATH order: the system install (ensure-rust as root), then the server
// user's own (installed on first use).
func Roots(userRoot string) []string { return []string{rustpin.Dir, userRoot} }

// Root answers the toolchain root to use: the system install when it is the pinned one, else the user's (which may
// not exist yet: Ensure installs it there).
func Root(rel Release, userRoot string) string {
	if Installed(rustpin.Dir, rel) == rel.Toolchain {
		return rustpin.Dir
	}
	return userRoot
}

// Ensure makes root a rustup home with rel's toolchain: nothing when it already is; else download rustup-init,
// check it, install into a staging folder beside root and swap it in. Concurrent calls (two projects, the host and a
// CLI) wait for each other. It reports what it did; log gets progress lines.
func Ensure(ctx context.Context, root string, rel Release, client *http.Client, log func(string)) (string, error) {
	if v := Installed(root, rel); v == rel.Toolchain {
		return "Rust " + v + " is installed at " + root, nil
	}
	parent := filepath.Dir(root)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return "", err
	}
	release, err := golock.Lock(ctx, root+".lock.d")
	if err != nil {
		return "", err
	}
	defer release()
	if v := Installed(root, rel); v == rel.Toolchain { // another caller finished while we waited
		return "Rust " + v + " is installed at " + root, nil
	}
	if log == nil {
		log = func(string) {}
	}
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Minute}
	}
	stage, err := os.MkdirTemp(parent, ".rust-new-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(stage)
	init := filepath.Join(stage, "rustup-init")
	log("rust: downloading rustup-init " + rel.Init)
	if err := download(ctx, client, rel, init); err != nil {
		return "", err
	}
	home := filepath.Join(stage, "rustup")
	args := []string{"-y", "--no-modify-path", "--no-update-default-toolchain", "--profile", rel.Profile, "--default-toolchain", rel.Toolchain}
	for _, c := range rel.Components {
		args = append(args, "--component", c)
	}
	log("rust: installing Rust " + rel.Toolchain + " (" + rel.Profile + " + " + strings.Join(rel.Components, ", ") + ")")
	cmd := procgroup.CommandContext(ctx, init, args...)
	cmd.Dir = stage
	cmd.Env = isolate.CleanEnv(os.Environ(), "RUSTUP_HOME="+home, "CARGO_HOME="+filepath.Join(stage, "cargo"),
		"HOME="+stage, "RUSTUP_INIT_SKIP_PATH_CHECK=yes", "NO_COLOR=1")
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("rustup-init: %v: %s", err, tail(out.String(), 1200))
	}
	if v := Installed(home, rel); v != rel.Toolchain {
		return "", fmt.Errorf("the installed toolchain reports %q, want %s: %s", v, rel.Toolchain, tail(out.String(), 600))
	}
	if err := os.Chmod(home, 0o755); err != nil {
		return "", err
	}
	old := root + ".old"
	_ = os.RemoveAll(old)
	if _, err := os.Stat(root); err == nil {
		if err := os.Rename(root, old); err != nil {
			return "", err
		}
	}
	if err := os.Rename(home, root); err != nil {
		_ = os.Rename(old, root)
		return "", err
	}
	_ = os.RemoveAll(old)
	return "Installed Rust " + rel.Toolchain + " at " + root, nil
}

func download(ctx context.Context, client *http.Client, rel Release, dst string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rel.Init, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download %s: %s", rel.Init, resp.Status)
	}
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o700)
	if err != nil {
		return err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, rel.Size+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if n != rel.Size {
		return fmt.Errorf("download %s: %d bytes, want %d", rel.Init, n, rel.Size)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != rel.SHA256 {
		return fmt.Errorf("download %s: sha256 %s, want %s", rel.Init, got, rel.SHA256)
	}
	return nil
}

// CC answers the C compiler rustc links with ("cc" on PATH), or an error that says how to get it.
func CC(look func(string) (string, error)) (string, error) {
	if look == nil {
		look = exec.LookPath
	}
	p, err := look("cc")
	if err != nil {
		return "", errors.New("Rust projects need a C compiler and linker (cc) on the server: run `sudo vibechat-server ensure-rust` (installs gcc and libc6-dev) or `sudo apt-get install gcc libc6-dev`")
	}
	return p, nil
}

// InstallCC installs gcc and libc6-dev with apt-get when cc is missing (root only: `ensure-rust`).
func InstallCC(ctx context.Context, out io.Writer) error {
	if _, err := CC(nil); err == nil {
		return nil
	}
	if os.Geteuid() != 0 {
		_, err := CC(nil)
		return err
	}
	if err := aptInstall(ctx, out, "gcc", "libc6-dev"); err != nil {
		return err
	}
	_, err := CC(nil)
	return err
}

// AgentPackages are the Debian packages of the agent's offline shell besides the compiler (ADR 0011), by the command
// they bring: make (the starters' `make check`, `make verify`) and ripgrep (rg).
var AgentPackages = map[string]string{"make": "make", "rg": "ripgrep"}

// MissingAgentTools are the commands of AgentPackages that are not on PATH, in a stable order.
func MissingAgentTools(look func(string) (string, error)) []string {
	if look == nil {
		look = exec.LookPath
	}
	var out []string
	for _, tool := range []string{"make", "rg"} {
		if _, err := look(tool); err != nil {
			out = append(out, tool)
		}
	}
	return out
}

// InstallAgentTools installs the missing AgentPackages with apt-get (root only: `ensure-rust`). Not from a package's
// maintainer script (dpkg holds the apt lock there): it says so instead.
func InstallAgentTools(ctx context.Context, out io.Writer) error {
	missing := MissingAgentTools(nil)
	if len(missing) == 0 {
		return nil
	}
	var pkgs []string
	for _, t := range missing {
		pkgs = append(pkgs, AgentPackages[t])
	}
	if os.Geteuid() != 0 || os.Getenv("DPKG_MAINTSCRIPT_NAME") != "" {
		return fmt.Errorf("the agent's shell lacks %s: run `sudo vibechat-server ensure-rust` or `sudo apt-get install %s`",
			strings.Join(missing, ", "), strings.Join(pkgs, " "))
	}
	return aptInstall(ctx, out, pkgs...)
}

func aptInstall(ctx context.Context, out io.Writer, pkgs ...string) error {
	for _, argv := range [][]string{{"apt-get", "update", "-qq"}, append([]string{"apt-get", "install", "-y", "-qq", "--no-install-recommends"}, pkgs...)} {
		cmd := procgroup.CommandContext(ctx, argv[0], argv[1:]...)
		cmd.Env = append(os.Environ(), "DEBIAN_FRONTEND=noninteractive")
		cmd.Stdout, cmd.Stderr = out, out
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("%s: %v", strings.Join(argv, " "), err)
		}
	}
	return nil
}

func tail(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		return "…" + s[len(s)-n:]
	}
	return s
}

// AgentEnv is what the coding agent's shell needs to run cargo on a Rust project (cargo build, check, test, fmt,
// clippy): the shared CARGO_HOME (read-only for the agent; the host fetched the crates) and offline mode (the
// agent has no network). The toolchain's bin folders are on the server's PATH (ServerPath).
func AgentEnv(cache string) []string {
	return []string{"CARGO_HOME=" + isolate.CargoHome(cache), "CARGO_NET_OFFLINE=true", "CARGO_TERM_COLOR=never"}
}

// AgentReadPaths are the folders the agent's shell reads for cargo: the toolchain roots and CARGO_HOME that exist.
func AgentReadPaths(cache string) []string {
	var out []string
	for _, p := range append(Roots(isolate.RustUserRoot(cache)), isolate.CargoHome(cache)) {
		if st, err := os.Stat(p); err == nil && st.IsDir() {
			out = append(out, p)
		}
	}
	return out
}

// ServerPath is path with the toolchain bin folders in front (the system install first), so the agent's shell and
// every tool run find the pinned cargo and rustc whether or not they exist yet (installed on first use).
func ServerPath(cache, path string) string {
	rel, ok := Pinned()
	if !ok || cache == "" {
		return path
	}
	var bins []string
	for _, r := range Roots(isolate.RustUserRoot(cache)) {
		bins = append(bins, Bin(r, rel))
	}
	for _, p := range filepath.SplitList(path) {
		if p != bins[0] && p != bins[1] {
			bins = append(bins, p)
		}
	}
	return strings.Join(bins, string(os.PathListSeparator))
}
