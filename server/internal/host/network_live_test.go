package host

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/buildytech/vibechat-desktop/server/internal/netpolicy"
)

// TestInstallToolLive runs the real host-side tools (network, bun, the tools jail) on a copy of a UI8Kit project:
// VIBECHAT_LIVE_INSTALL=<a folder with package.json and ui8kit.config.json>.
func TestInstallToolLive(t *testing.T) {
	src := os.Getenv("VIBECHAT_LIVE_INSTALL")
	if src == "" {
		t.Skip("set VIBECHAT_LIVE_INSTALL to a UI8Kit project folder")
	}
	dir := t.TempDir()
	for _, f := range []string{"package.json", "ui8kit.config.json"} {
		raw, err := os.ReadFile(filepath.Join(src, f))
		if err != nil {
			t.Fatal(err)
		}
		_ = os.WriteFile(filepath.Join(dir, f), raw, 0o644)
	}
	pol := netpolicy.Default()
	pol.Packages = []string{"zod"}
	facts := netpolicy.NoteFacts{UI8Kit: true, NPM: true}
	for _, req := range []string{"ui8kit add textarea", "bun add zod", "font ibm-plex-sans"} {
		argv, err := pol.Command(strings.Fields(req), facts)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		var out bytes.Buffer
		err = InstallTool(ctx, dir, argv, func(string) {}, &out)
		cancel()
		t.Logf("%s -> %v\n%s", strings.Join(argv, " "), err, out.String())
		if err != nil {
			t.Fatal(err)
		}
	}
	pkg, _ := os.ReadFile(filepath.Join(dir, "package.json"))
	for _, want := range []string{`"zod"`, `"@fontsource/ibm-plex-sans"`} {
		if !strings.Contains(string(pkg), want) {
			t.Fatalf("package.json lacks %s:\n%s", want, pkg)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "node_modules", "@fontsource", "ibm-plex-sans", "400.css")); err != nil {
		t.Fatal(err)
	}
	if m, _ := filepath.Glob(filepath.Join(dir, "src", "kit", "ui", "textarea", "*")); len(m) == 0 {
		t.Fatal("textarea not installed")
	}
}
