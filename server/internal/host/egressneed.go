package host

import (
	"net/http"

	"github.com/buildytech/vibechat-desktop/server/internal/gitacct"
)

// EgressNeed is the generic "these hosts are blocked by the container's egress allowlist" detail of an error answer
// (ADR 0026): hosts in the allowlist format (name, or name:port when not 443) and why they are needed. The Studio
// offers "Allow <hosts> in egress"; the desktop app applies it on the host as root after a native confirmation.
type EgressNeed struct {
	Hosts  []string `json:"hosts"`
	Reason string   `json:"reason"`
}

// writeProviderError answers a failed call to a git provider. When the failure looks like the egress ACL (connection
// refused, timeout), the answer carries code "egress_blocked" and the provider's hosts, so the UI can offer to allow
// them instead of showing a raw "connection refused".
func writeProviderError(w http.ResponseWriter, status int, msg string, prov *gitacct.Provider, err error) {
	out := map[string]any{"error": msg}
	if prov != nil && gitacct.EgressBlocked(err) {
		out["code"] = "egress_blocked"
		out["egress"] = EgressNeed{Hosts: prov.EgressHosts(), Reason: "git:" + prov.Kind}
	}
	WriteJSON(w, status, out)
}

// addEgressNeed marks a 200 answer (a token check that failed) with the egress detail when the check hit the ACL.
func addEgressNeed(out map[string]any, prov *gitacct.Provider, err error) {
	if prov != nil && gitacct.EgressBlocked(err) {
		out["code"] = "egress_blocked"
		out["egress"] = EgressNeed{Hosts: prov.EgressHosts(), Reason: "git:" + prov.Kind}
	}
}
