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
	script := `command -v rg >/dev/null && echo has-rg
[ -r /usr/include/stdio.h ] && echo has-headers
touch "$CARGO_TARGET_DIR/probe" && echo target-writable
touch "$HOME/probe" 2>/dev/null || echo home-closed
touch "$(dirname "$CARGO_TARGET_DIR")/probe" 2>/dev/null || echo cache-closed
touch ws-file && echo ws-writable
(exec 3<>/dev/tcp/1.1.1.1/443) 2>/dev/null || echo net-closed`
	out, err := ProbeShell(ctx, install, t.TempDir(), ws, script)
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	for _, want := range []string{"has-rg", "has-headers", "target-writable", "home-closed", "cache-closed", "ws-writable", "net-closed"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("the agent's shell: no %s in\n%s", want, out)
		}
	}
	if _, err := os.Stat(filepath.Join(rust, "agent-target", "probe")); err != nil {
		t.Errorf("the write did not reach the agents' target folder: %v", err)
	}
}
