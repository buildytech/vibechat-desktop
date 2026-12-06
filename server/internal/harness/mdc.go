package harness

import (
	"encoding/json"
	"path"
	"regexp"
	"strings"
)

// Rule is the frontmatter of a Cursor .mdc rule.
type Rule struct {
	Description string   `json:"description"`
	Globs       []string `json:"globs"`
	AlwaysApply bool     `json:"alwaysApply"`
}

// RuleMode is how Cursor applies a rule: always, by globs, when the agent finds the description relevant, or only
// when the person mentions it.
func (r Rule) Mode() string {
	switch {
	case r.AlwaysApply:
		return "always"
	case len(r.Globs) > 0:
		return "globs"
	case strings.TrimSpace(r.Description) != "":
		return "description"
	}
	return "manual"
}

// SplitFrontmatter cuts a leading "---" block off a Markdown file: the block's lines and the body. A file without one
// answers no lines and the whole text.
func SplitFrontmatter(src string) (front []string, body string) {
	s := strings.TrimPrefix(src, "\ufeff")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	if !strings.HasPrefix(s, "---\n") {
		return nil, src
	}
	rest := s[4:]
	end := -1
	if strings.HasPrefix(rest, "---\n") || rest == "---" {
		end = 0
	} else if i := strings.Index(rest, "\n---\n"); i >= 0 {
		end = i + 1
	} else if strings.HasSuffix(rest, "\n---") {
		end = len(rest) - 3
	}
	if end < 0 {
		return nil, src
	}
	block := strings.TrimSuffix(rest[:end], "\n")
	after := rest[end:]
	after = strings.TrimPrefix(after, "---")
	after = strings.TrimPrefix(after, "\n")
	if block == "" {
		return []string{}, after
	}
	return strings.Split(block, "\n"), after
}

// fields reads simple "key: value" frontmatter (with "- item" lists under a key) into a map of raw values.
func fields(lines []string) map[string][]string {
	out := map[string][]string{}
	key := ""
	for _, l := range lines {
		t := strings.TrimSpace(l)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		if strings.HasPrefix(t, "- ") && key != "" && (strings.HasPrefix(l, " ") || strings.HasPrefix(l, "-") || strings.HasPrefix(l, "\t")) {
			out[key] = append(out[key], unquote(strings.TrimSpace(t[2:])))
			continue
		}
		k, v, ok := strings.Cut(t, ":")
		if !ok {
			continue
		}
		key = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		if v == "" {
			out[key] = []string{}
			continue
		}
		out[key] = []string{v}
	}
	return out
}

func unquote(v string) string {
	v = strings.TrimSpace(v)
	if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' {
		var s string
		if json.Unmarshal([]byte(v), &s) == nil {
			return s
		}
		return v[1 : len(v)-1]
	}
	if len(v) >= 2 && v[0] == '\'' && v[len(v)-1] == '\'' {
		return strings.ReplaceAll(v[1:len(v)-1], "''", "'")
	}
	return v
}

// splitGlobs reads Cursor's globs value: "a, b", "[a, b]", a quoted string, or a YAML list.
func splitGlobs(vals []string) []string {
	var out []string
	add := func(s string) {
		s = strings.TrimSpace(unquote(strings.TrimSpace(s)))
		if s != "" {
			out = append(out, s)
		}
	}
	for _, v := range vals {
		v = strings.TrimSpace(v)
		if strings.HasPrefix(v, "[") && strings.HasSuffix(v, "]") {
			v = v[1 : len(v)-1]
		} else {
			v = unquote(v)
		}
		for _, g := range strings.Split(v, ",") {
			add(g)
		}
	}
	return out
}

// ParseRule reads the frontmatter of an .mdc rule and answers it with the rule's body.
func ParseRule(src string) (Rule, string) {
	front, body := SplitFrontmatter(src)
	f := fields(front)
	r := Rule{Globs: []string{}}
	if v := f["description"]; len(v) > 0 {
		r.Description = unquote(v[0])
	}
	if v, ok := f["globs"]; ok {
		r.Globs = splitGlobs(v)
		if r.Globs == nil {
			r.Globs = []string{}
		}
	}
	if v := f["alwaysApply"]; len(v) > 0 {
		r.AlwaysApply = strings.EqualFold(unquote(v[0]), "true")
	}
	return r, body
}

// Skill is the frontmatter of a SKILL.md.
type Skill struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

// ParseSkill reads a SKILL.md's name and description.
func ParseSkill(src string) (Skill, string) {
	front, body := SplitFrontmatter(src)
	f := fields(front)
	var s Skill
	if v := f["name"]; len(v) > 0 {
		s.Name = unquote(v[0])
	}
	if v := f["description"]; len(v) > 0 {
		s.Description = unquote(v[0])
	}
	return s, body
}

var nonName = regexp.MustCompile(`[^a-z0-9]+`)

// SkillName makes an Agent Skills name (lowercase letters, digits and single hyphens, at most 64) from s.
func SkillName(s string) string {
	n := strings.Trim(nonName.ReplaceAllString(strings.ToLower(s), "-"), "-")
	if len(n) > 64 {
		n = strings.TrimRight(n[:64], "-")
	}
	if n == "" {
		n = "rule"
	}
	return n
}

// RuleSkillName is the name of the Pi skill made from the rule at rulePath (.cursor/rules/a/b.mdc -> rule-a-b).
func RuleSkillName(rulePath string, level Level) string {
	rel := strings.TrimPrefix(rulePath, ".cursor/rules/")
	rel = strings.TrimSuffix(rel, path.Ext(rel))
	prefix := "rule-"
	if level == LevelSystem {
		prefix = "host-rule-"
	}
	return SkillName(prefix + rel)
}

const maxDescription = 1024

// RuleSkillDescription is the routing description of a rule turned skill: the rule's own description and, for a
// glob rule, the globs, so a runtime without globs (Pi) loads it when it is about to touch matching files.
func RuleSkillDescription(rulePath string, r Rule) string {
	d := strings.TrimSpace(r.Description)
	if d == "" {
		d = "Project rule " + path.Base(rulePath) + "."
	} else if !strings.HasSuffix(d, ".") {
		d += "."
	}
	if len(r.Globs) > 0 {
		d += " Applies to files matching: " + strings.Join(r.Globs, ", ") + ". Load it before reading, creating or changing such files."
	} else {
		d += " Load it when the task matches this description."
	}
	d = strings.Join(strings.Fields(d), " ")
	if len(d) > maxDescription {
		d = d[:maxDescription-1] + "…"
	}
	return d
}

// RuleToSkill turns a glob or description rule into a SKILL.md (Agent Skills format) with the rule's body; ok is false
// for an always rule (it goes into the instructions instead) and a manual one (nothing applies it on its own).
func RuleToSkill(rulePath string, level Level, src string) (name, skillMD string, ok bool) {
	r, body := ParseRule(src)
	if m := r.Mode(); m != "globs" && m != "description" {
		return "", "", false
	}
	name = RuleSkillName(rulePath, level)
	desc, _ := json.Marshal(RuleSkillDescription(rulePath, r))
	var b strings.Builder
	b.WriteString("---\nname: " + name + "\ndescription: " + string(desc) + "\n---\n")
	b.WriteString("<!-- Made by VibeChat from " + rulePath + " (" + string(level) + "); edit the rule in Harness, not this file. -->\n\n")
	b.WriteString(strings.TrimLeft(body, "\n"))
	if !strings.HasSuffix(b.String(), "\n") {
		b.WriteString("\n")
	}
	return name, b.String(), true
}
