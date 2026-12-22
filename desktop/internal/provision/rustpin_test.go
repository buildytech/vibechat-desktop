package provision

import (
	"slices"
	"strings"
	"testing"

	"github.com/buildytech/vibechat-desktop/internal/manifest"
)

// Cargo projects need the Rust hosts from toolchains.manifest.json on the allowlist
// and a C compiler in the container (bundled SQLite and other build scripts).
func TestRustEgressAndCompiler(t *testing.T) {
	m := manifest.MustDefault()
	for _, d := range m.Toolchains.Rust.EgressDomains {
		if !slices.Contains(DefaultDomains, d) {
			t.Errorf("DefaultDomains lacks %s (toolchains.manifest.json)", d)
		}
	}
	if !strings.Contains(serverApply, "bubblewrap gcc libc6-dev") {
		t.Error("the server step does not install gcc and libc6-dev")
	}
}
