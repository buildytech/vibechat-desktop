package harness

import (
	_ "embed"
	"regexp"
	"strings"
)

//go:embed host-notes.default.md
var defaultNotes string

// NotesKind is what decides the default notes of a project.
type NotesKind struct {
	PublicOrigin bool // the preview opens in its own window (a Cargo app)
	DevPreview   bool // a dev server in the Studio frame (Vite, Go)
}

// NotesVars are the values of the placeholders.
type NotesVars struct {
	Toolchain string
	SeedData  string
	// Network is the project's network and install note (netpolicy.Note: the shell's network mode, the install helper).
	Network string
}

var (
	comment  = regexp.MustCompile(`(?s)<!--.*?-->`)
	blanks   = regexp.MustCompile(`\n{3,}`)
	sections = []string{"public-origin", "dev-preview"}
)

func keepSections(text string, k NotesKind) string {
	for _, name := range sections {
		keep := (name == "public-origin" && k.PublicOrigin) || (name == "dev-preview" && k.DevPreview && !k.PublicOrigin)
		re := regexp.MustCompile(`(?s)\{\{#` + name + `\}\}\n?(.*?)\{\{/` + name + `\}\}`)
		text = re.ReplaceAllStringFunc(text, func(m string) string {
			if !keep {
				return ""
			}
			return re.FindStringSubmatch(m)[1]
		})
	}
	return text
}

// DefaultNotes is the host notes file a project starts with: the template with the blocks of its preview kind kept and
// the placeholders left for the run.
func DefaultNotes(k NotesKind) string {
	return blanks.ReplaceAllString(keepSections(defaultNotes, k), "\n\n")
}

// RenderNotes turns a notes file into the text the agent gets: comments dropped, blocks resolved, placeholders filled.
func RenderNotes(text string, k NotesKind, v NotesVars) string {
	text = comment.ReplaceAllString(text, "")
	text = keepSections(text, k)
	text = strings.ReplaceAll(text, "{{toolchain}}", strings.TrimSpace(v.Toolchain))
	text = strings.ReplaceAll(text, "{{seed-data}}", strings.TrimSpace(v.SeedData))
	text = strings.ReplaceAll(text, "{{network}}", strings.TrimSpace(v.Network))
	text = blanks.ReplaceAllString(strings.ReplaceAll(text, "\r\n", "\n"), "\n\n")
	return strings.TrimSpace(text)
}

// HasNetworkPlaceholder is whether the notes file has the {{network}} placeholder the host fills
// with the project's Network & tools note. An edited file without it gets no network note (the host
// does not inject it); the Studio warns in the Harness section.
func HasNetworkPlaceholder(text string) bool {
	return strings.Contains(text, "{{network}}")
}
