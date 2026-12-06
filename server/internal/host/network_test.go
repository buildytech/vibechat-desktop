package host

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/buildytech/vibechat-desktop/server/internal/netpolicy"
	"github.com/buildytech/vibechat-desktop/server/internal/sandbox"
)

// afterNetworkNote is the prompt without the network note every run starts with (netpolicy.Note).
func afterNetworkNote(t *testing.T, prompt string) string {
	t.Helper()
	if !strings.HasPrefix(prompt, "[VibeChat host note] Network: ") {
		t.Fatalf("the prompt does not start with the network note: %q", prompt)
	}
	_, rest, _ := strings.Cut(prompt, "\n\n")
	return rest
}

func TestNetworkSettingRoutes(t *testing.T) {
	e := newEnv(t, pinnedSeam(t), true)
	pid := mustProject(t, e, "net")["id"].(string)
	code, out := call(t, e.host, "GET", "/projects/"+pid+"/network", nil)
	pol := out["policy"].(map[string]any)
	if code != 200 || pol["mode"] != "closed" || out["ui8kitCli"] != netpolicy.UI8KitCLI || out["limits"] == nil {
		t.Fatalf("%d %v", code, out)
	}
	rts := out["runtimes"].([]any)
	if len(rts) != 1 || rts[0].(map[string]any)["perHostFilter"] != true {
		t.Fatalf("runtimes %v", rts)
	}
	if code, out := call(t, e.host, "PUT", "/projects/"+pid+"/network", map[string]any{"mode": "allowlist", "hosts": []string{}}); code != 400 || !strings.Contains(out["error"].(string), "host") {
		t.Fatalf("allowlist without hosts: %d %v", code, out)
	}
	code, out = call(t, e.host, "PUT", "/projects/"+pid+"/network", map[string]any{"mode": "allowlist", "hosts": []string{"Registry.npmjs.org"},
		"packages": []string{"zod"}, "fonts": []string{"inter"}, "tools": map[string]bool{"ui8kit": true, "bunAdd": true, "fonts": false}})
	pol = out["policy"].(map[string]any)
	if code != 200 || pol["mode"] != "allowlist" || pol["hosts"].([]any)[0] != "registry.npmjs.org" || pol["tools"].(map[string]any)["fonts"] != false {
		t.Fatalf("%d %v", code, out)
	}
	if got := e.host.opts.Store.Network(pid); got.Mode != netpolicy.Allowlist || !got.AllowsPackage("zod") {
		t.Fatalf("stored %+v", got)
	}
	if code, _ := call(t, e.host, "PUT", "/projects/nope/network", map[string]any{"mode": "open"}); code != 404 {
		t.Fatal(code)
	}
	// deleting the project drops its setting
	if code, _ := call(t, e.host, "POST", "/projects/"+pid+"/delete", map[string]any{"confirmName": "net"}); code >= 300 {
		t.Fatal(code)
	}
	if got := e.host.opts.Store.Network(pid); got.Mode != netpolicy.Closed {
		t.Fatalf("setting kept after delete: %+v", got)
	}
}

func TestRunGetsTheProjectNetwork(t *testing.T) {
	e := newEnv(t, pinnedSeam(t), true)
	pid := mustProject(t, e, "net")["id"].(string)
	if code, _ := call(t, e.host, "PUT", "/projects/"+pid+"/network", map[string]any{"mode": "open", "packages": []string{"zod"}, "fonts": []string{"*"},
		"tools": map[string]bool{"ui8kit": true, "bunAdd": true, "fonts": true}}); code != 200 {
		t.Fatal(code)
	}
	_, s := call(t, e.host, "POST", "/projects/"+pid+"/agent/sessions", nil)
	if code, out := prompt(t, e, pid, s["session"].(map[string]any)["id"].(string), "alpha"); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	if len(e.agent.nets) != 1 || e.agent.nets[0].Mode != netpolicy.Open {
		t.Fatalf("OpenRequest.Network %+v", e.agent.nets)
	}
	last := e.agent.prompts[len(e.agent.prompts)-1]
	if !strings.Contains(last, "network is open") || afterNetworkNote(t, last) != "alpha" {
		t.Fatalf("prompt %q", last)
	}
	cwd := e.agent.cwds[0]
	if m := sandbox.WorkspaceMode(cwd); m != netpolicy.Open {
		t.Fatalf("workspace sandbox.json: %s", m)
	}
	if st, err := os.Stat(filepath.Join(cwd, netpolicy.InstallScript)); err != nil || st.Mode()&0o100 == 0 {
		t.Fatalf("install helper: %v", err)
	}
	proj, _ := e.host.opts.Store.Project(pid)
	files, _ := exec.Command("git", "-C", proj.Path, "ls-files").Output()
	if strings.Contains(string(files), ".cursor") || strings.Contains(string(files), ".vibechat") {
		t.Fatalf("network files were committed:\n%s", files)
	}
}

