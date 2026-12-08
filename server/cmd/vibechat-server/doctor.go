package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/buildytech/vibechat-desktop/internal/appid"
	"github.com/buildytech/vibechat-desktop/internal/gopin"
	"github.com/buildytech/vibechat-desktop/protocol/auth"
	"github.com/buildytech/vibechat-desktop/server/internal/bridge"
	"github.com/buildytech/vibechat-desktop/server/internal/codingagent/cursor"
	"github.com/buildytech/vibechat-desktop/server/internal/hostwire"
	"github.com/buildytech/vibechat-desktop/server/internal/isolate"
	"github.com/buildytech/vibechat-desktop/server/internal/procgroup"
	"github.com/buildytech/vibechat-desktop/server/internal/rustinstall"
)

// check is one doctor line.
type check struct {
	level  string // ok | warn | FAIL
	name   string
	detail string
}

func ok(name, detail string) check   { return check{"ok", name, detail} }
func warn(name, detail string) check { return check{"warn", name, detail} }
func bad(name, detail string) check  { return check{"FAIL", name, detail} }

// doctor checks that this machine can host agents safely; exit 1 on any FAIL.
func doctor(p paths, listen string, out io.Writer) int {
	var cs []check
	cs = append(cs, ok("version", "vibechat-server "+appid.Version+" "+runtime.GOOS+"/"+runtime.GOARCH))
	if runtime.GOOS != "linux" {
		cs = append(cs, bad("system", "the server runs on Debian 13 only"))
	} else {
		raw, err := os.ReadFile("/etc/os-release")
		if err != nil {
			raw, _ = os.ReadFile("/usr/lib/os-release")
		}
		cs = append(cs, osCheck(string(raw)))
	}
	if _, err := loopbackAddr(listen); err != nil {
		cs = append(cs, bad("listen", err.Error()))
	} else {
		cs = append(cs, ok("listen", listen+" (loopback only)"))
	}
	if st, err := os.Stat(p.data); err != nil {
		cs = append(cs, bad("data", err.Error()))
	} else if runtime.GOOS != "windows" && st.Mode().Perm()&0o077 != 0 {
		cs = append(cs, warn("data", fmt.Sprintf("%s is %v; 0700 keeps projects private", p.data, st.Mode().Perm())))
	} else {
		cs = append(cs, ok("data", p.data))
	}
	if _, err := auth.LoadTokenAuth(p.tokenHash()); err != nil {
		cs = append(cs, bad("host token", err.Error()))
	} else {
		cs = append(cs, ok("host token", p.tokenHash()+" (sha256 only)"))
	}
	keys := p.keys()
	if err := keys.Check(); err != nil {
		cs = append(cs, bad("cursor key", err.Error()))
	} else if k, _ := keys.Key(); k == "" {
		cs = append(cs, warn("cursor key", "not set yet: Settings in the app or `vibechat-server set-key`"))
	} else {
		cs = append(cs, ok("cursor key", p.cursorKey()+" (0600)"))
	}
	cs = append(cs, contourChecks(p)...)
	cs = append(cs, kernelChecks()...)
	cs = append(cs, sandboxCheck(p))
	cs = append(cs, agentShellCheck(p))
	cs = append(cs, isolationCheck(p))
	for _, tool := range []string{"bun", "git"} {
		if path, err := lookTool(p, tool); err != nil {
			cs = append(cs, warn(tool, "not on PATH: projects need it"))
		} else {
			v, _ := procgroup.Command(path, "--version").Output()
			cs = append(cs, ok(tool, path+" "+strings.TrimSpace(string(v))))
		}
	}
	cs = append(cs, goCheck(p))
	cs = append(cs, rustChecks()...)
	cs = append(cs, managedCheck(p))
	code := 0
	for _, c := range cs {
		fmt.Fprintf(out, "%-4s %-11s %s\n", c.level, c.name, c.detail)
		if c.level == "FAIL" {
			code = 1
		}
	}
	return code
}

// goCheck: the pinned Go of Go templ projects (/opt/vibechat/go, on the service's PATH).
func goCheck(p paths) check {
	path, err := lookTool(p, "go")
	if err != nil {
		return warn("go", "not installed: Go templ projects need Go "+gopin.Version+" (`sudo vibechat-server ensure-go`)")
	}
	cmd := procgroup.Command(path, "env", "GOVERSION")
	cmd.Env = append(os.Environ(), "GOTOOLCHAIN=local", "GOENV=off")
	v, _ := cmd.Output()
	have := strings.TrimSpace(string(v))
	if have != "go"+gopin.Version {
		return warn("go", path+" is "+have+", this release pins go"+gopin.Version+" (`sudo vibechat-server ensure-go`)")
	}
	return ok("go", path+" "+have)
}

