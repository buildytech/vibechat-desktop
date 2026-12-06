package harness

import (
	"path"
	"sort"
	"strings"
)

// Runtime ids (the same as codingagent's; repeated so this package stays a leaf).
const (
	RuntimeCursor = "cursor-sdk"
	RuntimePi     = "pi"
)

// Runtimes are the runtimes the mapping knows.
var Runtimes = []string{RuntimeCursor, RuntimePi}

// GenDir is where the host writes what it generates for a run, inside the work folder (excluded from git, refreshed
// before every run, never edited by hand).
const GenDir = ".vibechat/harness"

// File is one project harness file with its content (AGENTS.md, rules, skills, host notes, the brief).
type File struct {
	Path    string
	Content string
}

// Kind of the file (its path decides).
func (f File) Kind() Kind { return KindOf(f.Path) }

// Use modes: how a runtime gets a file.
const (
	UseNative = "native" // the runtime reads the project file itself
	UsePrompt = "prompt" // the host puts it in front of the message
	UseSkill  = "skill"  // a skill the agent loads by its description
	UseFile   = "file"   // a file the agent can read; nothing loads it on its own
	UseNone   = "none"   // nothing applies it (a manual rule, or CLAUDE.md when AGENTS.md is present)
)

// Use is how one runtime gets one file.
type Use struct {
	Runtime string `json:"runtime"`
	Mode    string `json:"mode"`
	// Skill is the generated skill's name (a rule turned skill).
	Skill string `json:"skill,omitempty"`
	// Path is where the host writes the generated file in the work folder.
	Path string `json:"path,omitempty"`
	Note string `json:"note,omitempty"`
}

// Generated is a file the host writes into the work folder before a run (path relative to it).
type Generated struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

// SkillRef is a skill a runtime will see.
type SkillRef struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	From        string `json:"from"`
}

// Plan is what one runtime gets from the harness for a run. Neither runtime gets a system prompt from the host:
// host notes and Pi's always-apply rules go in front of the message (Prefix).
type Plan struct {
	Runtime string `json:"runtime"`
	// Prefix goes in front of the person's message (host notes; for Pi, always-apply rules too).
	Prefix string `json:"prefix"`
	// SkillDirs are folders of skills, relative to the work folder (Pi: --skill).
	SkillDirs []string    `json:"skillDirs"`
	Skills    []SkillRef  `json:"skills"`
	Files     []Generated `json:"files"`
	// Uses says, per path, how this runtime gets the file.
	Uses map[string]Use `json:"uses"`
}

func sorted(files []File) []File {
	out := append([]File(nil), files...)
	rank := map[Kind]int{KindAgents: 0, KindDoc: 1, KindRule: 2, KindSkill: 3, KindBrief: 4, KindNotes: 5}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if rank[a.Kind()] != rank[b.Kind()] {
			return rank[a.Kind()] < rank[b.Kind()]
		}
		return a.Path < b.Path
	})
	return out
}

func block(title, body string) string {
	body = strings.TrimSpace(body)
	if body == "" {
		return ""
	}
	return "[VibeChat harness: " + title + "]\n" + body + "\n\n"
}

func hasFile(files []File, p string) bool {
	for _, f := range files {
		if f.Path == p {
			return true
		}
	}
	return false
}

// Build maps the project's harness files onto one runtime. notes is the rendered host notes text.
func Build(runtime string, files []File, notes string) Plan {
	pl := Plan{Runtime: runtime, SkillDirs: []string{}, Skills: []SkillRef{}, Files: []Generated{}, Uses: map[string]Use{}}
	notes = strings.TrimSpace(notes)
	var instructions strings.Builder
	projectSkills := false
	for _, f := range sorted(files) {
		k := f.Kind()
		use := Use{Runtime: runtime, Mode: UseNone}
		switch k {
		case KindNotes:
			use.Mode = UsePrompt
		case KindBrief:
			use.Mode = UseFile
		default:
			use = projectUse(runtime, f, files, &pl, &instructions)
			if k == KindSkill {
				projectSkills = true
			}
		}
		pl.Uses[f.Path] = use
	}
	if runtime == RuntimePi {
		if projectSkills {
			pl.SkillDirs = append(pl.SkillDirs, ".cursor/skills")
		}
		if hasGenerated(pl.Files, GenDir+"/pi-skills/") {
			pl.SkillDirs = append(pl.SkillDirs, GenDir+"/pi-skills")
		}
	}
	var s strings.Builder
	if notes != "" {
		s.WriteString(notes + "\n\n")
	}
	s.WriteString(instructions.String())
	pl.Prefix = s.String()
	return pl
}

func hasGenerated(gs []Generated, prefix string) bool {
	for _, g := range gs {
		if strings.HasPrefix(g.Path, prefix) {
			return true
		}
	}
	return false
}

// projectUse: a file in the project. Cursor reads all of them itself. Pi reads AGENTS.md (or CLAUDE.md when there is
// no AGENTS.md), loads skills, gets always-apply rules in front of the message, and glob or description rules as skills.
func projectUse(runtime string, f File, all []File, pl *Plan, instructions *strings.Builder) Use {
	use := Use{Runtime: runtime, Mode: UseNative}
	switch f.Kind() {
	case KindDoc:
		use.Mode = UseFile
	case KindAgents:
		// AGENTS.md has priority. CLAUDE.md is only a fallback: Pi reads it itself when there is
		// no AGENTS.md, and skips it entirely when AGENTS.md is there.
		if runtime == RuntimePi && f.Path == "CLAUDE.md" && hasFile(all, "AGENTS.md") {
			use.Mode = UseNone
			use.Note = "skipped: AGENTS.md present"
		}
	case KindRule:
		if runtime != RuntimePi {
			break
		}
		r, body := ParseRule(f.Content)
		switch r.Mode() {
		case "always":
			use.Mode = UsePrompt
			instructions.WriteString(block("rule "+f.Path, body))
		case "globs", "description":
			name, md, _ := RuleToSkill(f.Path, f.Content)
			gp := GenDir + "/pi-skills/" + name + "/SKILL.md"
			pl.Files = append(pl.Files, Generated{Path: gp, Content: md})
			pl.Skills = append(pl.Skills, SkillRef{Name: name, Description: RuleSkillDescription(f.Path, r), From: f.Path})
			use.Mode, use.Skill, use.Path = UseSkill, name, gp
		default:
			use.Mode = UseNone
			use.Note = "a manual rule: Cursor applies it only when it is mentioned, Pi has no such rule"
		}
	case KindSkill:
		if runtime == RuntimePi {
			s, _ := ParseSkill(f.Content)
			use.Mode, use.Skill = UseSkill, firstNonEmpty(s.Name, path.Base(path.Dir(f.Path)))
			pl.Skills = append(pl.Skills, SkillRef{Name: use.Skill, Description: s.Description, From: f.Path})
		}
	}
	return use
}

func firstNonEmpty(a ...string) string {
	for _, s := range a {
		if strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}