func TestTrackedWorkspaceSandboxStopsTheRun(t *testing.T) {
	e := newEnv(t, pinnedSeam(t), false)
	pid := mustProject(t, e, "net")["id"].(string)
	proj, _ := e.host.opts.Store.Project(pid)
	_ = os.MkdirAll(filepath.Join(proj.Path, ".cursor"), 0o755)
	_ = os.WriteFile(filepath.Join(proj.Path, ".cursor", "sandbox.json"), []byte(`{"networkPolicy":{"default":"allow"}}`), 0o644)
	for _, args := range [][]string{{"add", "-f", ".cursor/sandbox.json"}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "sneak"}} {
		if out, err := exec.Command("git", append([]string{"-C", proj.Path}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	_, s := call(t, e.host, "POST", "/projects/"+pid+"/agent/sessions", nil)
	code, out := prompt(t, e, pid, s["session"].(map[string]any)["id"].(string), "alpha")
	if code != 409 || !strings.Contains(out["error"].(string), ".cursor/sandbox.json") {
		t.Fatalf("%d %v", code, out)
	}
}

// The agent's helper and the host's watcher, end to end during a run: an allowed request runs the tool (stubbed) in
// the work folder, a refused one answers why with exit code 2.
func TestInstallHelperRoundTrip(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	oldEvery, oldTool := installEvery, InstallTool
	installEvery = 20 * time.Millisecond
	var ran [][]string
	InstallTool = func(_ context.Context, dir string, argv []string, _ func(string), out *bytes.Buffer) error {
		ran = append(ran, argv)
		if argv[2] == "broken" {
			out.WriteString("404 Not Found\n")
			return errors.New("exit status 1")
		}
		out.WriteString("installed in " + filepath.Base(dir) + "\n")
		return nil
	}
	t.Cleanup(func() { installEvery, InstallTool = oldEvery, oldTool })

	e := newEnv(t, pinnedSeam(t), true)
	pid := mustProject(t, e, "net")["id"].(string)
	if code, _ := call(t, e.host, "PUT", "/projects/"+pid+"/network", map[string]any{"mode": "closed", "packages": []string{"zod", "broken"},
		"fonts": []string{"*"}, "tools": map[string]bool{"ui8kit": true, "bunAdd": true, "fonts": true}}); code != 200 {
		t.Fatal(code)
	}
	_, s := call(t, e.host, "POST", "/projects/"+pid+"/agent/sessions", nil)
	sid := s["session"].(map[string]any)["id"].(string)
	done := make(chan int, 1)
	go func() { code, _ := prompt(t, e, pid, sid, "hold-install"); done <- code }()
	var cwd string
	for i := 0; i < 200 && cwd == ""; i++ {
		e.agent.mu.Lock()
		if len(e.agent.cwds) > 0 {
			cwd = e.agent.cwds[0]
		}
		e.agent.mu.Unlock()
		time.Sleep(10 * time.Millisecond)
	}
	if cwd == "" {
		t.Fatal("the run did not start")
	}
	helper := func(args ...string) (string, int) {
		cmd := exec.Command("sh", append([]string{netpolicy.InstallScript}, args...)...)
		cmd.Dir = cwd
		out, err := cmd.CombinedOutput()
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return string(out), ee.ExitCode()
		}
		if err != nil {
			t.Fatal(err)
		}
		return string(out), 0
	}
	if out, code := helper("bun", "add", "zod"); code != 0 || !strings.Contains(out, "installed in "+filepath.Base(cwd)) || !strings.Contains(out, "done") {
		t.Fatalf("allowed: %d %q", code, out)
	}
	if out, code := helper("font", "ibm-plex-sans", "--variable"); code != 0 || !strings.Contains(out, "@fontsource-variable/ibm-plex-sans") {
		t.Fatalf("font: %d %q", code, out)
	}
	if out, code := helper("bun", "add", "left-pad"); code != 2 || !strings.Contains(out, "allowlist") {
		t.Fatalf("refused: %d %q", code, out)
	}
	if out, code := helper("bun", "add", "broken"); code != 1 || !strings.Contains(out, "404 Not Found") {
		t.Fatalf("failed tool: %d %q", code, out)
	}
	if out, code := helper("bun", "add", "zod;rm -rf /"); code == 0 || len(ran) != 3 {
		t.Fatalf("shell characters: %d %q, ran %v", code, out, ran)
	}
	close(e.agent.gate("hold-install"))
	if code := <-done; code != 200 {
		t.Fatal(code)
	}
	if left, _ := filepath.Glob(filepath.Join(cwd, ".vibechat", "install", "*.request.json")); len(left) != 0 {
		t.Fatalf("requests left: %v", left)
	}
}
