package pi

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The harness reaches Pi as explicit --skill flags (verified against Pi 1.7.0: --no-skills stops discovery only,
// --skill paths still load). Host notes and always-apply rules are not a system prompt.
func TestArgsCarryTheHarness(t *testing.T) {
	a := args("/pi/cli.js", "/a", "/s", "h", "m", []string{"/w/.cursor/skills", "/w/.vibechat/harness/pi-skills"})
	got := strings.Join(a, " ")
	for _, want := range []string{"--no-skills", "--no-approve", "--skill /w/.cursor/skills --skill /w/.vibechat/harness/pi-skills"} {
		if !strings.Contains(got, want) {
			t.Errorf("argv misses %q: %s", want, got)
		}
	}
	if strings.Contains(got, "--append-system-prompt") {
		t.Fatalf("no system prompt flag: %s", got)
	}
	plain := strings.Join(args("/pi/cli.js", "/a", "/s", "h", "m", nil), " ")
	if strings.Contains(plain, "--skill ") || strings.Contains(plain, "--append-system-prompt") {
		t.Fatalf("no harness, no flags: %s", plain)
	}
}

func TestSkillPathsStayInTheWorkFolder(t *testing.T) {
	cwd := t.TempDir()
	in := filepath.Join(cwd, ".cursor", "skills")
	if err := os.MkdirAll(in, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	got := skillPaths(cwd, []string{in, filepath.Join(cwd, "missing"), outside, cwd, filepath.Join(cwd, "..")})
	if len(got) != 1 || got[0] != in {
		t.Fatalf("%v", got)
	}
}
