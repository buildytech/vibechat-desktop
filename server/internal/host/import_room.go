package host

import (
	"fmt"
	"net/http"

	"github.com/buildytech/vibechat-desktop/server/internal/isolate"
	"github.com/buildytech/vibechat-desktop/server/internal/rustinstall"
)

// Disk a Cargo project needs before its import is verified (measured on the Laravel Rust sites): the debug build
// of the preview (~1.4 GiB) and the release build of Publish (~1.1 GiB), plus the toolchain (~0.8 GiB) and the
// crates (~0.9 GiB) the first Rust project of a server brings.
const (
	rustRoomMiB      = 3 * 1024
	rustFirstRoomMiB = 5 * 1024
)

var freeMiB = diskFreeMiB

// rustRoom refuses a Cargo import that would fill the disk halfway through its first build.
func rustRoom(dir string) error {
	have, ok := freeMiB(dir)
	if !ok {
		return nil
	}
	need, why := int64(rustRoomMiB), "its debug and release builds"
	if !rustToolchainReady() {
		need, why = rustFirstRoomMiB, "the Rust toolchain, the crates and its debug and release builds (the first Rust project of this server)"
	}
	if have >= need {
		return nil
	}
	return importFail(http.StatusInsufficientStorage, fmt.Sprintf(
		"Not enough disk for a Rust project: it needs about %.1f GiB free for %s, and this server has %.1f GiB free. Free some space or grow the disk, then import again.",
		float64(need)/1024, why, float64(have)/1024))
}

func rustToolchainReady() bool {
	rel, ok := rustinstall.Pinned()
	if !ok {
		return false
	}
	user := isolate.RustUserRoot(isolate.RustCache())
	return rustinstall.Installed(rustinstall.Root(rel, user), rel) == rel.Toolchain
}
