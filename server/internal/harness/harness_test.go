package harness

import (
	"strings"
	"testing"
)

func TestCleanPath(t *testing.T) {
	ok := map[string]Kind{
		"AGENTS.md":                         KindAgents,
		"CLAUDE.md":                         KindAgents,
		"NOTES.md":                          KindDoc,
		".cursor/rules/00-core.mdc":         KindRule,
		".cursor/rules/ui/forms.mdc":        KindRule,
		".cursor/skills/kit/SKILL.md":       KindSkill,
		".buildy/brief.json":                KindBrief,
		".buildy/host-notes.md":             KindNotes,
		".buildy/notes/personal.md":         KindDoc,
		`.cursor\rules\windows-slashes.mdc`: KindRule,
	}
	for p, want := range ok {
		if _, k, err := CleanPath(p); err != nil || k != want {
			t.Errorf("%q: %q %v, want %q", p, k, err, want)
		}
	}
	for _, p := range []string{"", "/AGENTS.md", "../AGENTS.md", ".cursor/hooks.json", ".cursor/sandbox.json", ".cursor/mcp.json",
		"src/app.ts", ".git/config", ".vibechat/x.md", ".cursor/rules/../hooks.json", ".cursor/skills/a/b/SKILL.md",
		".cursor/rules/x.md", "docs/a.md", ".buildy/.hidden.md", "a\x00.md"} {
		if _, _, err := CleanPath(p); err == nil {
			t.Errorf("%q accepted", p)
		}
	}
	if AllowedAt(KindNotes, LevelRepo) || !AllowedAt(KindNotes, LevelSystem) || !AllowedAt(KindRule, LevelPrivate) {
		t.Fatal("AllowedAt")
	}
}

func TestLevels(t *testing.T) {
	for _, s := range []string{"repo", "private", "system"} {
		if _, ok := ParseLevel(s); !ok {
			t.Errorf("%s not served", s)
		}
	}
	if _, ok := ParseLevel("manual"); ok {
		t.Error("manual is not implemented yet")
	}
	if !LevelRepo.InProject() || !LevelPrivate.InProject() || LevelSystem.InProject() {
		t.Fatal("InProject")
	}
}

func TestParseRule(t *testing.T) {
	cases := []struct {
		src  string
		want Rule
		mode string
	}{
		{"---\ndescription: Core\nalwaysApply: true\n---\nbody", Rule{Description: "Core", AlwaysApply: true, Globs: []string{}}, "always"},
		{"---\ndescription: Svelte\nglobs: src/**/*.svelte, src/**/*.ts\nalwaysApply: false\n---\nbody", Rule{Description: "Svelte", Globs: []string{"src/**/*.svelte", "src/**/*.ts"}}, "globs"},
		{"---\nglobs: [\"*.css\", '*.scss']\n---\nbody", Rule{Globs: []string{"*.css", "*.scss"}}, "globs"},
		{"---\nglobs:\n  - a/*.go\n  - b/*.go\n---\nbody", Rule{Globs: []string{"a/*.go", "b/*.go"}}, "globs"},
		{"---\ndescription: \"When writing tests\"\nglobs:\nalwaysApply: false\n---\nbody", Rule{Description: "When writing tests", Globs: []string{}}, "description"},
		{"no frontmatter", Rule{Globs: []string{}}, "manual"},
	}
	for _, c := range cases {
		got, body := ParseRule(c.src)
		if got.Description != c.want.Description || got.AlwaysApply != c.want.AlwaysApply || strings.Join(got.Globs, "|") != strings.Join(c.want.Globs, "|") {
			t.Errorf("%q: %+v, want %+v", c.src, got, c.want)
		}
		if got.Mode() != c.mode {
			t.Errorf("%q: mode %s, want %s", c.src, got.Mode(), c.mode)
		}
		if c.src != "no frontmatter" && body != "body" {
			t.Errorf("%q: body %q", c.src, body)
		}
	}
}

