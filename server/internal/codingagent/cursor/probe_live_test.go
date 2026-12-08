package cursor

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/buildytech/vibechat-desktop/server/internal/bridge"
)

// TestProbeShellLive runs commands in the agent's real shell sandbox (the bundled cursorsandbox, ADR 0011). It needs a
// fetched bridge: VIBECHAT_BRIDGE_DIR=<go run ./server/cmd/fetch-bridge -out DIR>.
func TestProbeShellLive(t *testing.T) {
	if runtime.GOOS != "linux" || os.Getenv("VIBECHAT_BRIDGE_DIR") == "" {
		t.Skip("set VIBECHAT_BRIDGE_DIR to a fetched bridge (Linux)")
	}
	install, err := bridge.Locate("", os.Getenv)
	if err != nil || !install.HasSandboxHelper() {
		t.Skipf("no bridge with its sandbox helper: %v", err)
	}
	rust := t.TempDir()
	t.Setenv("VIBECHAT_RUST_CACHE", rust)
	t.Setenv("VIBECHAT_TOOLS_CACHE", t.TempDir())
	ws := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	script := `[ $$ -lt 100 ] && echo own-pid-namespace
[ -r /proc/1/cmdline ] && [ "$(ls /proc | grep -c '^[0-9]')" -lt 20 ] && echo own-proc
env | grep -q '^CURSOR_API_KEY=' || echo no-key-env
git --version >/dev/null 2>&1 && echo has-git
command -v rg >/dev/null && echo has-rg
[ -r /usr/include/stdio.h ] && echo has-headers
touch "$CARGO_TARGET_DIR/probe" && echo target-writable
touch "$HOME/probe" 2>/dev/null || echo home-closed
touch "$(dirname "$CARGO_TARGET_DIR")/probe" 2>/dev/null || echo cache-closed
touch ws-file && echo ws-writable
(exec 3<>/dev/tcp/1.1.1.1/443) 2>/dev/null || echo net-closed
u="${UI8PX#node }"; [ -r "$u" ] && echo ui8px-readable
touch "$(dirname "$u")/probe" 2>/dev/null || echo ui8px-readonly
mkdir lint && printf '<div class="p-4 flex"></div>\n' > lint/a.html && $UI8PX lint lint >/dev/null && echo ui8px-clean-passes
printf '<div class="p-3 flex"></div>\n' > lint/b.html && ! $UI8PX lint lint >/dev/null 2>&1 && echo ui8px-p3-fails`
	out, err := ProbeShell(ctx, install, t.TempDir(), ws, script)
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	for _, want := range []string{"own-pid-namespace", "own-proc", "no-key-env", "has-git", "has-rg", "has-headers", "target-writable", "home-closed", "ws-writable", "net-closed", "ui8px-readable", "ui8px-readonly", "ui8px-clean-passes", "ui8px-p3-fails"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("the agent's shell: no %s in\n%s", want, out)
		}
	}
	// The cache folder itself stays closed: the bubblewrap backend may give the shell a private /tmp in which the touch
	// succeeds, but nothing reaches the host's folder.
	if _, err := os.Stat(filepath.Join(rust, "probe")); err == nil {
		t.Error("the agent's shell wrote into the Rust cache folder")
	}
	if _, err := os.Stat(filepath.Join(rust, "agent-target", "probe")); err != nil {
		t.Errorf("the write did not reach the agents' target folder: %v", err)
	}
}

// TestProbeShellLiveProject runs a starter's own ui8px gate (scripts/ui8px.sh) in the agent's shell sandbox, offline:
// VIBECHAT_LIVE_PROJECT is a project folder (a copy; the gate writes its extract and reports there). It needs the
// bridge as TestProbeShellLive does.
func TestProbeShellLiveProject(t *testing.T) {
	dir := os.Getenv("VIBECHAT_LIVE_PROJECT")
	if runtime.GOOS != "linux" || os.Getenv("VIBECHAT_BRIDGE_DIR") == "" || dir == "" {
		t.Skip("set VIBECHAT_BRIDGE_DIR and VIBECHAT_LIVE_PROJECT (Linux)")
	}
	install, err := bridge.Locate("", os.Getenv)
	if err != nil || !install.HasSandboxHelper() {
		t.Skipf("no bridge with its sandbox helper: %v", err)
	}
	t.Setenv("VIBECHAT_RUST_CACHE", t.TempDir())
	t.Setenv("VIBECHAT_TOOLS_CACHE", t.TempDir())
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	out, err := ProbeShell(ctx, install, t.TempDir(), dir, `bash scripts/ui8px.sh; echo "gate-exit $?"`)
	t.Logf("%s", out)
	if err != nil || !strings.Contains(string(out), "gate-exit 0") || !strings.Contains(string(out), "No ui8px lint violations found") {
		t.Fatalf("the starter's gate in the agent's shell: %v", err)
	}
	if strings.Contains(string(out), "git clone") || strings.Contains(string(out), "npm ci") {
		t.Fatalf("the gate tried to fetch and build ui8px:\n%s", out)
	}
}
