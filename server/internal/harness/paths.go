package harness

import (
	"errors"
	"path"
	"strings"
	"unicode/utf8"
)

// Kind is what a harness file is to an agent.
type Kind string

const (
	KindAgents Kind = "agents" // AGENTS.md, CLAUDE.md: context files every runtime reads
	KindRule   Kind = "rule"   // .cursor/rules/**/*.mdc
	KindSkill  Kind = "skill"  // .cursor/skills/<name>/SKILL.md
	KindBrief  Kind = "brief"  // .buildy/brief.json
	KindNotes  Kind = "notes"  // .buildy/host-notes.md (system only): the host's notes
	KindDoc    Kind = "doc"    // any other Markdown the harness keeps
)

const (
	// NotesPath is the host notes file: system level only, a default the host renders until it is edited.
	NotesPath = ".buildy/host-notes.md"
	// BriefPath is the product brief.
	BriefPath = ".buildy/brief.json"
	// MaxBytes caps one harness file.
	MaxBytes = 256 << 10
	pathMax  = 512
)

var ErrPath = errors.New("this path cannot be a harness file")

// CleanPath checks a harness path and answers its kind. Allowed: AGENTS.md and CLAUDE.md, a Markdown file at the
// project root, .cursor/rules/**/*.mdc (up to three folders deep), .cursor/skills/<name>/SKILL.md, and Markdown or
// JSON files under .buildy. Never a path with "..", an absolute path, a control character or a hidden segment other
// than .cursor and .buildy, and never the agent's tool config (.cursor/*.json).
func CleanPath(p string) (string, Kind, error) {
	p = strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))
	if p == "" || len(p) > pathMax || !utf8.ValidString(p) || strings.HasPrefix(p, "/") {
		return "", "", ErrPath
	}
	parts := strings.Split(p, "/")
	for i, s := range parts {
		if s == "" || s == "." || s == ".." || hasControl(s) {
			return "", "", ErrPath
		}
		if strings.HasPrefix(s, ".") && !(i == 0 && (s == ".cursor" || s == ".buildy")) {
			return "", "", ErrPath
		}
	}
	base := parts[len(parts)-1]
	switch {
	case len(parts) == 1 && (base == "AGENTS.md" || base == "CLAUDE.md"):
		return p, KindAgents, nil
	case len(parts) == 1 && isMarkdown(base):
		return p, KindDoc, nil
	case parts[0] == ".cursor" && len(parts) >= 3 && len(parts) <= 5 && parts[1] == "rules" && strings.HasSuffix(base, ".mdc"):
		return p, KindRule, nil
	case parts[0] == ".cursor" && len(parts) == 4 && parts[1] == "skills" && base == "SKILL.md":
		return p, KindSkill, nil
	case p == NotesPath:
		return p, KindNotes, nil
	case p == BriefPath:
		return p, KindBrief, nil
	case parts[0] == ".buildy" && len(parts) <= 4 && (isMarkdown(base) || strings.HasSuffix(base, ".json")):
		return p, KindDoc, nil
	}
	return "", "", ErrPath
}

// KindOf is CleanPath's kind, "" for a path that is not a harness file.
func KindOf(p string) Kind {
	_, k, err := CleanPath(p)
	if err != nil {
		return ""
	}
	return k
}

// AllowedAt reports whether a file of kind may live at level: the host notes are system only.
func AllowedAt(k Kind, l Level) bool {
	if k == KindNotes {
		return l == LevelSystem
	}
	return true
}

func isMarkdown(name string) bool {
	ext := strings.ToLower(path.Ext(name))
	return ext == ".md" || ext == ".markdown"
}

func hasControl(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

// DefaultProjectFiles are the project files the harness lists when they exist (rules and skills are globbed by the host).
var DefaultProjectFiles = []string{"AGENTS.md", "CLAUDE.md", BriefPath}
