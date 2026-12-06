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

// Runtimes are the runtimes the mapping knows, in the order the Studio shows them.
var Runtimes = []string{RuntimeCursor, RuntimePi}

// GenDir is where the host writes what it generates for a run, inside the work folder (excluded from git, refreshed
// before every run, never edited by hand).
const GenDir = ".vibechat/harness"

// File is one harness file with its content.
type File struct {
	Path    string
	Level   Level
	Content string
}

// Kind of the file (its path decides).
func (f File) Kind() Kind { return KindOf(f.Path) }

// Use modes: how a runtime gets a file.
const (
	UseNative = "native" // the runtime reads the project file itself
	UsePrompt = "prompt" // the host puts it in front of the message
	UseSystem = "system" // the host appends it to the runtime's system prompt
	UseSkill  = "skill"  // a skill the agent loads by its description
	UseFile   = "file"   // a file the agent can read; nothing loads it on its own
	UseNone   = "none"   // nothing applies it (a manual rule)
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
	Level       Level  `json:"level"`
}

// Plan is what one runtime gets from the harness for a run.
type Plan struct {
	Runtime string `json:"runtime"`
	// Prefix goes in front of the person's message (Cursor: the host notes and the system-level files).
	Prefix string `json:"prefix"`
	// SystemAppend is appended to the runtime's system prompt (Pi: --append-system-prompt).
	SystemAppend string `json:"systemAppend"`
	// SkillDirs are folders of skills, relative to the work folder (Pi: --skill).
	SkillDirs []string    `json:"skillDirs"`
	Skills    []SkillRef  `json:"skills"`
	Files     []Generated `json:"files"`
	// Uses says, per file (level:path), how this runtime gets it.
	Uses map[string]Use `json:"uses"`
}

// Key is the id of a file in a listing and in Plan.Uses.
func Key(l Level, p string) string { return string(l) + ":" + p }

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

func hasProject(files []File, p string) bool {
	for _, f := range files {
		if f.Level.InProject() && f.Path == p {
			return true
		}
	}
	return false
}

// Build maps the harness onto one runtime. files are every harness file (project files as they are in the work
// folder, system files from the host's store); notes is the rendered host notes text.
func Build(runtime string, files []File, notes string) Plan {
	pl := Plan{Runtime: runtime, SkillDirs: []string{}, Skills: []SkillRef{}, Files: []Generated{}, Uses: map[string]Use{}}
	notes = strings.TrimSpace(notes)
	var prompt, system strings.Builder
	var listed []string // Cursor: system rules and skills written as files, listed in the prefix
	projectSkills := false
	for _, f := range sorted(files) {
		k := f.Kind()
		key := Key(f.Level, f.Path)
		use := Use{Runtime: runtime, Mode: UseNone}
		switch {
		case k == KindNotes:
			use.Mode = UsePrompt
			if runtime == RuntimePi {
				use.Mode = UseSystem
			}
		case k == KindBrief:
			use.Mode = UseFile
			if f.Level == LevelSystem {
				gp := GenDir + "/system/" + f.Path
				pl.Files = append(pl.Files, Generated{Path: gp, Content: f.Content})
				use.Path = gp
				listed = append(listed, "- "+gp+": the product brief (JSON); read it when the task refers to the brief.")
			}
		case f.Level.InProject():
			use = projectUse(runtime, f, files, &pl, &system)
			if k == KindSkill {
				projectSkills = true
			}
		default: // system level
			use = systemUse(runtime, f, &pl, &prompt, &system, &listed)
		}
		pl.Uses[key] = use
	}
	// Cursor: we do not set a system prompt (Plan.SystemAppend stays empty). Host notes and
	// system files go in front of the message (Prefix) only.
	if runtime == RuntimePi {
		if projectSkills {
			pl.SkillDirs = append(pl.SkillDirs, ".cursor/skills")
		}
		if hasGenerated(pl.Files, GenDir+"/pi-skills/") {
			pl.SkillDirs = append(pl.SkillDirs, GenDir+"/pi-skills")
		}
		var s strings.Builder
		if notes != "" {
			s.WriteString(notes + "\n\n")
		}
		s.WriteString(system.String())
		s.WriteString(listing(listed))
		pl.SystemAppend = strings.TrimSpace(s.String())
		return pl
	}
	var s strings.Builder
	if notes != "" {
		s.WriteString(notes + "\n\n")
	}
	s.WriteString(prompt.String())
	s.WriteString(listing(listed))
	pl.Prefix = s.String()
	return pl
}

func listing(lines []string) string {
	if len(lines) == 0 {
		return ""
	}
	return "[VibeChat harness: host rules and skills for this project, not in the repository]\n" +
		"Read a file below before the work it describes; they are read-only copies the host refreshes before every run.\n" +
		strings.Join(lines, "\n") + "\n\n"
}