// rustChecks: the pinned Rust of Cargo projects (ADR 0005; installed on a project's first use when missing) and
// the C compiler their build scripts and linking need (only root installs it: `sudo vibechat-server ensure-rust`).
func rustChecks() []check {
	var cs []check
	rel, ok1 := rustinstall.Pinned()
	if !ok1 {
		return []check{warn("rust", "no pinned Rust for "+runtime.GOOS+"/"+runtime.GOARCH)}
	}
	root := rustinstall.Root(rel, isolate.RustUserRoot(isolate.RustCache()))
	if v := rustinstall.Installed(root, rel); v == rel.Toolchain {
		cs = append(cs, ok("rust", root+" rustc "+v))
	} else {
		cs = append(cs, ok("rust", "Rust "+rel.Toolchain+" not installed yet: the first Cargo project installs it (or `sudo vibechat-server ensure-rust`)"))
	}
	if path, err := rustinstall.CC(exec.LookPath); err != nil {
		cs = append(cs, warn("cc", err.Error()))
	} else {
		cs = append(cs, ok("cc", path+" (Cargo projects link and build C code with it)"))
	}
	return cs
}

// lookTool finds a project tool the way the service does: its PATH starts with <data>/.bun/bin (where the setup
// wizard puts Bun, HOME of the vibechat user), which a doctor run from a shell usually does not have.
func lookTool(p paths, tool string) (string, error) {
	if path, err := exec.LookPath(tool); err == nil {
		return path, nil
	}
	if tool == "go" {
		return exec.LookPath(filepath.Join(gopin.Bin, "go"))
	}
	return exec.LookPath(filepath.Join(p.data, ".bun", "bin", tool))
}

// sandboxCheck runs the agent runtime's own gate: bridge found, helper present, `cursorsandbox --preflight-only`.
func sandboxCheck(p paths) check {
	exe := hostwire.Exe()
	install, locErr := bridge.Locate(exe, os.Getenv)
	tmp, err := os.MkdirTemp("", "vibechat-doctor-")
	if err != nil {
		return bad("sandbox", err.Error())
	}
	defer os.RemoveAll(tmp)
	r := cursor.NewRunner(cursor.RunnerOptions{Install: install, Located: locErr, Keys: p.keys(), DataDir: tmp, HookExe: exe, Log: func(s string) { log.Print(s) }})
	defer r.Close()
	if err := r.SandboxError(); err != nil {
		return bad("sandbox", err.Error())
	}
	if r.Unsandboxed() {
		return bad("sandbox", "the agent would run without the SDK sandbox")
	}
	return ok("sandbox", "cursorsandbox --preflight-only passed (bridge "+install.Manifest.Describe()+")")
}

// agentShellProbe lists what the agent's shell has (ADR 0011); one "key value" line each.
const agentShellProbe = `for t in make rg; do if command -v "$t" >/dev/null; then echo "have $t"; else echo "miss $t"; fi; done
if command -v cargo >/dev/null && v="$(cargo --version 2>/dev/null)"; then echo "have cargo ${v#cargo }"; else echo "none cargo"; fi
if [ -n "${CARGO_HOME:-}" ] && [ -r "$CARGO_HOME" ]; then echo "have cargo-home"; fi
if [ -n "${TAILWIND:-}" ] && [ -x "$TAILWIND" ]; then echo "have tailwind"; else echo "none tailwind"; fi
if [ -z "${UI8PX:-}" ]; then echo "none ui8px"
elif ! command -v node >/dev/null; then echo "miss ui8px(node)"
elif d="$(mktemp -d 2>/dev/null)" && printf '<div class="p-4"></div>\n' >"$d/a.html" && $UI8PX lint "$d" >/dev/null 2>&1 && printf '<div class="p-3"></div>\n' >"$d/b.html" && ! $UI8PX lint "$d" >/dev/null 2>&1; then echo "have ui8px"
else echo "miss ui8px"; fi
if command -v go >/dev/null && v="$(go env GOVERSION 2>/dev/null)"; then echo "have go $v"; fi
if [ -r /usr/include/stdio.h ]; then echo "have headers"; else echo "miss headers"; fi
if (exec 3<>/dev/tcp/1.1.1.1/443) 2>/dev/null; then echo "net open"; else echo "net closed"; fi
if [ $$ -lt 100 ]; then echo "pidns own"; else echo "pidns shared"; fi
if env | grep -q '^CURSOR_API_KEY='; then echo "keyenv present"; else echo "keyenv absent"; fi`

