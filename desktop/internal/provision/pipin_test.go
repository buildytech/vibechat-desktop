package provision

import (
	"testing"

	"github.com/buildytech/vibechat-desktop/internal/manifest"
)

// The Edition step downloads on the host the exact Node and Pi pinned in toolchains.manifest.json.
func TestPiPinsMatchManifest(t *testing.T) {
	m := manifest.MustDefault()
	if m.Runtimes.Pi == nil || m.Runtimes.Pi.NodeRuntime == nil {
		t.Fatal("manifest lacks runtimes.pi or nodeRuntime")
	}
	if m.Runtimes.Pi.Tarball != PiURL || m.Runtimes.Pi.NodeRuntime.URL != NodeURL {
		t.Fatalf("manifest %s / %s, provision %s / %s", m.Runtimes.Pi.Tarball, m.Runtimes.Pi.NodeRuntime.URL, PiURL, NodeURL)
	}
}
