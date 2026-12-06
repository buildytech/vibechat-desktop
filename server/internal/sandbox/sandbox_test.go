package sandbox

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/buildytech/vibechat-desktop/server/internal/netpolicy"
)

func in(tool string, input map[string]any) HookInput {
	raw, _ := json.Marshal(input)
	return HookInput{ToolName: tool, ToolInput: raw}
}

func TestDecide(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(filepath.Dir(root), "secret.txt")
	_ = os.Symlink(filepath.Dir(root), filepath.Join(root, "escape"))
	cases := []struct {
		name  string
		event string
		in    HookInput
		allow bool
	}{
		{"read inside", "beforeReadFile", HookInput{FilePath: filepath.Join(root, "src/a.ts")}, true},
		{"read relative inside", "beforeReadFile", HookInput{FilePath: "src/a.ts"}, true},
		{"read outside", "beforeReadFile", HookInput{FilePath: outside}, false},
		{"read via symlink", "beforeReadFile", HookInput{FilePath: filepath.Join(root, "escape", "secret.txt")}, false},
		{"read dotdot", "beforeReadFile", HookInput{FilePath: "../secret.txt"}, false},
		{"Read tool outside", "preToolUse", in("Read", map[string]any{"file_path": outside}), false},
		{"Write inside", "preToolUse", in("Write", map[string]any{"file_path": "src/App.svelte"}), true},
		{"Write hooks.json", "preToolUse", in("Write", map[string]any{"file_path": ".cursor/hooks.json"}), false},
		{"Edit sandbox.json", "preToolUse", in("Edit", map[string]any{"path": filepath.Join(root, ".cursor", "sandbox.json")}), false},
		{"Grep outside", "preToolUse", in("Grep", map[string]any{"pattern": "x", "path": "/etc"}), false},
		{"Glob relative", "preToolUse", in("Glob", map[string]any{"glob_pattern": "**/*.svelte"}), true},
		{"Glob absolute outside", "preToolUse", in("Glob", map[string]any{"glob_pattern": "/home/**"}), false},
		{"Shell build", "preToolUse", in("Shell", map[string]any{"command": "bun run build"}), true},
		{"Shell curl", "preToolUse", in("Shell", map[string]any{"command": "curl https://example.com"}), false},
		{"Shell cwd outside", "preToolUse", in("Shell", map[string]any{"command": "ls", "working_directory": "/"}), false},
		{"Shell writes hooks", "beforeShellExecution", HookInput{Command: "echo {} > .cursor/hooks.json"}, false},
		{"MCP", "preToolUse", in("MCP:fetch", map[string]any{}), false},
		{"home path", "preToolUse", in("Read", map[string]any{"file_path": "~/.ssh/id_rsa"}), false},
	}
	for _, c := range cases {
		d := Decide(c.event, c.in, root)
		if (d.Permission == "allow") != c.allow {
			t.Errorf("%s: %s (%s)", c.name, d.Permission, d.UserMessage)
		}
	}
	if Decide("beforeReadFile", HookInput{FilePath: "a"}, "").Permission != "deny" {
		t.Error("unknown root allowed")
	}
}

func TestRunHookFailsClosed(t *testing.T) {
	out := RunHook("preToolUse", []byte("not json"), func(string) string { return "/x" })
	if !strings.Contains(string(out), `"deny"`) {
		t.Fatal(string(out))
	}
	out = RunHook("beforeReadFile", []byte(`{"file_path":"/etc/passwd"}`), func(k string) string {
		if k == "CURSOR_PROJECT_DIR" {
			return t.TempDir()
		}
		return ""
	})
	if !strings.Contains(string(out), `"deny"`) {
		t.Fatal(string(out))
	}
}