// agentShellCheck runs agentShellProbe in the agent's shell sandbox as a Cursor agent's shell runs (no key needed):
// make, rg and the C headers must be there and the network closed; ui8px must run on the shell's node; cargo, the Tailwind CLI and go are reported (they
// arrive with the first project that needs them).
func agentShellCheck(p paths) check {
	if runtime.GOOS != "linux" {
		return warn("agent shell", "checked on Linux only")
	}
	install, err := bridge.Locate(hostwire.Exe(), os.Getenv)
	if err != nil || !install.HasSandboxHelper() {
		return warn("agent shell", "no agent runtime (cursor-sdk-bridge and its sandbox helper) to probe")
	}
	tmp, err := os.MkdirTemp("", "vibechat-doctor-shell-")
	if err != nil {
		return bad("agent shell", err.Error())
	}
	defer os.RemoveAll(tmp)
	ws := filepath.Join(tmp, "ws")
	if err := os.MkdirAll(ws, 0o700); err != nil {
		return bad("agent shell", err.Error())
	}
	// The service's PATH (Bun in the data folder, the pinned Go) and the Rust bins serve.go puts in front.
	path := strings.Join([]string{os.Getenv("PATH"), filepath.Join(p.data, ".bun", "bin"), gopin.Bin}, string(os.PathListSeparator))
	if cache := isolate.RustCache(); cache != "" {
		path = rustinstall.ServerPath(cache, path)
	}
	_ = os.Setenv("PATH", path)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	out, err := cursor.ProbeShell(ctx, install, filepath.Join(tmp, "probe"), ws, agentShellProbe)
	if err != nil {
		return warn("agent shell", fmt.Sprintf("the probe did not run in the sandbox: %v %s", err, strings.TrimSpace(string(out))))
	}
	return agentShellResult(string(out))
}

// agentShellResult reads agentShellProbe's lines.
func agentShellResult(out string) check {
	var have, miss []string
	netOpen, pidShared, keyEnv := false, false, false
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		switch f[0] {
		case "have":
			have = append(have, strings.Join(f[1:], " "))
		case "miss":
			miss = append(miss, f[1])
		case "net":
			netOpen = f[1] == "open"
		case "pidns":
			pidShared = f[1] == "shared"
		case "keyenv":
			keyEnv = f[1] == "present"
		}
	}
	detail := "no network, own PID namespace; " + strings.Join(have, ", ")
	switch {
	case netOpen:
		return bad("agent shell", "the agent's shell reaches the network")
	case keyEnv:
		return bad("agent shell", "the agent's shell has CURSOR_API_KEY in its environment")
	case pidShared:
		return bad("agent shell", "the agent's shell sees the server's processes (no PID namespace: is bwrap installed and root-owned?)")
	case len(miss) > 0:
		hint := "`sudo vibechat-server ensure-rust` installs make and ripgrep"
		for _, m := range miss {
			if strings.HasPrefix(m, "ui8px") {
				hint += "; ui8px runs on node (or bun) from the service's PATH and must lint offline"
			}
		}
		return warn("agent shell", detail+"; missing "+strings.Join(miss, ", ")+" ("+hint+")")
	}
	return ok("agent shell", detail)
}

// isolationCheck runs a probe the way the server runs bun install and the dev server (package isolate): it must
// not see the secrets folder, the server's /proc entry or a key in its environment.
func isolationCheck(p paths) check {
	if runtime.GOOS != "linux" {
		return warn("tools", "project tools run with a clean environment only (no bubblewrap on "+runtime.GOOS+")")
	}
	isolate.Configure(isolate.Config{Hide: []string{p.data}, Require: true})
	dir, err := os.MkdirTemp("", "vibechat-doctor-tools-")
	if err != nil {
		return bad("tools", err.Error())
	}
	defer os.RemoveAll(dir)
	probe := `[ -e "$1" ] && echo "secrets visible"; [ -r "/proc/$2/environ" ] && echo "server /proc visible"; env | grep -q '^CURSOR_API_KEY=' && echo "key in env"; true`
	argv, env, mode, err := isolate.Command([]string{"/bin/sh", "-c", probe, "sh", filepath.Join(p.data, "secrets"), strconv.Itoa(os.Getpid())}, isolate.Spec{Dir: dir})
	if err != nil {
		return bad("tools", err.Error())
	}
	cmd := procgroup.Command(argv[0], argv[1:]...)
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		return bad("tools", fmt.Sprintf("%s probe: %v %s", mode, err, strings.TrimSpace(string(out))))
	}
	if leak := strings.TrimSpace(string(out)); leak != "" {
		return bad("tools", mode+": "+strings.ReplaceAll(leak, "\n", ", "))
	}
	return ok("tools", "bun install and the dev server run in "+mode+" without "+p.data)
}

// supportedOS is the only server system for now (the owner's decision; Ubuntu is not planned).
const supportedOS = "Debian 13 (trixie)"

// osCheck reads os-release: ok on Debian 13, a clear warning on anything else.
func osCheck(osRelease string) check {
	kv := map[string]string{}
	for _, line := range strings.Split(osRelease, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if ok {
			kv[k] = strings.Trim(v, `"'`)
		}
	}
	name := kv["PRETTY_NAME"]
	if name == "" {
		name = strings.TrimSpace(kv["ID"] + " " + kv["VERSION_ID"])
	}
	if name == "" {
		name = "unknown (no /etc/os-release)"
	}
	if kv["ID"] == "debian" && kv["VERSION_ID"] == "13" {
		return ok("system", name)
	}
	return warn("system", name+": NOT SUPPORTED. VibeChat server requires "+supportedOS+"; other systems (Ubuntu included) are not supported for now")
}
