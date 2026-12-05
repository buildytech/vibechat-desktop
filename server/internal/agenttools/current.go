package agenttools

import (
	"os/exec"

	"github.com/buildytech/vibechat-desktop/server/internal/isolate"
	"github.com/buildytech/vibechat-desktop/server/internal/rustinstall"
)

// Current is the agent's toolchain on this server now: the pinned Rust (system install or the server user's), the
// shared caches, the tools cache.
func Current() Toolchain {
	rustCache := isolate.RustCache()
	var roots []string
	ready := false
	if rel, ok := rustinstall.Pinned(); ok && rustCache != "" {
		user := isolate.RustUserRoot(rustCache)
		roots = rustinstall.Roots(user)
		ready = rustinstall.Installed(rustinstall.Root(rel, user), rel) == rel.Toolchain
	} else {
		rustCache = "" // no pinned Rust here: nothing of Rust in the agent's shell
	}
	return Agent(rustCache, roots, ready, isolate.GoCache(), Cache())
}

// HasTool reports a system tool on the server's PATH (make, rg): what the agent's shell finds under /usr/bin.
func HasTool(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}
