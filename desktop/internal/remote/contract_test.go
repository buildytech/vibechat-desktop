package remote_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/buildytech/vibechat-desktop/desktop/internal/provision"
	"github.com/buildytech/vibechat-desktop/desktop/internal/remote"
	"github.com/buildytech/vibechat-desktop/internal/manifest"
)

// TestDesktopRoutesMatchFactoryContract verifies that the thin desktop client exposes
// all local /v1/desktop/* routes, uses the /v1 FactorY API prefix, and aligns its
// provisioner egress allowlist with toolchains.manifest.json.
func TestDesktopRoutesMatchFactoryContract(t *testing.T) {
	if remote.APIPrefix != "/v1" {
		t.Fatalf("APIPrefix = %q, want /v1", remote.APIPrefix)
	}
	if remote.GatewayKeyEnv != "FACTORY_GW_KEY" {
		t.Fatalf("GatewayKeyEnv = %q, want FACTORY_GW_KEY", remote.GatewayKeyEnv)
	}
	m, err := remote.New(remote.Options{DataDir: t.TempDir(), Creds: &remote.MemCreds{}, Prefix: remote.APIPrefix})
	if err != nil {
		t.Fatal(err)
	}
	paths := []string{
		m.DesktopPath(),
		m.ProvisionPath(),
		m.ArchivePath(),
		m.ReportPath(),
		m.AdminKeyPath(),
		m.AdminKeyCheckPath(),
		m.AdminKeyExportPath(),
		m.UpdatePath(),
		m.CapabilitiesPath(),
		m.ServersPath(),
		m.ServerModePath(),
		m.EditionPath(),
		m.EditionParsePath(),
		m.EgressPath(),
		m.DomainPath(),
	}
	for _, p := range paths {
		if !strings.HasPrefix(p, "/v1/desktop/") {
			t.Errorf("desktop route %q does not start with /v1/desktop/", p)
		}
	}
	man := manifest.MustDefault()
	for _, d := range man.EgressDomains() {
		if !slices.Contains(provision.DefaultDomains, d) {
			t.Errorf("provision.DefaultDomains lacks manifest egress domain %q", d)
		}
	}
	if len(provision.Steps) == 0 || len(provision.EditionSteps) == 0 || len(provision.DomainSteps) == 0 {
		t.Fatalf("provision steps must not be empty")
	}
	raw, err := json.Marshal(m.Connection())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"mode":"local"`) {
		t.Errorf("unexpected initial connection json: %s", raw)
	}
}
