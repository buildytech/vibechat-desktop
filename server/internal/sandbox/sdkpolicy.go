package sandbox

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/buildytech/vibechat-desktop/server/internal/netpolicy"
)

// ShellPolicy is the cursorsandbox policy the Cursor SDK (cursor-sdk-bridge 1.2.0, @cursor/sdk 1.2.0) builds for one
// agent shell command from the private home's sandbox.json, rebuilt here so the host can run a probe in the agent's
// real sandbox helper without a Cursor key (`vibechat-server doctor`, the live checks of ADR 0011): a workspace_readwrite
// policy on cwd, the SDK's own read allowlist (system folders, toolchain folders in home, /usr/local, the bundled rg)
// plus additionalReadPaths when readBoundary is "workspace", additionalReadwritePaths plus the per-workspace scratch
// folder (TMPDIR), and the network as sandbox.json says. Left out: the write protection the SDK adds inside a git
// workspace (.git, .cursor), which a probe in an empty folder does not need. When the SDK is bumped, compare with its
// buildNativeSandboxPolicy and getHardcodedAllowedReadPaths.
func ShellPolicy(home, cwd string, sandboxJSON []byte, rg, scratch string) ([]byte, error) {
	var sb struct {
		ReadBoundary             string   `json:"readBoundary"`
		NetworkAccess            bool     `json:"networkAccess"`
		AdditionalReadPaths      []string `json:"additionalReadPaths"`
		AdditionalReadwritePaths []string `json:"additionalReadwritePaths"`
	}
	if err := json.Unmarshal(sandboxJSON, &sb); err != nil {
		return nil, fmt.Errorf("sandbox.json: %v", err)
	}
	if sb.ReadBoundary == "" {
		sb.ReadBoundary = "system"
	}
	seen := map[string]bool{}
	var read []string
	add := func(p string) {
		if p != "" && !seen[p] {
			seen[p] = true
			read = append(read, p)
		}
	}
	for _, p := range sdkGlobalReadPaths {
		add(p)
	}
	for _, f := range sdkHomeFiles {
		if st, err := os.Lstat(filepath.Join(home, f)); err == nil && st.Mode().IsRegular() {
			add(filepath.Join(home, f))
		}
	}
	for _, d := range sdkHomeDirs {
		if st, err := os.Lstat(filepath.Join(home, d)); err == nil && st.IsDir() {
			add(filepath.Join(home, d))
		}
	}
	for _, pre := range []string{"/usr/local", "/home/linuxbrew/.linuxbrew"} {
		for _, sub := range sdkPrefixSubdirs {
			add(pre + "/" + sub)
		}
	}
	add("/usr/local/go")
	add("/nix/store")
	add("/nix/var/nix/profiles")
	if rg != "" {
		if st, err := os.Stat(rg); err == nil && st.Mode().IsRegular() {
			add(rg)
		}
	}
	if sb.ReadBoundary == "workspace" {
		for _, p := range sb.AdditionalReadPaths {
			p = strings.TrimSuffix(strings.TrimSuffix(strings.TrimSpace(p), "/**"), "/*")
			if p != "" {
				add(filepath.Clean(p))
			}
		}
	}
	rw := append([]string{}, sb.AdditionalReadwritePaths...)
	if scratch != "" {
		rw = append(rw, scratch)
	}
	out := map[string]any{"sandbox": map[string]any{
		"type": "workspace_readwrite", "cwd": cwd, "readBoundary": sb.ReadBoundary, "hardcodedReadPaths": read,
		"networkAccess": sb.NetworkAccess, "additionalReadwritePaths": rw, "disableTmpWrite": false,
	}}
	// The project's network (ADR 0015): the host's per-workspace sandbox.json in cwd, as the helper takes it (a
	// top-level networkPolicy beside the sandbox, networkAccess on; the helper's proxy enforces an allow list).
	if raw, err := os.ReadFile(filepath.Join(cwd, workspaceSandbox)); err == nil {
		if mode, ok := netpolicy.ParseRepoSandbox(raw); ok && mode != netpolicy.Closed {
			var rs netpolicy.RepoSandbox
			if json.Unmarshal(raw, &rs) == nil {
				out["sandbox"].(map[string]any)["networkAccess"] = true
				out["networkPolicy"] = rs.NetworkPolicy
				out["networkPolicyStrict"] = false
			}
		}
	}
	return json.Marshal(out)
}

// The SDK's built-in Linux read allowlist (HARDCODED_ALLOWED_READ_PATHS of @cursor/sdk 1.2.0).
var (
	sdkGlobalReadPaths = []string{"/bin", "/sbin", "/usr/bin", "/usr/sbin", "/lib", "/lib64", "/usr/lib", "/usr/lib64",
		"/usr/libexec", "/usr/share", "/etc/ld.so.cache", "/etc/ld.so.conf", "/etc/ld.so.conf.d", "/etc/ssl/certs",
		"/etc/ssl/openssl.cnf", "/etc/ssl/cert.pem", "/etc/ssl/ca-bundle.pem", "/etc/ssl/certs/ca-certificates.crt",
		"/etc/pki/tls/certs", "/etc/pki/tls/openssl.cnf", "/etc/pki/ca-trust/extracted", "/etc/resolv.conf", "/etc/hosts",
		"/etc/nsswitch.conf", "/etc/gai.conf", "/etc/alternatives", "/etc/mime.types", "/etc/profile", "/etc/bash.bashrc",
		"/etc/zsh/zshenv", "/etc/zsh/zprofile", "/etc/zsh/zshrc", "/etc/zsh/zlogin", "/etc/gitconfig"}
	sdkHomeFiles = []string{".bashrc", ".bash_profile", ".profile", ".zshenv", ".zprofile", ".zshrc", ".zlogin", ".gitconfig",
		".ssh/known_hosts", ".config/mise/config.toml"}
	sdkHomeDirs = []string{".cache/dotslash", ".local/bin", ".local/share/mise", ".local/share/pnpm", ".nvm", ".volta", ".asdf",
		".pyenv", ".rbenv", ".rustup", ".cargo/bin", ".cargo/registry", ".cargo/git", ".cache/node", ".cache/yarn"}
	sdkPrefixSubdirs = []string{"bin", "sbin", "lib", "opt", "Cellar", "share", "Frameworks", "etc/gitconfig",
		"etc/openssl@3/cert.pem", "etc/openssl@3/openssl.cnf", "etc/ca-certificates"}
)
