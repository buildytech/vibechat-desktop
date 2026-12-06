// Package sandbox is the host's agent boundary on top of the Cursor SDK sandbox (which closes the network and writes
// outside the workspace for shells): a private agent home whose user-level .cursor/hooks.json runs this binary as a
// fail-closed hook on preToolUse and beforeReadFile (reads and file tools outside the workspace, writes to the agent's
// own config), and a check that the workspace carries no project-level .cursor/hooks.json or sandbox.json the agent
// could have written to loosen the boundary. Hooks are a filter; the SDK sandbox is the boundary.
package sandbox

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/buildytech/vibechat-desktop/server/internal/netpolicy"
)

// HookEvents are the hook events the host installs. preToolUse sees every tool (Shell and MCP included), so the
// per-kind events are not installed: each extra hook is one more process per tool call, and the SDK's hook runner
// occasionally fails to spawn one (EBADF from epoll_ctl), which — fail closed — blocks that tool call.
var HookEvents = []string{"preToolUse", "beforeReadFile"}

// HookCommand is the command line Cursor runs for event: this executable with --hook <event>.
func HookCommand(exe, event string) string {
	if runtime.GOOS == "windows" {
		return `"` + exe + `" --hook ` + event
	}
	return "'" + strings.ReplaceAll(exe, "'", `'\''`) + "' --hook " + event
}

// SandboxJSON is the user-level sandbox.json: shell reads limited to the workspace (plus the SDK's system runtime
// paths and readPaths). At rest it carries no network policy: the network of a run is the project's (netpolicy, ADR 0015),
// in the per-workspace .cursor/sandbox.json the host writes before every run (WriteWorkspaceNetwork). The SDK lets a
// "deny" default win in either file and denies when neither has a network policy, so a workspace without the host's
// file stays closed. For an open-mode Cursor agent the runner briefly writes the run's policy here too during
// CreateAgent (WriteSandboxNetwork): the SDK caches the requested policy at create time, and a missing default-allow
// there is merged with a team deny and leaves the shell offline. The file is restored afterwards so a later allowlist
// run is not opened by shouldPreserveAllowAllNetwork. readPaths are the tool runtimes the agent's shell needs: the
// folders of bun and node and, on Linux, /proc (Bun's JavaScriptCore reads /proc/self/maps; without it bun aborts and
// `bun run` cannot find package.json). Other processes' /proc entries stay closed: the sandbox may not ptrace-read
// outside its domain, so e.g. the bridge's environment is not readable.
func SandboxJSON(readPaths []string) []byte { return SandboxJSONWith(readPaths, nil) }

// SandboxJSONWith is SandboxJSON plus writePaths: folders outside the workspace the agent's shell may write (ADR 0011:
// the agents' shared CARGO_TARGET_DIR and Go build cache, never a project folder or the data folder's secrets).
func SandboxJSONWith(readPaths, writePaths []string) []byte {
	return SandboxJSONWithNetwork(readPaths, writePaths, netpolicy.Policy{})
}

// SandboxJSONWithNetwork is SandboxJSONWith plus the run's Cursor network policy when the mode is open or allowlist
// (closed and the empty policy omit the field, so the file stays fail-closed at rest).
func SandboxJSONWithNetwork(readPaths, writePaths []string, p netpolicy.Policy) []byte {
	v := map[string]any{"readBoundary": "workspace"}
	if len(readPaths) > 0 {
		v["additionalReadPaths"] = readPaths
	}
	if len(writePaths) > 0 {
		v["additionalReadwritePaths"] = writePaths
	}
	if p.Mode == netpolicy.Open || p.Mode == netpolicy.Allowlist {
		v["networkPolicy"] = netpolicy.CursorNetworkPolicy(p)
	}
	raw, _ := json.MarshalIndent(v, "", "  ")
	return append(raw, '\n')
}

// WriteSandbox rewrites <home>/.cursor/sandbox.json (0600) with no network policy (the at-rest file). The SDK reads it
// whenever it builds a shell's policy, so the host refreshes it before every run: a toolchain installed after the
// server started (Rust on first use, the Tailwind CLI) becomes readable without a restart.
func WriteSandbox(home string, readPaths, writePaths []string) error {
	return WriteSandboxNetwork(home, readPaths, writePaths, netpolicy.Policy{})
}

// WriteSandboxNetwork is WriteSandbox with the run's network policy in the user file for the duration of CreateAgent.
func WriteSandboxNetwork(home string, readPaths, writePaths []string, p netpolicy.Policy) error {
	dir := filepath.Join(home, ".cursor")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "sandbox.json"), SandboxJSONWithNetwork(readPaths, writePaths, p), 0o600)
}

