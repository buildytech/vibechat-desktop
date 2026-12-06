package host

import (
	"context"
	"net/http"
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

func findHarness(t *testing.T, list map[string]any, level, path string) map[string]any {
	t.Helper()
	for _, f := range list["files"].([]any) {
		m := f.(map[string]any)
		if m["level"] == level && m["path"] == path {
			return m
		}
	}
	return nil
}

func useOf(e map[string]any, runtime string) map[string]any {
	for _, u := range e["uses"].([]any) {
		if m := u.(map[string]any); m["runtime"] == runtime {
			return m
		}
	}
	return nil
}

const svelteRule = "---\ndescription: Svelte components\nglobs: src/**/*.svelte\nalwaysApply: false\n---\nSVELTE-RULE-BODY\n"
const coreRule = "---\ndescription: Core\nalwaysApply: true\n---\nCORE-RULE-BODY\n"

// The three levels: repo files are committed, private ones stay on disk and out of git (a host-managed .gitignore
// block), system ones never enter the project; a file moves between levels and every project change is a commit.
func TestHarnessLevelsAndCommits(t *testing.T) {
	e := newEnv(t, pinnedSeam(t), true)
	pid := mustProject(t, e, "h")["id"].(string)
	proj, _ := e.host.opts.Store.Project(pid)
	base := "/projects/" + pid + "/harness"

	code, list := call(t, e.host, "GET", base, nil)
	if code != 200 || findHarness(t, list, "repo", "AGENTS.md") == nil {
		t.Fatalf("%d %v", code, list)
	}
	notes := findHarness(t, list, "system", ".buildy/host-notes.md")
	if notes == nil || notes["default"] != true {
		t.Fatalf("host notes: %v", notes)
	}
	if lv := list["levels"].([]any); len(lv) != 3 {
		t.Fatalf("levels %v", lv)
	}

	// repo: written and committed
	code, out := call(t, e.host, "PUT", base+"/file", map[string]any{"path": ".cursor/rules/03-svelte.mdc", "level": "repo", "content": svelteRule})
	if code != 200 || out["commit"] == nil {
		t.Fatalf("%d %v", code, out)
	}
	if log := gitOut(t, proj.Path, "log", "-1", "--format=%s"); log != "Harness: .cursor/rules/03-svelte.mdc" {
		t.Fatalf("last commit %q", log)
	}
	f := out["file"].(map[string]any)
	if f["rule"].(map[string]any)["globs"].([]any)[0] != "src/**/*.svelte" {
		t.Fatalf("rule %v", f["rule"])
	}
	if u := useOf(f, "cursor-sdk"); u["mode"] != "native" {
		t.Fatalf("cursor %v", u)
	}
	if u := useOf(f, "pi"); u["mode"] != "skill" || u["skill"] != "rule-03-svelte" {
		t.Fatalf("pi %v", u)
	}

	// private: on disk, ignored, untracked, nothing left to commit
	code, out = call(t, e.host, "PUT", base+"/file", map[string]any{"path": "CLAUDE.md", "level": "private", "content": "PRIVATE-CLAUDE"})
	if code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	if b, _ := os.ReadFile(filepath.Join(proj.Path, "CLAUDE.md")); string(b) != "PRIVATE-CLAUDE" {
		t.Fatal("private file not on disk")
	}
	gi, _ := os.ReadFile(filepath.Join(proj.Path, ".gitignore"))
	if !strings.Contains(string(gi), "\n/CLAUDE.md\n") {
		t.Fatalf(".gitignore %q", gi)
	}
	if tracked := gitOut(t, proj.Path, "ls-files", "CLAUDE.md"); tracked != "" {
		t.Fatal("private file is tracked")
	}
	if st := gitOut(t, proj.Path, "status", "--porcelain"); st != "" {
		t.Fatalf("dirty: %q", st)
	}
	// the same path at repo level is refused while it is private
	if code, _ := call(t, e.host, "PUT", base+"/file", map[string]any{"path": "CLAUDE.md", "level": "repo", "content": "x"}); code != http.StatusConflict {
		t.Fatalf("repo over private: %d", code)
	}

	// repo -> private -> repo
	if code, out := call(t, e.host, "POST", base+"/level", map[string]any{"path": "AGENTS.md", "from": "repo", "to": "private"}); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	if gitOut(t, proj.Path, "ls-files", "AGENTS.md") != "" {
		t.Fatal("AGENTS.md still tracked")
	}
	if _, err := os.Stat(filepath.Join(proj.Path, "AGENTS.md")); err != nil {
		t.Fatal("AGENTS.md left the disk")
	}
	if code, _ := call(t, e.host, "POST", base+"/level", map[string]any{"path": "AGENTS.md", "from": "private", "to": "repo"}); code != 200 {
		t.Fatal(code)
	}
	if gitOut(t, proj.Path, "ls-files", "AGENTS.md") != "AGENTS.md" {
		t.Fatal("AGENTS.md not tracked again")
	}

	// repo -> system: out of the project, kept by the host, still listed
	if code, out := call(t, e.host, "POST", base+"/level", map[string]any{"path": ".cursor/rules/03-svelte.mdc", "from": "repo", "to": "system"}); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	if _, err := os.Stat(filepath.Join(proj.Path, ".cursor/rules/03-svelte.mdc")); err == nil {
		t.Fatal("system file left in the project")
	}
	code, rd := call(t, e.host, "GET", base+"/file?path=.cursor/rules/03-svelte.mdc&level=system", nil)
	if code != 200 || rd["content"] != svelteRule {
		t.Fatalf("%d %v", code, rd)
	}
	if code, _ := call(t, e.host, "GET", base+"/file?path=.cursor/rules/03-svelte.mdc&level=repo", nil); code != 404 {
		t.Fatalf("repo copy: %d", code)
	}

	// the host notes: edit, then delete = back to the default
	if code, _ := call(t, e.host, "PUT", base+"/file", map[string]any{"path": ".buildy/host-notes.md", "level": "system", "content": "MY NOTES {{toolchain}}"}); code != 200 {
		t.Fatal(code)
	}
	_, list = call(t, e.host, "GET", base, nil)
	if n := findHarness(t, list, "system", ".buildy/host-notes.md"); n["default"] == true {
		t.Fatal("edited notes still default")
	}
	if got := e.host.hostNotes(proj); got != "MY NOTES" {
		t.Fatalf("rendered %q (must not inject the network note when {{network}} is missing)", got)
	}
	if code, _ := call(t, e.host, "POST", base+"/delete", map[string]any{"path": ".buildy/host-notes.md", "level": "system"}); code != 200 {
		t.Fatal(code)
	}
	if !strings.Contains(e.host.hostNotes(proj), "no network") {
		t.Fatal("notes not back to the default")
	}

	// delete a private file: gone from disk and from .gitignore
	if code, _ := call(t, e.host, "POST", base+"/delete", map[string]any{"path": "CLAUDE.md", "level": "private"}); code != 200 {
		t.Fatal(code)
	}
	if gi, _ := os.ReadFile(filepath.Join(proj.Path, ".gitignore")); strings.Contains(string(gi), "CLAUDE.md") {
		t.Fatalf(".gitignore %q", gi)
	}

	// refusals
	for _, c := range []struct {
		body map[string]any
		code int
	}{
		{map[string]any{"path": ".cursor/hooks.json", "level": "repo", "content": "{}"}, 400},
		{map[string]any{"path": "src/app.ts", "level": "repo", "content": "x"}, 400},
		{map[string]any{"path": "../x.md", "level": "system", "content": "x"}, 400},
		{map[string]any{"path": ".buildy/host-notes.md", "level": "repo", "content": "x"}, 400},
		{map[string]any{"path": "AGENTS.md", "level": "manual", "content": "x"}, 400},
		{map[string]any{"path": ".buildy/brief.json", "level": "repo", "content": "not json"}, 422},
	} {
		if code, out := call(t, e.host, "PUT", base+"/file", c.body); code != c.code {
			t.Errorf("%v: %d %v, want %d", c.body, code, out, c.code)
		}
	}
}

// One source, two runtimes: a Cursor chat gets the host notes and the system files in front of the message (it reads
// the project's rules itself); a Pi chat gets them in its system prompt and the glob rule as a skill folder.
func TestHarnessReachesEachRuntime(t *testing.T) {
	pi := newFakePi()
	e := newEnvAgents(t, pinnedSeam(t), true, codingagent.RuntimePi, []codingagent.Adapter{pi})
	pid := mustProject(t, e, "h")["id"].(string)
	base := "/projects/" + pid + "/harness"
	for _, b := range []map[string]any{
		{"path": ".cursor/rules/03-svelte.mdc", "level": "repo", "content": svelteRule},
		{"path": ".cursor/rules/00-core.mdc", "level": "repo", "content": coreRule},
		{"path": ".buildy/me.md", "level": "private", "content": "MY-PRIVATE-NOTES"},
		{"path": "HOST.md", "level": "system", "content": "SYSTEM-INSTRUCTIONS"},
	} {
		if code, out := call(t, e.host, "PUT", base+"/file", b); code != 200 {
			t.Fatalf("%v: %d %v", b, code, out)
		}
	}

	_, s := call(t, e.host, "POST", "/projects/"+pid+"/agent/sessions", nil)
	sid := s["session"].(map[string]any)["id"].(string)
	if code, out := call(t, e.host, "POST", "/projects/"+pid+"/agent/sessions/"+sid+"/messages", map[string]any{"text": "alpha", "modelId": "pi/gigachat"}); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	got := pi.full[len(pi.full)-1]
	if got.Text != "alpha" {
		t.Fatalf("Pi text %q: the harness goes to the system prompt", got.Text)
	}
	for _, want := range []string{"no network", "CORE-RULE-BODY", "SYSTEM-INSTRUCTIONS"} {
		if !strings.Contains(got.SystemAppend, want) {
			t.Errorf("Pi system prompt lacks %q", want)
		}
	}
	if strings.Contains(got.SystemAppend, "SVELTE-RULE-BODY") {
		t.Error("the glob rule is a skill, not system prompt text")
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
	if b, _ := os.ReadFile(filepath.Join(wt, ".buildy", "me.md")); string(b) != "MY-PRIVATE-NOTES" {
		t.Fatal("the private file did not reach the worktree")
	}
	proj, _ := e.host.opts.Store.Project(pid)
	files := gitOut(t, proj.Path, "log", "--name-only", "--format=", "-n", "20")
	if strings.Contains(files, ".vibechat") || strings.Contains(files, ".buildy/me.md") {
		t.Fatalf("generated or private files were committed:\n%s", files)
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
	if !strings.HasSuffix(c.Text, "\n\nbeta") || !strings.Contains(c.Text, "SYSTEM-INSTRUCTIONS") || !strings.Contains(c.Text, "no network") {
		t.Fatalf("Cursor text %q", c.Text)
	}
	if strings.Contains(c.Text, "CORE-RULE-BODY") || strings.Contains(c.Text, "SVELTE-RULE-BODY") || c.SystemAppend != "" || len(c.SkillPaths) != 0 {
		t.Fatalf("Cursor reads project rules itself: %+v", c)
	}

	// the plan route shows the same mapping
	code, plan := call(t, e.host, "GET", base+"/plan?runtime=pi", nil)
	if code != 200 || !strings.Contains(plan["systemAppend"].(string), "CORE-RULE-BODY") || len(plan["skills"].([]any)) != 1 {
		t.Fatalf("%d %v", code, plan)
	}
	if code, _ := call(t, e.host, "GET", base+"/plan?runtime=nope", nil); code != 400 {
		t.Fatal(code)
	}
}