func TestRuleToSkill(t *testing.T) {
	src := "---\ndescription: Svelte components\nglobs: src/**/*.svelte\nalwaysApply: false\n---\n# Svelte\nUse kit primitives.\n"
	name, md, ok := RuleToSkill(".cursor/rules/ui/03-Svelte.mdc", LevelRepo, src)
	if !ok || name != "rule-ui-03-svelte" {
		t.Fatalf("%v %q", ok, name)
	}
	s, body := ParseSkill(md)
	if s.Name != name || !strings.Contains(s.Description, "Svelte components.") || !strings.Contains(s.Description, "Applies to files matching: src/**/*.svelte") {
		t.Fatalf("skill %+v", s)
	}
	if !strings.Contains(body, "Use kit primitives.") || !strings.Contains(body, ".cursor/rules/ui/03-Svelte.mdc") {
		t.Fatalf("body %q", body)
	}
	if n := RuleSkillName(".cursor/rules/x.mdc", LevelSystem); n != "host-rule-x" {
		t.Fatal(n)
	}
	if _, _, ok := RuleToSkill(".cursor/rules/a.mdc", LevelRepo, "---\nalwaysApply: true\n---\nx"); ok {
		t.Fatal("an always rule is not a skill")
	}
	if _, _, ok := RuleToSkill(".cursor/rules/a.mdc", LevelRepo, "plain"); ok {
		t.Fatal("a manual rule is not a skill")
	}
	long := RuleSkillDescription("a.mdc", Rule{Description: strings.Repeat("x ", 900), Globs: []string{"*"}})
	if len(long) > maxDescription+3 {
		t.Fatalf("description %d bytes", len(long))
	}
	if SkillName("Ünïcode Rule!!") != "n-code-rule" || SkillName("---") != "rule" {
		t.Fatal(SkillName("Ünïcode Rule!!"))
	}
}

var sample = []File{
	{Path: "AGENTS.md", Level: LevelRepo, Content: "# Agents"},
	{Path: "CLAUDE.md", Level: LevelPrivate, Content: "# Claude private"},
	{Path: ".cursor/rules/00-core.mdc", Level: LevelRepo, Content: "---\ndescription: Core\nalwaysApply: true\n---\nCORE-RULE"},
	{Path: ".cursor/rules/03-svelte.mdc", Level: LevelRepo, Content: "---\ndescription: Svelte\nglobs: src/**/*.svelte\n---\nSVELTE-RULE"},
	{Path: ".cursor/rules/09-manual.mdc", Level: LevelRepo, Content: "MANUAL-RULE"},
	{Path: ".cursor/skills/kit/SKILL.md", Level: LevelRepo, Content: "---\nname: kit\ndescription: Kit skill\n---\nKIT"},
	{Path: ".buildy/brief.json", Level: LevelRepo, Content: "{}"},
	{Path: ".buildy/host-notes.md", Level: LevelSystem, Content: "x"},
	{Path: "HOST.md", Level: LevelSystem, Content: "SYSTEM-DOC"},
	{Path: ".cursor/rules/sys-always.mdc", Level: LevelSystem, Content: "---\nalwaysApply: true\n---\nSYS-ALWAYS"},
	{Path: ".cursor/rules/sys-forms.mdc", Level: LevelSystem, Content: "---\ndescription: Forms\nglobs: src/forms/**\n---\nSYS-FORMS"},
	{Path: ".cursor/skills/sys/SKILL.md", Level: LevelSystem, Content: "---\nname: sys\ndescription: System skill\n---\nSYS-SKILL"},
}

func generated(pl Plan, p string) (string, bool) {
	for _, g := range pl.Files {
		if g.Path == p {
			return g.Content, true
		}
	}
	return "", false
}

func TestBuildCursor(t *testing.T) {
	pl := Build(RuntimeCursor, sample, "NOTES")
	if pl.SystemAppend != "" || len(pl.SkillDirs) != 0 {
		t.Fatalf("cursor got Pi fields: %+v", pl)
	}
	if !strings.HasPrefix(pl.Prefix, "NOTES\n\n") || !strings.Contains(pl.Prefix, "SYSTEM-DOC") || !strings.Contains(pl.Prefix, "SYS-ALWAYS") {
		t.Fatalf("prefix %q", pl.Prefix)
	}
	for _, s := range []string{"CORE-RULE", "SVELTE-RULE", "# Agents", "Claude private", "KIT"} {
		if strings.Contains(pl.Prefix, s) {
			t.Errorf("Cursor reads %q itself, it must not be in the prefix", s)
		}
	}
	if !strings.Contains(pl.Prefix, GenDir+"/system/.cursor/rules/sys-forms.mdc: Forms. Applies to files matching: src/forms/**") ||
		!strings.Contains(pl.Prefix, GenDir+"/system/.cursor/skills/sys/SKILL.md: skill sys. System skill") {
		t.Fatalf("listing missing: %q", pl.Prefix)
	}
	if _, ok := generated(pl, GenDir+"/system/.cursor/rules/sys-forms.mdc"); !ok {
		t.Fatal("system glob rule not written for Cursor")
	}
	want := map[string]string{
		"repo:.cursor/rules/00-core.mdc": UseNative, "repo:.cursor/rules/03-svelte.mdc": UseNative, "private:CLAUDE.md": UseNative,
		"system:HOST.md": UsePrompt, "system:.buildy/host-notes.md": UsePrompt, "repo:.buildy/brief.json": UseFile,
	}
	for k, m := range want {
		if pl.Uses[k].Mode != m {
			t.Errorf("%s: %s, want %s", k, pl.Uses[k].Mode, m)
		}
	}
}