// WriteHome writes <home>/.cursor/hooks.json and sandbox.json (0600) for exe.
func WriteHome(home, exe string, readPaths []string) error {
	dir := filepath.Join(home, ".cursor")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	hooks := map[string][]map[string]any{}
	for _, ev := range HookEvents {
		hooks[ev] = []map[string]any{{"command": HookCommand(exe, ev), "failClosed": true, "timeout": 15}}
	}
	raw, err := json.MarshalIndent(map[string]any{"version": 1, "hooks": hooks}, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "hooks.json"), append(raw, '\n'), 0o600); err != nil {
		return err
	}
	return WriteSandbox(home, readPaths, nil)
}

// projectOverrides are workspace files that would change the agent's hooks, sandbox or permissions.
var projectOverrides = []string{
	filepath.Join(".cursor", "hooks.json"),
	filepath.Join(".cursor", "sandbox.json"),
	filepath.Join(".cursor", "cli.json"),
	filepath.Join(".cursor", "permissions.json"),
	filepath.Join(".cursor", "mcp.json"),
	filepath.Join(".claude", "settings.json"),
	filepath.Join(".claude", "settings.local.json"),
}

// CheckWorkspace fails when the workspace carries a file that could loosen the boundary. The host runs it before
// every agent run (fail closed): templates never ship these files, and the hook denies writing them. The one
// exception is the host's own per-workspace sandbox.json (WriteWorkspaceNetwork): a regular file that holds the
// host's marker and nothing but a network policy.
func CheckWorkspace(root string) error {
	for _, rel := range projectOverrides {
		st, err := os.Lstat(filepath.Join(root, rel))
		if err != nil {
			continue
		}
		if rel == workspaceSandbox && st.Mode().IsRegular() {
			if raw, err := os.ReadFile(filepath.Join(root, rel)); err == nil {
				if _, ok := netpolicy.ParseRepoSandbox(raw); ok {
					continue
				}
			}
		}
		return fmt.Errorf("workspace has %s; remove it to run the agent (it could change the agent's sandbox or hooks)", filepath.ToSlash(rel))
	}
	return nil
}

// workspaceSandbox is the per-workspace sandbox.json of the Cursor SDK.
var workspaceSandbox = filepath.Join(".cursor", "sandbox.json")

// WriteWorkspaceNetwork writes the project's network policy as root/.cursor/sandbox.json (netpolicy.RepoSandboxJSON)
// before a run; the SDK reads it for every shell command of an agent working in root. A symlink there is refused.
// The caller keeps the file out of git (.git/info/exclude).
func WriteWorkspaceNetwork(root string, p netpolicy.Policy) error {
	r, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer r.Close()
	if st, err := r.Lstat(".cursor"); err == nil && !st.IsDir() {
		return fmt.Errorf("workspace .cursor is not a folder")
	}
	if err := r.MkdirAll(".cursor", 0o755); err != nil {
		return err
	}
	rel := filepath.ToSlash(workspaceSandbox)
	if st, err := r.Lstat(rel); err == nil && !st.Mode().IsRegular() {
		return fmt.Errorf("workspace %s is not a regular file", rel)
	}
	tmp := rel + ".vibechat-tmp"
	if err := r.WriteFile(tmp, netpolicy.RepoSandboxJSON(p), 0o644); err != nil {
		return err
	}
	if err := r.Rename(tmp, rel); err != nil {
		_ = r.Remove(tmp)
		return err
	}
	return nil
}

// WorkspaceMode is the network mode of the host's sandbox.json in root; Closed when it is missing or not the host's.
func WorkspaceMode(root string) netpolicy.Mode {
	raw, err := os.ReadFile(filepath.Join(root, workspaceSandbox))
	if err != nil {
		return netpolicy.Closed
	}
	m, ok := netpolicy.ParseRepoSandbox(raw)
	if !ok {
		return netpolicy.Closed
	}
	return m
}

// EnsureNode makes `node` resolve on PATH when only Bun is installed (the server container has no Node.js): a
// node → bun symlink beside bun. Bun runs as Node when called by that name, so the template checks whose tools
// start with `#!/usr/bin/env node` (ui8px, ui8kit, svelte-check, called by `bun scripts/…` or by the agent's
// shell) work. It answers the node path, "" when neither exists; nothing changes when node is already there.
func EnsureNode(lookPath func(string) (string, error)) (string, error) {
	if runtime.GOOS == "windows" {
		return "", nil
	}
	if p, err := lookPath("node"); err == nil {
		return p, nil
	}
	bun, err := lookPath("bun")
	if err != nil {
		return "", nil
	}
	link := filepath.Join(filepath.Dir(bun), "node")
	if err := os.Symlink(filepath.Base(bun), link); err != nil && !os.IsExist(err) {
		return "", fmt.Errorf("node → bun symlink in %s: %v", filepath.Dir(bun), err)
	}
	return link, nil
}
