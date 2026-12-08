package credentials

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestLoadPrefersFilesAndEmptiesTheEnvironment(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix modes")
	}
	dir := t.TempDir()
	if err := Write(dir, "VIBECHAT_CLOUDRU_KEY", "from-file", -1, -1); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "VIBECHAT_LOOSE_KEY"), []byte("loose"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("VIBECHAT_CLOUDRU_KEY", "from-env")
	t.Setenv("VIBECHAT_OPENROUTER_KEY", "legacy-env")
	t.Setenv("PATH_LIKE", "kept")
	s, problems := Load("", filepath.Join(dir, "missing"), dir)
	if got := s.Getenv("VIBECHAT_CLOUDRU_KEY"); got != "from-file" {
		t.Fatalf("file key: %q", got)
	}
	if got := s.Getenv("VIBECHAT_OPENROUTER_KEY"); got != "legacy-env" {
		t.Fatalf("legacy key: %q", got)
	}
	if s.Getenv("VIBECHAT_LOOSE_KEY") != "" {
		t.Fatal("a world-readable credential was used")
	}
	if s.Getenv("PATH_LIKE") != "kept" {
		t.Fatal("other names come from the environment")
	}
	for _, n := range []string{"VIBECHAT_CLOUDRU_KEY", "VIBECHAT_OPENROUTER_KEY"} {
		if _, ok := os.LookupEnv(n); ok {
			t.Fatalf("%s is still in the environment", n)
		}
	}
	all := strings.Join(problems, "\n")
	if !strings.Contains(all, "VIBECHAT_LOOSE_KEY") || !strings.Contains(all, "VIBECHAT_OPENROUTER_KEY came from the environment") {
		t.Fatalf("problems: %s", all)
	}
	d := s.Describe()
	if strings.Contains(d, "from-file") || strings.Contains(d, "legacy-env") || !strings.Contains(d, "VIBECHAT_CLOUDRU_KEY (credentials)") {
		t.Fatalf("describe: %s", d)
	}
}

func TestParseEnvFile(t *testing.T) {
	got, err := ParseEnvFile([]byte("# keys\nexport VIBECHAT_A_KEY=\"x y\"\nVIBECHAT_B_KEY='z'\nOTHER=1\n\nVIBECHAT_EMPTY_KEY=\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got["VIBECHAT_A_KEY"] != "x y" || got["VIBECHAT_B_KEY"] != "z" {
		t.Fatalf("%v", got)
	}
	if _, err := ParseEnvFile([]byte("garbage\n")); err == nil {
		t.Fatal("no error")
	}
}
