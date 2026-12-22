package manifest

import (
	"slices"
	"testing"
)

func TestDefaultEmbed(t *testing.T) {
	m, err := DefaultEmbed()
	if err != nil {
		t.Fatalf("DefaultEmbed: %v", err)
	}
	if m.SchemaVersion != 1 {
		t.Fatalf("schemaVersion = %d, want 1", m.SchemaVersion)
	}
	if m.Toolchains.Go.InstallDir != "/opt/factory" {
		t.Fatalf("go installDir = %q, want /opt/factory", m.Toolchains.Go.InstallDir)
	}
	goArt, ok := m.GoArtifact("linux", "amd64")
	if !ok || goArt.URL == "" || len(goArt.SHA256) != 64 {
		t.Fatalf("unexpected go linux-amd64 artifact: %+v (ok=%v)", goArt, ok)
	}
	rustInit, ok := m.RustInit("linux", "amd64")
	if !ok || rustInit.URL == "" || len(rustInit.SHA256) != 64 {
		t.Fatalf("unexpected rust linux-amd64 init: %+v (ok=%v)", rustInit, ok)
	}
	bunArt, ok := m.BunArtifact("linux-x64")
	if !ok || bunArt.Version == "" || len(bunArt.SHA256) != 64 {
		t.Fatalf("unexpected bun linux-x64 artifact: %+v (ok=%v)", bunArt, ok)
	}
	if m.Runtimes.Pi == nil || m.Runtimes.Pi.Tarball == "" || m.Runtimes.Pi.NodeRuntime == nil || m.Runtimes.Pi.NodeRuntime.URL == "" {
		t.Fatalf("unexpected pi runtime: %+v", m.Runtimes.Pi)
	}
	domains := m.EgressDomains()
	for _, want := range []string{"proxy.golang.org", "crates.io", "registry.npmjs.org", "nodejs.org", "github.com"} {
		if !slices.Contains(domains, want) {
			t.Errorf("EgressDomains missing %q", want)
		}
	}
}
