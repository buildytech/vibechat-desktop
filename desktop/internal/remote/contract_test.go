package remote_test

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/buildytech/vibechat-desktop/desktop/internal/provision"
	"github.com/buildytech/vibechat-desktop/desktop/internal/remote"
	"github.com/buildytech/vibechat-desktop/protocol"
)

func jsonFields(v any) []string {
	var out []string
	ty := reflect.TypeOf(v)
	for i := range ty.NumField() {
		out = append(out, strings.Split(ty.Field(i).Tag.Get("json"), ",")[0])
	}
	return out
}

// TestDesktopRoutesMatchTheContract: the pinned seam's desktop routes are what remote answers, and the JSON fields
// of Connection, Provision, ProvisionInput and the wizard's steps are the contract's.
func TestDesktopRoutesMatchTheContract(t *testing.T) {
	s, err := protocol.Pinned()
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Desktop) != 23 || s.TunnelUser != "vibechat-tunnel" {
		t.Fatalf("desktop %v, tunnel user %q", s.Desktop, s.TunnelUser)
	}
	m, err := remote.New(remote.Options{DataDir: t.TempDir(), Creds: &remote.MemCreds{}, Prefix: s.Prefix})
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, r := range s.Desktop {
		known := []string{m.DesktopPath(), m.ProvisionPath(), m.ArchivePath(), m.ReportPath(), m.AdminKeyPath(), m.AdminKeyCheckPath(), m.AdminKeyExportPath(), m.UpdatePath(), m.CapabilitiesPath(), m.ServersPath(), m.ServerModePath(), m.EditionPath(), m.EditionParsePath(), m.EgressPath(), m.DomainPath()}
		if p := s.Prefix + r.Path; !slices.Contains(known, p) {
			t.Errorf("%s: remote answers %v", r.Key(), known)
		}
		keys = append(keys, r.Key())
	}
	slices.Sort(keys)
	want := []string{"DELETE /desktop/connection", "GET /desktop/admin-key", "GET /desktop/capabilities", "GET /desktop/connection", "GET /desktop/domain", "GET /desktop/edition", "GET /desktop/egress", "GET /desktop/provision",
		"GET /desktop/servers", "GET /desktop/update", "POST /desktop/admin-key", "POST /desktop/admin-key/check", "POST /desktop/admin-key/export", "POST /desktop/archive",
		"POST /desktop/domain", "POST /desktop/edition", "POST /desktop/edition/parse", "POST /desktop/egress", "POST /desktop/provision", "POST /desktop/report", "POST /desktop/update", "PUT /desktop/connection", "PUT /desktop/servers/mode"}
	if !reflect.DeepEqual(keys, want) {
		t.Errorf("routes %v", keys)
	}
	if !reflect.DeepEqual(jsonFields(remote.Provision{}), s.DesktopProvision) {
		t.Errorf("remote.Provision fields %v, contract %v", jsonFields(remote.Provision{}), s.DesktopProvision)
	}
	if !reflect.DeepEqual(jsonFields(remote.ProvisionInput{}), s.DesktopProvisionInput) {
		t.Errorf("remote.ProvisionInput fields %v, contract %v", jsonFields(remote.ProvisionInput{}), s.DesktopProvisionInput)
	}
	if !reflect.DeepEqual(provision.Steps, s.ProvisionSteps) {
		t.Errorf("provision.Steps %v, contract %v", provision.Steps, s.ProvisionSteps)
	}
	if !reflect.DeepEqual(provision.Substeps, s.ProvisionSubsteps) {
		t.Errorf("provision.Substeps %v, contract %v", provision.Substeps, s.ProvisionSubsteps)
	}
	if !reflect.DeepEqual(jsonFields(remote.Archive{}), s.DesktopArchive) || !reflect.DeepEqual(jsonFields(remote.ArchiveInput{}), s.DesktopArchiveInput) {
		t.Errorf("remote.Archive %v / ArchiveInput %v, contract %v / %v", jsonFields(remote.Archive{}), jsonFields(remote.ArchiveInput{}), s.DesktopArchive, s.DesktopArchiveInput)
	}
	if !reflect.DeepEqual(jsonFields(remote.AdminKey{}), s.DesktopAdminKey) || !reflect.DeepEqual(jsonFields(remote.AdminKeyExport{}), s.DesktopAdminKeyExport) {
		t.Errorf("remote.AdminKey %v / AdminKeyExport %v, contract %v / %v", jsonFields(remote.AdminKey{}), jsonFields(remote.AdminKeyExport{}), s.DesktopAdminKey, s.DesktopAdminKeyExport)
	}
	if !reflect.DeepEqual(jsonFields(remote.EditionApply{}), s.DesktopEditionApply) || !reflect.DeepEqual(jsonFields(remote.EditionInfo{}), s.DesktopEditionInfo) ||
		!reflect.DeepEqual(jsonFields(remote.EditionInput{}), s.DesktopEditionInput) {
		t.Errorf("remote.EditionApply %v / EditionInfo %v / EditionInput %v, contract %v / %v / %v", jsonFields(remote.EditionApply{}), jsonFields(remote.EditionInfo{}),
			jsonFields(remote.EditionInput{}), s.DesktopEditionApply, s.DesktopEditionInfo, s.DesktopEditionInput)
	}
	if !reflect.DeepEqual(provision.EditionSteps, s.EditionSteps) {
		t.Errorf("provision.EditionSteps %v, contract %v", provision.EditionSteps, s.EditionSteps)
	}
	if !reflect.DeepEqual(jsonFields(remote.DomainApply{}), s.DesktopDomainApply) || !reflect.DeepEqual(jsonFields(remote.DomainInput{}), s.DesktopDomainInput) {
		t.Errorf("remote.DomainApply %v / DomainInput %v, contract %v / %v", jsonFields(remote.DomainApply{}), jsonFields(remote.DomainInput{}), s.DesktopDomainApply, s.DesktopDomainInput)
	}
	if !reflect.DeepEqual(provision.DomainSteps, s.DomainSteps) {
		t.Errorf("provision.DomainSteps %v, contract %v", provision.DomainSteps, s.DomainSteps)
	}
	if !reflect.DeepEqual(jsonFields(remote.Update{}), s.DesktopUpdate) {
		t.Errorf("remote.Update fields %v, contract %v", jsonFields(remote.Update{}), s.DesktopUpdate)
	}
	if !reflect.DeepEqual(jsonFields(remote.Capabilities{}), s.DesktopCapabilities) || !reflect.DeepEqual(jsonFields(remote.Servers{}), s.DesktopServers) ||
		!reflect.DeepEqual(jsonFields(remote.ServerEntry{}), s.DesktopServer) || !reflect.DeepEqual(jsonFields(remote.ServerModeInput{}), s.DesktopServerModeInput) {
		t.Errorf("remote.Capabilities %v / Servers %v / ServerEntry %v / ServerModeInput %v, contract %v / %v / %v / %v",
			jsonFields(remote.Capabilities{}), jsonFields(remote.Servers{}), jsonFields(remote.ServerEntry{}), jsonFields(remote.ServerModeInput{}),
			s.DesktopCapabilities, s.DesktopServers, s.DesktopServer, s.DesktopServerModeInput)
	}
	if fields := jsonFields(remote.Connection{}); !reflect.DeepEqual(fields, s.DesktopConnection) {
		t.Errorf("remote.Connection fields %v, contract %v", fields, s.DesktopConnection)
	}
	raw, _ := json.Marshal(m.Connection())
	if !strings.Contains(string(raw), `"mode":"local"`) {
		t.Errorf("%s", raw)
	}
}
