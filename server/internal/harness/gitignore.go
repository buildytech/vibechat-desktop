package harness

import (
	"sort"
	"strings"
)

const (
	ignoreBegin = "# >>> vibechat harness: private files (managed by the host, edit them in Harness)"
	ignoreEnd   = "# <<< vibechat harness"
)

// IgnoreBlock rewrites the host-managed block of a .gitignore so it lists exactly the private paths (anchored at the
// root); the rest of the file is kept as it is. No private paths: the block goes away.
func IgnoreBlock(gitignore string, private []string) string {
	text := strings.ReplaceAll(gitignore, "\r\n", "\n")
	var kept []string
	in := false
	for _, l := range strings.Split(text, "\n") {
		switch {
		case strings.TrimSpace(l) == ignoreBegin:
			in = true
		case in && strings.TrimSpace(l) == ignoreEnd:
			in = false
		case !in:
			kept = append(kept, l)
		}
	}
	out := strings.TrimRight(strings.Join(kept, "\n"), "\n")
	ps := append([]string(nil), private...)
	sort.Strings(ps)
	if len(ps) == 0 {
		if out == "" {
			return ""
		}
		return out + "\n"
	}
	var b strings.Builder
	if out != "" {
		b.WriteString(out + "\n\n")
	}
	b.WriteString(ignoreBegin + "\n")
	for _, p := range ps {
		b.WriteString("/" + p + "\n")
	}
	b.WriteString(ignoreEnd + "\n")
	return b.String()
}
