package host

import "regexp"

// redact masks what a log line of a project's build or site must not carry out of the host (to the Studio's status
// card or into the file the agent reads): secrets named by key, bearer and preview-grant tokens, Laravel-style
// keys, URL passwords, and long opaque tokens. Paths and crate names stay: they are what a build error is about.
var redactRules = []struct {
	re   *regexp.Regexp
	with string
}{
	// A URL with a password (a database URL in a connection error): the userinfo password goes first.
	{regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]*://[^\s:/@]+):[^\s@/]+@`), `${1}:[redacted]@`},
	{regexp.MustCompile(`(?i)\b(password|passwd|pwd|secret|token|api[_-]?key|app[_-]?key|authorization|cookie|set-cookie|session|credential|private[_-]?key)(["']?\s*[=:]\s*)((?:bearer|basic)\s+)?("[^"]*"|'[^']*'|\S+)`), `${1}${2}[redacted]`},
	{regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._~+/=-]+`), `Bearer [redacted]`},
	{regexp.MustCompile(`(?i)(__buildy_grant|grant|ticket)=[A-Za-z0-9._~%-]+`), `${1}=[redacted]`},
	{regexp.MustCompile(`base64:[A-Za-z0-9+/=]{16,}`), `base64:[redacted]`},
	{regexp.MustCompile(`\b(?:xai|sk|grok|ghp|gho|ghs|glpat)[-_][A-Za-z0-9_-]{16,}`), `[redacted]`},
	{regexp.MustCompile(`\b[A-Za-z0-9_-]{40,}\b`), `[redacted]`},
}

func redact(s string) string {
	for _, r := range redactRules {
		s = r.re.ReplaceAllString(s, r.with)
	}
	return s
}