func hasGenerated(gs []Generated, prefix string) bool {
	for _, g := range gs {
		if strings.HasPrefix(g.Path, prefix) {
			return true
		}
	}
	return false
}

// projectUse: a repo or private file. Cursor reads all of them itself (the host copies private files into the work
// folder); Pi reads AGENTS.md (or CLAUDE.md when there is no AGENTS.md) and skills, and gets the rest from the host.
func projectUse(runtime string, f File, all []File, pl *Plan, system *strings.Builder) Use {
	use := Use{Runtime: runtime, Mode: UseNative}
	switch f.Kind() {
	case KindDoc:
		use.Mode = UseFile
	case KindAgents:
		// AGENTS.md has priority. CLAUDE.md is only a fallback: Pi reads it itself when there is
		// no AGENTS.md, and skips it entirely (does not append it) when AGENTS.md is there.
		if runtime == RuntimePi && f.Path == "CLAUDE.md" && hasProject(all, "AGENTS.md") {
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
			use.Mode = UseSystem
			system.WriteString(block("rule "+f.Path, body))
		case "globs", "description":
			name, md, _ := RuleToSkill(f.Path, f.Level, f.Content)
			gp := GenDir + "/pi-skills/" + name + "/SKILL.md"
			pl.Files = append(pl.Files, Generated{Path: gp, Content: md})
			pl.Skills = append(pl.Skills, SkillRef{Name: name, Description: RuleSkillDescription(f.Path, r), From: f.Path, Level: f.Level})
			use.Mode, use.Skill, use.Path = UseSkill, name, gp
		default:
			use.Mode = UseNone
			use.Note = "a manual rule: Cursor applies it only when it is mentioned, Pi has no such rule"
		}
	case KindSkill:
		if runtime == RuntimePi {
			s, _ := ParseSkill(f.Content)
			use.Mode, use.Skill = UseSkill, firstNonEmpty(s.Name, path.Base(path.Dir(f.Path)))
			pl.Skills = append(pl.Skills, SkillRef{Name: use.Skill, Description: s.Description, From: f.Path, Level: f.Level})
		}
	}
	return use
}

// systemUse: a file only the host has. Context files and always rules are inlined (Cursor: in front of the message,
// Pi: the system prompt); glob and description rules become Pi skills, and for Cursor read-only copies listed in the
// prefix with what they apply to; skills are copied for both.
func systemUse(runtime string, f File, pl *Plan, prompt, system *strings.Builder, listed *[]string) Use {
	use := Use{Runtime: runtime, Mode: UsePrompt}
	inline := prompt
	if runtime == RuntimePi {
		use.Mode = UseSystem
		inline = system
	}
	switch f.Kind() {
	case KindAgents, KindDoc:
		inline.WriteString(block("host instructions "+f.Path, f.Content))
	case KindRule:
		r, body := ParseRule(f.Content)
		switch r.Mode() {
		case "always":
			inline.WriteString(block("host rule "+f.Path, body))
		case "globs", "description":
			if runtime == RuntimePi {
				name, md, _ := RuleToSkill(f.Path, f.Level, f.Content)
				gp := GenDir + "/pi-skills/" + name + "/SKILL.md"
				pl.Files = append(pl.Files, Generated{Path: gp, Content: md})
				pl.Skills = append(pl.Skills, SkillRef{Name: name, Description: RuleSkillDescription(f.Path, r), From: f.Path, Level: f.Level})
				return Use{Runtime: runtime, Mode: UseSkill, Skill: name, Path: gp}
			}
			gp := GenDir + "/system/" + f.Path
			pl.Files = append(pl.Files, Generated{Path: gp, Content: f.Content})
			*listed = append(*listed, "- "+gp+": "+RuleSkillDescription(f.Path, r))
			return Use{Runtime: runtime, Mode: UsePrompt, Path: gp, Note: "listed in front of the message with what it applies to"}
		default:
			return Use{Runtime: runtime, Mode: UseNone, Note: "a manual rule at system level is not given to the agent"}
		}
	case KindSkill:
		s, _ := ParseSkill(f.Content)
		name := SkillName(firstNonEmpty(s.Name, path.Base(path.Dir(f.Path))))
		if runtime == RuntimePi {
			gp := GenDir + "/pi-skills/" + name + "/SKILL.md"
			pl.Files = append(pl.Files, Generated{Path: gp, Content: f.Content})
			pl.Skills = append(pl.Skills, SkillRef{Name: name, Description: s.Description, From: f.Path, Level: f.Level})
			return Use{Runtime: runtime, Mode: UseSkill, Skill: name, Path: gp}
		}
		gp := GenDir + "/system/" + f.Path
		pl.Files = append(pl.Files, Generated{Path: gp, Content: f.Content})
		*listed = append(*listed, "- "+gp+": skill "+name+". "+strings.TrimSpace(s.Description))
		return Use{Runtime: runtime, Mode: UsePrompt, Skill: name, Path: gp, Note: "listed in front of the message by its description"}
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
