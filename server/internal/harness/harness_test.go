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
	name, md, ok := RuleToSkill(".cursor/rules/ui/03-Svelte.mdc", src)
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
	if _, _, ok := RuleToSkill(".cursor/rules/a.mdc", "---\nalwaysApply: true\n---\nx"); ok {
		t.Fatal("an always rule is not a skill")
	}
	if _, _, ok := RuleToSkill(".cursor/rules/a.mdc", "plain"); ok {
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
	{Path: "AGENTS.md", Content: "# Agents"},
	{Path: "CLAUDE.md", Content: "# Claude private"},
	{Path: ".cursor/rules/00-core.mdc", Content: "---\ndescription: Core\nalwaysApply: true\n---\nCORE-RULE"},
	{Path: ".cursor/rules/03-svelte.mdc", Content: "---\ndescription: Svelte\nglobs: src/**/*.svelte\n---\nSVELTE-RULE"},
	{Path: ".cursor/rules/09-manual.mdc", Content: "MANUAL-RULE"},
	{Path: ".cursor/skills/kit/SKILL.md", Content: "---\nname: kit\ndescription: Kit skill\n---\nKIT"},
	{Path: ".buildy/brief.json", Content: "{}"},
	{Path: ".buildy/host-notes.md", Content: "x"},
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
	if len(pl.SkillDirs) != 0 {
		t.Fatalf("cursor got Pi skill dirs: %+v", pl)
	}
	if !strings.HasPrefix(pl.Prefix, "NOTES\n\n") {
		t.Fatalf("prefix %q", pl.Prefix)
	}
	for _, s := range []string{"CORE-RULE", "SVELTE-RULE", "# Agents", "Claude private", "KIT"} {
		if strings.Contains(pl.Prefix, s) {
			t.Errorf("Cursor reads %q itself, it must not be in the prefix", s)
		}
	}
	want := map[string]string{
		".cursor/rules/00-core.mdc": UseNative, ".cursor/rules/03-svelte.mdc": UseNative, "CLAUDE.md": UseNative,
		"AGENTS.md": UseNative, ".buildy/host-notes.md": UsePrompt, ".buildy/brief.json": UseFile,
	}
	for k, m := range want {
		if pl.Uses[k].Mode != m {
			t.Errorf("%s: %s, want %s", k, pl.Uses[k].Mode, m)
		}
	}
}

func TestBuildPi(t *testing.T) {
	pl := Build(RuntimePi, sample, "NOTES")
	for _, s := range []string{"NOTES", "CORE-RULE"} {
		if !strings.Contains(pl.Prefix, s) {
			t.Errorf("prefix misses %q", s)
		}
	}
	for _, s := range []string{"SVELTE-RULE", "MANUAL-RULE", "# Agents", "KIT", "Claude private"} {
		if strings.Contains(pl.Prefix, s) {
			t.Errorf("prefix has %q", s)
		}
	}
	if strings.Join(pl.SkillDirs, ",") != ".cursor/skills,"+GenDir+"/pi-skills" {
		t.Fatalf("skill dirs %v", pl.SkillDirs)
	}
	md, ok := generated(pl, GenDir+"/pi-skills/rule-03-svelte/SKILL.md")
	if !ok || !strings.Contains(md, "SVELTE-RULE") || !strings.Contains(md, "src/**/*.svelte") {
		t.Fatalf("glob rule skill: %q", md)
	}
	want := map[string]Use{
		".cursor/rules/00-core.mdc":   {Mode: UsePrompt},
		".cursor/rules/03-svelte.mdc": {Mode: UseSkill, Skill: "rule-03-svelte"},
		".cursor/rules/09-manual.mdc": {Mode: UseNone},
		".cursor/skills/kit/SKILL.md": {Mode: UseSkill, Skill: "kit"},
		"AGENTS.md":                   {Mode: UseNative},
		"CLAUDE.md":                   {Mode: UseNone},
		".buildy/host-notes.md":       {Mode: UsePrompt},
	}
	for k, w := range want {
		if got := pl.Uses[k]; got.Mode != w.Mode || (w.Skill != "" && got.Skill != w.Skill) {
			t.Errorf("%s: %+v, want %+v", k, got, w)
		}
	}
	if pl.Uses["CLAUDE.md"].Note != "skipped: AGENTS.md present" {
		t.Fatalf("CLAUDE.md note: %+v", pl.Uses["CLAUDE.md"])
	}
	names := map[string]bool{}
	for _, s := range pl.Skills {
		names[s.Name] = true
	}
	for _, n := range []string{"rule-03-svelte", "kit"} {
		if !names[n] {
			t.Errorf("skill %s not listed", n)
		}
	}
	// Without AGENTS.md Pi reads CLAUDE.md itself.
	only := Build(RuntimePi, []File{{Path: "CLAUDE.md", Content: "C"}}, "")
	if only.Uses["CLAUDE.md"].Mode != UseNative || only.Prefix != "" || len(only.SkillDirs) != 0 {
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
