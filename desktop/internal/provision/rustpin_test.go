package provision

import (
	"slices"
	"strings"
	"testing"

	"github.com/buildytech/vibechat-desktop/internal/rustpin"
)

// Cargo projects (ADR 0005) need the Rust hosts on the allowlist and a C compiler in the container (bundled SQLite
// and other build scripts).
func TestRustEgressAndCompiler(t *testing.T) {
	for _, d := range rustpin.Domains {
		if !slices.Contains(DefaultDomains, d) {
			t.Errorf("DefaultDomains lacks %s (internal/rustpin.Domains)", d)
		}
	}
	if !strings.Contains(serverApply, "bubblewrap gcc libc6-dev") {
		t.Error("the server step does not install gcc and libc6-dev")
	}
}
