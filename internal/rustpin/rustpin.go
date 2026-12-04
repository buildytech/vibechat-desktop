// Package rustpin is the Rust toolchain VibeChat runs Cargo projects with (the cargo runner): one pinned stable
// release, installed with a pinned rustup-init (minimal profile plus rustfmt and clippy) the first time a Rust
// project needs it (`vibechat-server ensure-rust` does the same ahead of time). Bump Toolchain together with the
// rustup pins (https://static.rust-lang.org/rustup/archive/<version>/<triple>/rustup-init.sha256). ADR 0005.
package rustpin

import "runtime"

const (
	// Toolchain is the Rust release (a project's rust-version above it is refused; rust-toolchain.toml is not
	// followed: the host runs the toolchain's own cargo and rustc, never rustup's proxies).
	Toolchain = "1.100.1"
	// Rustup is the rustup-init release that installs it.
	Rustup = "1.29.3"
	// Profile and Components of the install: the compiler, cargo and the standard library, plus the two tools a
	// project's checks use (cargo fmt --check, cargo clippy).
	Profile = "minimal"
	// Dir is the system install (root: `sudo vibechat-server ensure-rust`), outside the data folder like Go.
	Dir = "/opt/vibechat/rust"
)

// Components are added to the minimal profile.
var Components = []string{"rustfmt", "clippy"}

// RustupInit is one pinned rustup-init binary.
type RustupInit struct {
	Triple string
	URL    string
	SHA256 string
	Size   int64
}

// Inits are the pinned rustup-init binaries per GOARCH (Linux; the server runs on Debian).
var Inits = map[string]RustupInit{
	"amd64": {
		Triple: "x86_64-unknown-linux-gnu",
		URL:    "https://static.rust-lang.org/rustup/archive/" + Rustup + "/x86_64-unknown-linux-gnu/rustup-init",
		SHA256: "b1c8cb14e30889e7e2999e6b69e62d9e9b9ffc0f4df8180564d306d9680e6c55",
		Size:   21347088,
	},
	"arm64": {
		Triple: "aarch64-unknown-linux-gnu",
		URL:    "https://static.rust-lang.org/rustup/archive/" + Rustup + "/aarch64-unknown-linux-gnu/rustup-init",
		SHA256: "9f608c142e0e38a78957d0661ba1dfaf0b6fb37184cfaa4b9a0aa57af6184282",
		Size:   20172120,
	},
}

// Init answers the rustup-init of this machine (false when the architecture has none pinned).
func Init() (RustupInit, bool) {
	if runtime.GOOS != "linux" {
		return RustupInit{}, false
	}
	i, ok := Inits[runtime.GOARCH]
	return i, ok
}

// ToolchainName is the toolchain folder under RUSTUP_HOME/toolchains for triple.
func ToolchainName(triple string) string { return Toolchain + "-" + triple }

// Domains are the hosts a Rust project needs through the server egress allowlist: the toolchain (rustup-init and
// the dist server), the crates.io sparse index, the crate downloads and the crates.io API (cargo's config probe).
var Domains = []string{"static.rust-lang.org", "index.crates.io", "static.crates.io", "crates.io"}