func TestBuildPi(t *testing.T) {
	pl := Build(RuntimePi, sample, "NOTES")
	if pl.Prefix != "" {
		t.Fatalf("Pi prefix %q: notes go to the system prompt", pl.Prefix)
	}
	for _, s := range []string{"NOTES", "CORE-RULE", "SYSTEM-DOC", "SYS-ALWAYS"} {
		if !strings.Contains(pl.SystemAppend, s) {
			t.Errorf("system prompt misses %q", s)
		}
	}
	for _, s := range []string{"SVELTE-RULE", "MANUAL-RULE", "# Agents", "SYS-FORMS", "KIT", "Claude private"} {
		if strings.Contains(pl.SystemAppend, s) {
			t.Errorf("system prompt has %q", s)
		}
	}
	if strings.Join(pl.SkillDirs, ",") != ".cursor/skills,"+GenDir+"/pi-skills" {
		t.Fatalf("skill dirs %v", pl.SkillDirs)
	}
	md, ok := generated(pl, GenDir+"/pi-skills/rule-03-svelte/SKILL.md")
	if !ok || !strings.Contains(md, "SVELTE-RULE") || !strings.Contains(md, "src/**/*.svelte") {
		t.Fatalf("glob rule skill: %q", md)
	}
	if _, ok := generated(pl, GenDir+"/pi-skills/host-rule-sys-forms/SKILL.md"); !ok {
		t.Fatal("system glob rule skill missing")
	}
	if _, ok := generated(pl, GenDir+"/pi-skills/sys/SKILL.md"); !ok {
		t.Fatal("system skill missing")
	}
	want := map[string]Use{
		"repo:.cursor/rules/00-core.mdc":   {Mode: UseSystem},
		"repo:.cursor/rules/03-svelte.mdc": {Mode: UseSkill, Skill: "rule-03-svelte"},
		"repo:.cursor/rules/09-manual.mdc": {Mode: UseNone},
		"repo:.cursor/skills/kit/SKILL.md": {Mode: UseSkill, Skill: "kit"},
		"repo:AGENTS.md":                   {Mode: UseNative},
		"private:CLAUDE.md":                {Mode: UseNone},
		"system:.buildy/host-notes.md":     {Mode: UseSystem},
	}
	for k, w := range want {
		if got := pl.Uses[k]; got.Mode != w.Mode || (w.Skill != "" && got.Skill != w.Skill) {
			t.Errorf("%s: %+v, want %+v", k, got, w)
		}
	}
	if pl.Uses["private:CLAUDE.md"].Note != "skipped: AGENTS.md present" {
		t.Fatalf("CLAUDE.md note: %+v", pl.Uses["private:CLAUDE.md"])
	}
	names := map[string]bool{}
	for _, s := range pl.Skills {
		names[s.Name] = true
	}
	for _, n := range []string{"rule-03-svelte", "host-rule-sys-forms", "sys", "kit"} {
		if !names[n] {
			t.Errorf("skill %s not listed", n)
		}
	}
	// Without AGENTS.md Pi reads CLAUDE.md itself.
	only := Build(RuntimePi, []File{{Path: "CLAUDE.md", Level: LevelRepo, Content: "C"}}, "")
	if only.Uses["repo:CLAUDE.md"].Mode != UseNative || only.SystemAppend != "" || len(only.SkillDirs) != 0 {
		t.Fatalf("%+v", only)
	}
}

const oldDevNote = "[VibeChat host note] The preview is built by the host from the project folder, not from your work folder: your changes reach it " +
	"when this run ends. Its build result is in .vibechat/preview-status.json (`build.phase` idle | building | ready | failed, `build.buildId`, " +
	"`build.upToDate`, `build.error`; `heartbeatAt` only shows the host is alive) and the compiler output in .vibechat/build.log. " +
	"Read them once after a change instead of polling or waiting; they are read-only, never edit them."

