package provision

import (
	"strings"
	"testing"

	"github.com/buildytech/vibechat-desktop/internal/manifest"
)

// TestGoIsProvisioned checks that the egress allowlist has Go's hosts from toolchains.manifest.json
// and that the server step installs the pinned toolchain (checked by SHA-256 before the package installs).
func TestGoIsProvisioned(t *testing.T) {
	m := manifest.MustDefault()
	goArt, ok := m.GoArtifact("linux", "amd64")
	if !ok {
		t.Fatal("manifest lacks linux-amd64 Go artifact")
	}
	have := map[string]bool{}
	for _, d := range DefaultDomains {
		have[d] = true
	}
	for _, d := range m.Toolchains.Go.EgressDomains {
		if !have[d] {
			t.Fatalf("DefaultDomains lacks %s", d)
		}
	}
	if GoVersion != m.Toolchains.Go.Version || GoURL != goArt.URL || GoSHA256 != goArt.SHA256 || GoDir != m.Toolchains.Go.InstallDir {
		t.Fatal("the provision Go pin differs from toolchains.manifest.json")
	}
	w := &wizard{}
	v := w.serverVars()
	if v["GO_SHA"] != goArt.SHA256 || v["GO_URL"] != goArt.URL || v["GO_VERSION"] != m.Toolchains.Go.Version || v["GO_DIR"] != m.Toolchains.Go.InstallDir {
		t.Fatalf("server vars %v", v)
	}
	if !strings.Contains(serverApply, `sha256sum -c --strict --quiet - || { echo "Go does not match`) {
		t.Fatal("Go is not checked by its SHA-256")
	}
	if strings.Index(serverApply, `go.tgz" "$C/root/go.tgz"`) > strings.Index(serverApply, `factory-server.deb"`) {
		t.Fatal("Go must be in place before the package installs")
	}
	if !strings.Contains(serverCheck, `"$GO_DIR/go/bin/go" env GOVERSION`) {
		t.Fatal("the server check does not look at Go")
	}
}
