package sandbox

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/buildytech/vibechat-desktop/server/internal/netpolicy"
)

func policy(mode netpolicy.Mode, hosts ...string) netpolicy.Policy {
	p := netpolicy.Default()
	p.Mode, p.Hosts = mode, hosts
	return p
}

func TestWorkspaceNetworkFileIsAcceptedAndRead(t *testing.T) {
	for _, tc := range []struct {
		p    netpolicy.Policy
		mode netpolicy.Mode
	}{{policy(netpolicy.Closed), netpolicy.Closed}, {policy(netpolicy.Allowlist, "registry.npmjs.org"), netpolicy.Allowlist}, {policy(netpolicy.Open), netpolicy.Open}} {
		ws := t.TempDir()
		if err := WriteWorkspaceNetwork(ws, tc.p); err != nil {
			t.Fatal(err)
		}
		if err := CheckWorkspace(ws); err != nil {
			t.Fatalf("%s: the host's own file refused: %v", tc.mode, err)
		}
		if got := WorkspaceMode(ws); got != tc.mode {
			t.Fatalf("mode %s, want %s", got, tc.mode)
		}
	}
}

func TestWorkspaceNetworkFileTamperedIsRefused(t *testing.T) {
	ws := t.TempDir()
	if err := WriteWorkspaceNetwork(ws, policy(netpolicy.Closed)); err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(ws, ".cursor", "sandbox.json")
	raw, _ := os.ReadFile(f)
	// an extra field (a read path) next to the network policy
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	m["additionalReadPaths"] = []string{"/"}
	raw, _ = json.Marshal(m)
	_ = os.WriteFile(f, raw, 0o644)
	if err := CheckWorkspace(ws); err == nil {
		t.Fatal("tampered sandbox.json accepted")
	}
	if WorkspaceMode(ws) != netpolicy.Closed {
		t.Fatal("tampered file must read as closed")
	}
	// the mode says open but the policy denies: not the host's
	_ = os.WriteFile(f, []byte(`{"$vibechat":"`+netpolicy.RepoSandboxMarker+`","$mode":"open","networkPolicy":{"version":1,"default":"deny"}}`), 0o644)
	if err := CheckWorkspace(ws); err == nil {
		t.Fatal("inconsistent file accepted")
	}
}

func TestWorkspaceNetworkRefusesSymlink(t *testing.T) {
	ws := t.TempDir()
	_ = os.MkdirAll(filepath.Join(ws, ".cursor"), 0o755)
	if err := os.Symlink("/etc/passwd", filepath.Join(ws, ".cursor", "sandbox.json")); err != nil {
		t.Skip(err)
	}
	if err := WriteWorkspaceNetwork(ws, policy(netpolicy.Open)); err == nil {
		t.Fatal("wrote through a symlink")
	}
}

func TestHookNetworkCommandsFollowTheWorkspaceMode(t *testing.T) {
	in := func(cmd string) HookInput {
		raw, _ := json.Marshal(map[string]any{"command": cmd})
		return HookInput{ToolName: "Shell", ToolInput: raw}
	}
	ws := t.TempDir()
	// no file: closed
	d := Decide("preToolUse", in("curl -sI https://registry.npmjs.org"), ws)
	if d.Permission != "deny" || !strings.Contains(d.AgentMessage, netpolicy.InstallScript) {
		t.Fatalf("closed: %+v", d)
	}
	for _, mode := range []netpolicy.Mode{netpolicy.Allowlist, netpolicy.Open} {
		if err := WriteWorkspaceNetwork(ws, policy(mode, "registry.npmjs.org")); err != nil {
			t.Fatal(err)
		}
		if d := Decide("preToolUse", in("curl -sI https://registry.npmjs.org"), ws); d.Permission != "allow" {
			t.Fatalf("%s: %+v", mode, d)
		}
		// the agent's own config stays read-only whatever the network
		if d := Decide("preToolUse", in("echo x > .cursor/sandbox.json"), ws); d.Permission != "deny" {
			t.Fatalf("%s: config write allowed: %+v", mode, d)
		}
	}
	if err := WriteWorkspaceNetwork(ws, policy(netpolicy.Closed)); err != nil {
		t.Fatal(err)
	}
	if d := Decide("preToolUse", in("wget https://example.com"), ws); d.Permission != "deny" {
		t.Fatalf("closed again: %+v", d)
	}
}

func TestShellPolicyCarriesTheWorkspaceNetwork(t *testing.T) {
	home, ws := t.TempDir(), t.TempDir()
	get := func() map[string]any {
		raw, err := ShellPolicy(home, ws, SandboxJSON(nil), "", "")
		if err != nil {
			t.Fatal(err)
		}
		var v map[string]any
		_ = json.Unmarshal(raw, &v)
		return v
	}
	v := get()
	if v["sandbox"].(map[string]any)["networkAccess"] != false || v["networkPolicy"] != nil {
		t.Fatalf("no file: %v", v)
	}
	_ = WriteWorkspaceNetwork(ws, policy(netpolicy.Allowlist, "registry.npmjs.org"))
	v = get()
	np, _ := v["networkPolicy"].(map[string]any)
	if v["sandbox"].(map[string]any)["networkAccess"] != true || np["default"] != "deny" || np["allow"].([]any)[0] != "registry.npmjs.org" {
		t.Fatalf("allowlist: %v", v)
	}
	_ = WriteWorkspaceNetwork(ws, policy(netpolicy.Closed))
	if v := get(); v["sandbox"].(map[string]any)["networkAccess"] != false || v["networkPolicy"] != nil {
		t.Fatalf("closed: %v", v)
	}
}
