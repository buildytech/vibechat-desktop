package host

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/buildytech/vibechat-desktop/server/internal/codingagent"
	"github.com/buildytech/vibechat-desktop/server/internal/gitx"
)

func gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := gitx.Run(context.Background(), dir, args...)
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return out
}

func writeCommit(t *testing.T, dir, rel, content, msg string) {
	t.Helper()
	abs := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	gitOut(t, dir, "add", "--", rel)
	gitOut(t, dir, "commit", "-m", msg)
}

const svelteRule = "---\ndescription: Svelte components\nglobs: src/**/*.svelte\nalwaysApply: false\n---\nSVELTE-RULE-BODY\n"
const coreRule = "---\ndescription: Core\nalwaysApply: true\n---\nCORE-RULE-BODY\n"

func TestHostNotesFromTheProjectTree(t *testing.T) {
	e := newEnv(t, pinnedSeam(t), true)
	pid := mustProject(t, e, "h")["id"].(string)
	proj, _ := e.host.opts.Store.Project(pid)
	if !strings.Contains(e.host.hostNotes(proj), "no network") {
		t.Fatal("missing file must fall back to the default notes")
	}
	writeCommit(t, proj.Path, ".buildy/host-notes.md", "MY NOTES {{toolchain}}", "notes")
	if got := e.host.hostNotes(proj); got != "MY NOTES" {
		t.Fatalf("rendered %q (must not inject the network note when the placeholder is missing)", got)
	}
	if err := os.Remove(filepath.Join(proj.Path, ".buildy", "host-notes.md")); err != nil {
		t.Fatal(err)
	}
	gitOut(t, proj.Path, "add", "-u", "--", ".buildy/host-notes.md")
	gitOut(t, proj.Path, "commit", "-m", "remove notes")
	if !strings.Contains(e.host.hostNotes(proj), "no network") {
		t.Fatal("notes not back to the default after the file is removed")
	}
}

// One source, two runtimes: host notes and Pi's always-apply rules go in front of the message (no system prompt);
// a Pi chat also gets a glob rule as a skill folder.
func TestHarnessReachesEachRuntime(t *testing.T) {
	pi := newFakePi()
	e := newEnvAgents(t, pinnedSeam(t), true, codingagent.RuntimePi, []codingagent.Adapter{pi})
	pid := mustProject(t, e, "h")["id"].(string)
	proj, _ := e.host.opts.Store.Project(pid)
	writeCommit(t, proj.Path, ".cursor/rules/03-svelte.mdc", svelteRule, "svelte rule")
	writeCommit(t, proj.Path, ".cursor/rules/00-core.mdc", coreRule, "core rule")

	_, s := call(t, e.host, "POST", "/projects/"+pid+"/agent/sessions", nil)
	sid := s["session"].(map[string]any)["id"].(string)
	if code, out := call(t, e.host, "POST", "/projects/"+pid+"/agent/sessions/"+sid+"/messages", map[string]any{"text": "alpha", "modelId": "pi/gigachat"}); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	got := pi.full[len(pi.full)-1]
	if !strings.HasSuffix(got.Text, "\n\nalpha") {
		t.Fatalf("Pi text %q: the harness goes in front of the message", got.Text)
	}
	for _, want := range []string{"no network", "CORE-RULE-BODY"} {
		if !strings.Contains(got.Text, want) {
			t.Errorf("Pi prompt lacks %q", want)
		}
	}
	if strings.Contains(got.Text, "SVELTE-RULE-BODY") {
		t.Error("the glob rule is a skill, not prompt text")
	}
	sess, _ := e.host.opts.Store.Session(pid, sid)
	wt := sess.Worktree
	wantSkills := filepath.Join(wt, ".vibechat", "harness", "pi-skills")
	if len(got.SkillPaths) != 1 || got.SkillPaths[0] != wantSkills {
		t.Fatalf("skill paths %v", got.SkillPaths)
	}
	md, err := os.ReadFile(filepath.Join(wantSkills, "rule-03-svelte", "SKILL.md"))
	if err != nil || !strings.Contains(string(md), "SVELTE-RULE-BODY") || !strings.Contains(string(md), "Applies to files matching: src/**/*.svelte") {
		t.Fatalf("skill %q %v", md, err)
	}
	files := gitOut(t, proj.Path, "log", "--name-only", "--format=", "-n", "20")
	if strings.Contains(files, ".vibechat") {
		t.Fatalf("generated files were committed:\n%s", files)
	}

	// a Cursor chat of the same project
	cur, _ := e.host.opts.Store.Session(pid, sid)
	cur.ID, cur.Runtime, cur.Worktree, cur.Branch, cur.AgentID = "00000000000000000000000000000002", codingagent.RuntimeCursorSDK, "", "", ""
	if err := e.host.opts.Store.PutSession(cur); err != nil {
		t.Fatal(err)
	}
	if code, out := prompt(t, e, pid, cur.ID, "beta"); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	c := e.agent.full[len(e.agent.full)-1]
	if !strings.HasSuffix(c.Text, "\n\nbeta") || !strings.Contains(c.Text, "no network") {
		t.Fatalf("Cursor text %q", c.Text)
	}
	if strings.Contains(c.Text, "CORE-RULE-BODY") || strings.Contains(c.Text, "SVELTE-RULE-BODY") || len(c.SkillPaths) != 0 {
		t.Fatalf("Cursor reads project rules itself: %+v", c)
	}
}
