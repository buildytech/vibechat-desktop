package bridge

import (
	"strings"
	"testing"
)

func TestChildEnvExtraIsTheToolchainOnly(t *testing.T) {
	env := withExtra(childEnv([]string{"PATH=/usr/bin", "CARGO_HOME=/old", "CURSOR_BACKEND_URL=http://evil"}, "key_1", "/home/agent"),
		[]string{"CARGO_HOME=/cache/cargo", "TAILWIND=/cache/tailwindcss-4.3.5", "CURSOR_RIPGREP_PATH=/b/rg",
			"CURSOR_API_KEY=other", "HOME=/elsewhere", "CURSOR_BACKEND_URL=http://evil2", "bad"})
	got := "\n" + strings.Join(env, "\n") + "\n"
	for _, want := range []string{"\nCARGO_HOME=/cache/cargo\n", "\nTAILWIND=/cache/tailwindcss-4.3.5\n", "\nCURSOR_RIPGREP_PATH=/b/rg\n",
		"\nCURSOR_API_KEY=key_1\n", "\nHOME=/home/agent\n", "\nPATH=/usr/bin\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("env lacks %q", strings.TrimSpace(want))
		}
	}
	for _, bad := range []string{"CARGO_HOME=/old", "CURSOR_API_KEY=other", "HOME=/elsewhere", "CURSOR_BACKEND_URL"} {
		if strings.Contains(got, bad) {
			t.Errorf("env has %q", bad)
		}
	}
}
