package cursor

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/buildytech/vibechat-desktop/server/internal/agenttools"
	"github.com/buildytech/vibechat-desktop/server/internal/bridge"
	"github.com/buildytech/vibechat-desktop/server/internal/procgroup"
	"github.com/buildytech/vibechat-desktop/server/internal/sandbox"
)

// ProbeShell runs script with bash in the agent's shell sandbox, the way a shell command of a Cursor agent runs (ADR
// 0010), without a key or a bridge: the private home's sandbox.json as the runner writes it now, turned into the
// helper's policy as the SDK does (sandbox.ShellPolicy), the bridge's environment with the toolchain on top, cwd as the
// workspace. `vibechat-server doctor` and the live checks use it. tmp is a scratch folder it may fill (private home,
// policy, TMPDIR); the caller removes it.
func ProbeShell(ctx context.Context, install bridge.Install, tmp, cwd, script string) ([]byte, error) {
	home, scratch, polDir := filepath.Join(tmp, "home"), filepath.Join(tmp, "scratch"), filepath.Join(tmp, "policy")
	for _, d := range []string{home, filepath.Join(scratch, "tmp"), polDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, err
		}
	}
	tc := agenttools.Current()
	sbJSON := sandbox.SandboxJSONWith(RuntimeReadPaths(exec.LookPath), tc.Write)
	rg := install.Ripgrep()
	pol, err := sandbox.ShellPolicy(home, cwd, sbJSON, rg, scratch)
	if err != nil {
		return nil, err
	}
	file := filepath.Join(polDir, "policy.json")
	if err := os.WriteFile(file, pol, 0o600); err != nil {
		return nil, err
	}
	env := []string{}
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		up := strings.ToUpper(name)
		if up == "HOME" || up == "USERPROFILE" || up == "XDG_CONFIG_HOME" || strings.HasPrefix(up, "CURSOR_") {
			continue
		}
		env = append(env, kv)
	}
	env = append(env, "HOME="+home, "XDG_CONFIG_HOME="+filepath.Join(home, ".config"))
	env = setEnv(env, tc.Env...)
	if rg != "" {
		// What the SDK does with CURSOR_RIPGREP_PATH: its folder first on the shell's PATH.
		env = setEnv(env, "CURSOR_RIPGREP_PATH="+rg, "PATH="+filepath.Dir(rg)+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	t := filepath.Join(scratch, "tmp")
	env = setEnv(env, "TMPDIR="+t, "TMP="+t, "TEMP="+t, "CURSOR_SANDBOX=native")
	if runtime.GOOS == "linux" {
		env = setEnv(env, bridge.SandboxBackendEnv)
	}
	cmd := procgroup.CommandContext(ctx, install.SandboxHelper(), "--policy", file, "--", "/bin/bash", "-c", script)
	cmd.Dir, cmd.Env = cwd, env
	return cmd.CombinedOutput()
}

func setEnv(env []string, kvs ...string) []string {
	for _, kv := range kvs {
		name, _, _ := strings.Cut(kv, "=")
		kept := env[:0:0]
		for _, e := range env {
			if n, _, _ := strings.Cut(e, "="); n != name {
				kept = append(kept, e)
			}
		}
		env = append(kept, kv)
	}
	return env
}