func TestNotes(t *testing.T) {
	dev := DefaultNotes(NotesKind{DevPreview: true})
	if strings.Contains(dev, "cargo-dev") || !strings.Contains(dev, "{{toolchain}}") || strings.Contains(dev, "{{#") {
		t.Fatalf("default dev notes:\n%s", dev)
	}
	if !strings.Contains(dev, "{{network}}") {
		t.Fatalf("the default notes lack the network placeholder:\n%s", dev)
	}
	got := RenderNotes(dev, NotesKind{DevPreview: true}, NotesVars{Toolchain: "TOOLS\n\n", SeedData: "", Network: "NET\n\n"})
	if got != oldDevNote+"\n\nTOOLS\n\nNET" {
		t.Fatalf("rendered:\n%s", got)
	}
	if strings.Contains(got, "<!--") || strings.Contains(got, "{{") || strings.Contains(got, "\n\n\n") {
		t.Fatalf("leftovers:\n%s", got)
	}
	pub := RenderNotes(defaultNotes, NotesKind{PublicOrigin: true, DevPreview: true}, NotesVars{})
	if !strings.Contains(pub, "cargo-dev") || strings.Contains(pub, "not from your work folder") {
		t.Fatalf("public origin:\n%s", pub)
	}
	plain := RenderNotes(DefaultNotes(NotesKind{}), NotesKind{}, NotesVars{Network: "[VibeChat host note] Network: closed"})
	if plain != "[VibeChat host note] Network: closed" {
		t.Fatalf("plain:\n%s", plain)
	}
	if !HasNetworkPlaceholder(dev) || HasNetworkPlaceholder("MY NOTES {{toolchain}}") {
		t.Fatal("HasNetworkPlaceholder")
	}
	edited := RenderNotes("MY NOTES {{toolchain}}", NotesKind{}, NotesVars{Toolchain: "TOOLS", Network: "NET"})
	if edited != "MY NOTES TOOLS" || strings.Contains(edited, "NET") {
		t.Fatalf("must not inject the network note: %q", edited)
	}
}

func TestIgnoreBlock(t *testing.T) {
	base := "node_modules\n.env\n"
	one := IgnoreBlock(base, []string{"CLAUDE.md"})
	if !strings.HasPrefix(one, base+"\n"+ignoreBegin+"\n/CLAUDE.md\n"+ignoreEnd+"\n") {
		t.Fatalf("%q", one)
	}
	two := IgnoreBlock(one, []string{".buildy/notes/me.md", "CLAUDE.md"})
	if strings.Count(two, ignoreBegin) != 1 || !strings.Contains(two, "/.buildy/notes/me.md\n/CLAUDE.md\n") {
		t.Fatalf("%q", two)
	}
	if got := IgnoreBlock(two, nil); got != base {
		t.Fatalf("%q", got)
	}
	if IgnoreBlock("", nil) != "" {
		t.Fatal("empty")
	}
}

func TestStore(t *testing.T) {
	s := NewStore(t.TempDir())
	if err := s.WriteSystem("p1", ".cursor/rules/x.mdc", "X"); err != nil {
		t.Fatal(err)
	}
	if err := s.WriteSystem("p1", "../escape.md", "X"); err == nil {
		t.Fatal("escape accepted")
	}
	if err := s.WriteSystem("../p", "A.md", "X"); err == nil {
		t.Fatal("bad id accepted")
	}
	got, err := s.ReadSystem("p1", ".cursor/rules/x.mdc")
	if err != nil || got != "X" {
		t.Fatal(got, err)
	}
	files, _ := s.SystemFiles("p1")
	if len(files) != 1 || files[0].Level != LevelSystem {
		t.Fatalf("%+v", files)
	}
	if err := s.SetPrivate("p1", "CLAUDE.md", true); err != nil {
		t.Fatal(err)
	}
	m, _ := s.Meta("p1")
	if !m.IsPrivate("CLAUDE.md") {
		t.Fatal("private not kept")
	}
	_ = s.SetPrivate("p1", "CLAUDE.md", false)
	if m, _ := s.Meta("p1"); m.IsPrivate("CLAUDE.md") {
		t.Fatal("private not cleared")
	}
	if err := s.DeleteSystem("p1", ".cursor/rules/x.mdc"); err != nil {
		t.Fatal(err)
	}
	if files, _ := s.SystemFiles("p2"); len(files) != 0 {
		t.Fatal("other project")
	}
	if _, err := NewStore("").SystemFiles("p1"); err != ErrNoStore {
		t.Fatal(err)
	}
}
