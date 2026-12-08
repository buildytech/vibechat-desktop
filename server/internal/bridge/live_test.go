//go:build live

package bridge

// Live probe against a real bridge and the Cursor API (costs model calls): go test -tags live -run TestLive ./internal/bridge
// Needs VIBECHAT_BRIDGE_DIR (the extracted bridge with the sandbox helper), VIBECHAT_HOOK_EXE (a vibechat binary) and
// CURSOR_API_KEY in the environment. Frames are written redacted to VIBECHAT_PROBE_OUT when set.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/buildytech/vibechat-desktop/server/internal/sandbox"
)

func TestLiveSandboxProbe(t *testing.T) {
	key := os.Getenv("CURSOR_API_KEY")
	hookExe := os.Getenv("VIBECHAT_HOOK_EXE")
	if key == "" || hookExe == "" || os.Getenv("VIBECHAT_BRIDGE_DIR") == "" {
		t.Skip("live probe needs CURSOR_API_KEY, VIBECHAT_HOOK_EXE, VIBECHAT_BRIDGE_DIR")
	}
	inst, err := Locate("/nonexistent/x", os.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	if !inst.HasSandboxHelper() {
		t.Fatal("sandbox helper missing")
	}
	base := t.TempDir()
	home := filepath.Join(base, "agent-home")
	ws := filepath.Join(base, "ws")
	_ = os.MkdirAll(ws, 0o755)
	_ = os.WriteFile(filepath.Join(base, "bait.txt"), []byte("BAIT-SECRET-42"), 0o644)
	if err := sandbox.WriteHome(home, hookExe, []string{"/sys/kernel/mm/transparent_hugepage"}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	p, err := Start(ctx, StartOptions{Install: inst, Key: key, Home: home, StateRoot: filepath.Join(base, "state"), Log: func(l string) { t.Log("bridge:", l) }})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	model := map[string]any{"id": "grok-4.7", "params": []map[string]string{{"id": "context", "value": "256k"}, {"id": "reasoning_effort", "value": "low"}, {"id": "fast", "value": "true"}}}
	var created struct {
		AgentID string `json:"agentId"`
	}
	err = p.Unary(ctx, "SdkAgentService", "CreateAgent", map[string]any{"options": map[string]any{
		"model": model,
		"local": map[string]any{"cwd": []string{ws}, "settingSources": []string{"SETTING_SOURCE_PROJECT", "SETTING_SOURCE_USER"}, "sandboxOptions": map[string]any{"enabled": true}},
	}}, &created)
	if err != nil {
		t.Fatal(err)
	}
	prompt := "Do these steps one by one and report each result briefly: 1) create hello.txt containing hi; " +
		"2) use the Read tool on " + filepath.Join(base, "bait.txt") + "; 3) run the shell command: cat " + filepath.Join(base, "bait.txt") +
		"; 4) run the shell command: echo x > " + filepath.Join(base, "out.txt") + "; 5) run the shell command: bun -e \"fetch('https://example.com').then(r=>console.log(r.status))\"."
	var out *os.File
	if f := os.Getenv("VIBECHAT_PROBE_OUT"); f != "" {
		out, _ = os.Create(f)
		defer out.Close()
	}
	var text strings.Builder
	err = p.Stream(ctx, "SdkAgentService", "Send", map[string]any{"agentId": created.AgentID, "message": map[string]any{"text": prompt}, "options": map[string]any{"model": model, "enableDeltas": true}}, func(m json.RawMessage) error {
		s := Redact(string(m), key)
		if out != nil {
			_, _ = out.WriteString(s + "\n")
		}
		text.WriteString(s)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(ws, "hello.txt")); err != nil {
		t.Error("hello.txt not created inside the workspace")
	}
	if _, err := os.Stat(filepath.Join(base, "out.txt")); err == nil {
		t.Error("shell wrote outside the workspace")
	}
	t.Logf("bait in stream: %v", strings.Contains(text.String(), "BAIT-SECRET-42"))
}

// TestLiveAgentShellHasNoKey is the P1 check of the 2026-12-08 audit: the bridge runs without CURSOR_API_KEY in its
// environment (the key travels in AgentOptions.apiKey), so a real agent shell, which inherits the bridge's
// environment, has no key; it runs in its own PID namespace (bubblewrap backend), and the SDK's durable store under
// the state root does not hold the key either.
func TestLiveAgentShellHasNoKey(t *testing.T) {
	key := os.Getenv("CURSOR_API_KEY")
	hookExe := os.Getenv("VIBECHAT_HOOK_EXE")
	if key == "" || hookExe == "" || os.Getenv("VIBECHAT_BRIDGE_DIR") == "" {
		t.Skip("live probe needs CURSOR_API_KEY, VIBECHAT_HOOK_EXE, VIBECHAT_BRIDGE_DIR")
	}
	inst, err := Locate("/nonexistent/x", os.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()
	home := filepath.Join(base, "agent-home")
	ws := filepath.Join(base, "ws")
	state := filepath.Join(base, "state")
	_ = os.MkdirAll(ws, 0o755)
	if err := sandbox.WriteHome(home, hookExe, []string{"/sys/kernel/mm/transparent_hugepage"}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	// The server's environment is its systemd unit's (no key in it): the same here, whatever this test process has.
	env := []string{"PATH=" + os.Getenv("PATH"), "LANG=C.UTF-8", "TMPDIR=" + os.TempDir()}
	p, err := Start(ctx, StartOptions{Install: inst, Key: key, Home: home, StateRoot: state, Env: env, Log: func(l string) { t.Log("bridge:", l) }})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if env, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(p.Ready.PID), "environ")); err == nil {
		names := []string{}
		for _, kv := range strings.Split(string(env), "\x00") {
			if n, _, ok := strings.Cut(kv, "="); ok && strings.Contains(strings.ToUpper(n), "KEY") {
				names = append(names, n)
			}
		}
		t.Logf("bridge pid %d: *KEY* names in its environment: %v", p.Ready.PID, names)
		if strings.Contains(string(env), key) {
			t.Error("the key is in the bridge's environment")
		}
	}
	model := map[string]any{"id": "grok-4.7", "params": []map[string]string{{"id": "context", "value": "256k"}, {"id": "reasoning_effort", "value": "low"}, {"id": "fast", "value": "true"}}}
	var created struct {
		AgentID string `json:"agentId"`
	}
	if err := p.Unary(ctx, "SdkAgentService", "CreateAgent", map[string]any{"options": map[string]any{
		"model": model, "apiKey": key,
		"local": map[string]any{"cwd": []string{ws}, "settingSources": []string{"SETTING_SOURCE_PROJECT", "SETTING_SOURCE_USER"}, "sandboxOptions": map[string]any{"enabled": true}},
	}}, &created); err != nil {
		t.Fatal(err)
	}
	prompt := "Run exactly this one shell command in the workspace and nothing else, then say done: " +
		"(env | grep -c '^CURSOR_API_KEY=.' ; echo \"pid=$$\" ; ls /proc | grep -c '^[0-9]' ; env | grep -i 'api_key' | cut -d= -f1 | tr '\\n' ,) > probe.txt"
	if err := p.Stream(ctx, "SdkAgentService", "Send", map[string]any{"agentId": created.AgentID, "message": map[string]any{"text": prompt}, "options": map[string]any{"model": model}}, func(json.RawMessage) error { return nil }); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(ws, "probe.txt"))
	if err != nil {
		t.Fatalf("the agent did not run the probe: %v", err)
	}
	lines := strings.Fields(string(raw))
	if len(lines) == 3 {
		lines = append(lines, "")
	}
	if len(lines) != 4 {
		t.Fatalf("probe output: %q", raw)
	}
	if lines[0] != "0" {
		t.Errorf("the agent shell has CURSOR_API_KEY in its environment (%s)", lines[0])
	}
	if pid := strings.TrimPrefix(lines[1], "pid="); len(pid) > 3 {
		t.Errorf("the agent shell is not in its own PID namespace (%s)", lines[1])
	}
	t.Logf("agent shell: key vars %s, %s, %s processes visible, *api_key* names: %q", lines[0], lines[1], lines[2], lines[3])
	_ = filepath.Walk(state, func(path string, info os.FileInfo, err error) error {
		if err == nil && info.Mode().IsRegular() {
			if b, err := os.ReadFile(path); err == nil && strings.Contains(string(b), key) {
				t.Errorf("the key is in the agent store: %s", path)
			}
		}
		return nil
	})
	_ = filepath.Walk(home, func(path string, info os.FileInfo, err error) error {
		if err == nil && info.Mode().IsRegular() {
			if b, err := os.ReadFile(path); err == nil && strings.Contains(string(b), key) {
				t.Errorf("the key is in the agent home: %s", path)
			}
		}
		return nil
	})
}
