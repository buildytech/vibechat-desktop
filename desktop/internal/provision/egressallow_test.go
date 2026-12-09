package provision

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestEgressAllowScript(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("bash on a Linux host")
	}
	dir := t.TempDir()
	etc := filepath.Join(dir, "etc")
	_ = os.MkdirAll(etc, 0o755)
	_ = os.WriteFile(filepath.Join(etc, "egress.domains"), []byte("# list\napi.cursor.com\ngitverse.ru\n"), 0o644)
	apply := filepath.Join(dir, "apply")
	_ = os.WriteFile(apply, []byte("#!/bin/bash\necho applied\n"), 0o755)
	script := filepath.Join(dir, "allow")
	_ = os.WriteFile(script, []byte(EgressAllowScript), 0o755)
	run := func(stdin string) (string, error) {
		cmd := exec.Command("bash", script)
		cmd.Env = append(os.Environ(), "VIBECHAT_EGRESS_ETC="+etc, "VIBECHAT_EGRESS_APPLY="+apply)
		cmd.Stdin = strings.NewReader(stdin)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	out, err := run("gitverse.ru\napi.gitverse.ru\nngw.devices.sberbank.ru:9443\n")
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	added, already := ParseEgressAllowOutput(out)
	if strings.Join(added, " ") != "api.gitverse.ru ngw.devices.sberbank.ru:9443" || strings.Join(already, " ") != "gitverse.ru" || !strings.Contains(out, "applied") {
		t.Fatalf("out %q added %v already %v", out, added, already)
	}
	b, _ := os.ReadFile(filepath.Join(etc, "egress.domains"))
	if string(b) != "# list\napi.cursor.com\ngitverse.ru\napi.gitverse.ru\nngw.devices.sberbank.ru:9443\n" {
		t.Fatalf("domains %q", b)
	}
	if out, err := run("bad host;rm\n"); err == nil {
		t.Fatalf("a bad line was accepted: %s", out)
	}
	b2, _ := os.ReadFile(filepath.Join(etc, "egress.domains"))
	if string(b2) != string(b) {
		t.Fatal("a bad line changed the list")
	}
}

func TestValidEgressLine(t *testing.T) {
	for s, want := range map[string]bool{"gitverse.ru": true, "api.gitverse.ru": true, "h.example:9443": true, "-bad.com": false, "a b.com": false, "x.com:0": false, "UPPER.com": false, "$(x).com": false} {
		if ValidEgressLine(s) != want {
			t.Errorf("%q: want %v", s, want)
		}
	}
}