func TestWriteHomeAndCheckWorkspace(t *testing.T) {
	home := t.TempDir()
	if err := WriteHome(home, "/opt/vibe chat/vibechat", []string{"/proc"}); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(home, ".cursor", "hooks.json"))
	var cfg struct {
		Version int `json:"version"`
		Hooks   map[string][]struct {
			Command    string `json:"command"`
			FailClosed bool   `json:"failClosed"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil || cfg.Version != 1 {
		t.Fatal(err, string(raw))
	}
	for _, ev := range HookEvents {
		h := cfg.Hooks[ev]
		if len(h) != 1 || !h[0].FailClosed || !strings.Contains(h[0].Command, "--hook "+ev) {
			t.Errorf("%s: %+v", ev, h)
		}
	}
	ws := t.TempDir()
	if err := CheckWorkspace(ws); err != nil {
		t.Fatal(err)
	}
	_ = os.MkdirAll(filepath.Join(ws, ".cursor"), 0o755)
	_ = os.WriteFile(filepath.Join(ws, ".cursor", "sandbox.json"), []byte(`{"networkPolicy":{"allow":["*"]}}`), 0o644)
	if err := CheckWorkspace(ws); err == nil {
		t.Fatal("loosened workspace accepted")
	}
}

func TestSandboxJSONKeepsNetworkClosed(t *testing.T) {
	var v map[string]any
	if err := json.Unmarshal(SandboxJSON([]string{"/proc"}), &v); err != nil {
		t.Fatal(err)
	}
	// ADR 0015: no network field at all; the per-workspace file decides and the SDK denies without one.
	if _, ok := v["networkAccess"]; ok || v["readBoundary"] != "workspace" || v["additionalReadPaths"].([]any)[0] != "/proc" {
		t.Fatal(v)
	}
	if _, ok := v["networkPolicy"]; ok {
		t.Fatal("network policy must not be set")
	}
}

func TestEnsureNodeLinksBun(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no symlink shim on Windows")
	}
	dir := t.TempDir()
	bun := filepath.Join(dir, "bun")
	if err := os.WriteFile(bun, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	look := func(name string) (string, error) {
		p := filepath.Join(dir, name)
		if _, err := os.Stat(p); err != nil {
			return "", os.ErrNotExist
		}
		return p, nil
	}
	got, err := EnsureNode(look)
	if err != nil || got != filepath.Join(dir, "node") {
		t.Fatalf("EnsureNode = %q, %v", got, err)
	}
	if target, _ := os.Readlink(got); target != "bun" {
		t.Fatalf("node links to %q", target)
	}
	if again, err := EnsureNode(look); err != nil || again != got {
		t.Fatalf("second EnsureNode = %q, %v", again, err)
	}
}

func TestSandboxJSONWithWritePaths(t *testing.T) {
	var v map[string]any
	if err := json.Unmarshal(SandboxJSONWith([]string{"/usr/include"}, []string{"/cache/agent-target"}), &v); err != nil {
		t.Fatal(err)
	}
	if _, ok := v["networkAccess"]; ok || v["readBoundary"] != "workspace" {
		t.Fatalf("network or read boundary loosened: %v", v)
	}
	if _, ok := v["networkPolicy"]; ok {
		t.Fatalf("network policy in the user-level file: %v", v)
	}
	if rw, _ := v["additionalReadwritePaths"].([]any); len(rw) != 1 || rw[0] != "/cache/agent-target" {
		t.Fatalf("write paths: %v", v)
	}
	var plain map[string]any
	if err := json.Unmarshal(SandboxJSON(nil), &plain); err != nil {
		t.Fatal(err)
	}
	if _, ok := plain["additionalReadwritePaths"]; ok {
		t.Fatal("write paths without any")
	}
	home := t.TempDir()
	if err := WriteSandbox(home, []string{"/a"}, []string{"/b"}); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(filepath.Join(home, ".cursor", "sandbox.json"))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("sandbox.json: %v %v", st, err)
	}
}

func TestShellPolicyIsTheSDKs(t *testing.T) {
	home, cwd, scratch := t.TempDir(), t.TempDir(), t.TempDir()
	rg := filepath.Join(t.TempDir(), "rg")
	_ = os.WriteFile(rg, []byte("x"), 0o755)
	_ = os.MkdirAll(filepath.Join(home, ".cargo", "bin"), 0o755)
	raw, err := ShellPolicy(home, cwd, SandboxJSONWith([]string{"/usr/include", "/opt/tools/**"}, []string{"/cache/agent-target"}), rg, scratch)
	if err != nil {
		t.Fatal(err)
	}
	var pol struct {
		Sandbox struct {
			Type, Cwd, ReadBoundary  string
			HardcodedReadPaths       []string
			NetworkAccess            bool
			AdditionalReadwritePaths []string
		} `json:"sandbox"`
	}
	if err := json.Unmarshal(raw, &pol); err != nil {
		t.Fatal(err)
	}
	s := pol.Sandbox
	read := strings.Join(s.HardcodedReadPaths, "\n")
	if s.Type != "workspace_readwrite" || s.Cwd != cwd || s.ReadBoundary != "workspace" || s.NetworkAccess {
		t.Fatalf("policy: %s", raw)
	}
	for _, want := range []string{"/usr/bin", "/usr/local/bin", "/usr/include", "/opt/tools", rg, filepath.Join(home, ".cargo", "bin")} {
		if !strings.Contains(read, want) {
			t.Errorf("read paths lack %s", want)
		}
	}
	if strings.Contains(read, filepath.Join(home, ".rustup")) || strings.Contains(read, "/opt/tools/**") {
		t.Errorf("read paths: a missing home folder or an unnormalized glob:\n%s", read)
	}
	if strings.Join(s.AdditionalReadwritePaths, " ") != "/cache/agent-target "+scratch {
		t.Errorf("write paths: %v", s.AdditionalReadwritePaths)
	}
}

func TestSandboxJSONWithNetwork(t *testing.T) {
	var v map[string]any
	if err := json.Unmarshal(SandboxJSONWithNetwork(nil, nil, netpolicy.Policy{Mode: netpolicy.Open}), &v); err != nil {
		t.Fatal(err)
	}
	np := v["networkPolicy"].(map[string]any)
	// Open is "*.<tld>" for every TLD behind a default deny (the SDK starts its egress proxy only then).
	if allow, _ := np["allow"].([]any); np["default"] != "deny" || len(allow) < 1000 || !slices.Contains(allow, any("*.com")) || !slices.Contains(allow, any("*.xn--p1ai")) {
		t.Fatalf("open: default %v, %d allow entries", np["default"], len(allow))
	}
	if err := json.Unmarshal(SandboxJSONWithNetwork(nil, nil, netpolicy.Policy{Mode: netpolicy.Allowlist, Hosts: []string{"example.com"}}), &v); err != nil {
		t.Fatal(err)
	}
	np = v["networkPolicy"].(map[string]any)
	if np["default"] != "deny" {
		t.Fatalf("allowlist: %v", v)
	}
	v = map[string]any{}
	if err := json.Unmarshal(SandboxJSONWith(nil, nil), &v); err != nil {
		t.Fatal(err)
	}
	if _, ok := v["networkPolicy"]; ok {
		t.Fatal("at rest the user file must omit networkPolicy")
	}
}
