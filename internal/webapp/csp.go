package webapp

import (
	"crypto/sha256"
	"encoding/base64"
	"io/fs"
	"net/http"
	"regexp"
	"strings"
)

// inlineScript matches an inline <script> (no src) of index.html: the theme-before-first-paint snippet.
var inlineScript = regexp.MustCompile(`(?is)<script(\s[^>]*)?>(.*?)</script>`)

// InlineScriptHashes are the CSP 'sha256-…' sources of the inline scripts of site's index.html.
func InlineScriptHashes(site fs.FS) []string {
	page, err := fs.ReadFile(site, fallback)
	if err != nil {
		return nil
	}
	var out []string
	for _, m := range inlineScript.FindAllSubmatch(page, -1) {
		if strings.Contains(strings.ToLower(string(m[1])), "src=") {
			continue
		}
		sum := sha256.Sum256(m[2])
		out = append(out, "'sha256-"+base64.StdEncoding.EncodeToString(sum[:])+"'")
	}
	return out
}

// CSP is the Content-Security-Policy of the Studio served by vibechat-server: scripts only from the bundle (and the
// hashed theme snippet), API calls only to the same origin, frames only to the preview origins in frameSrc, no
// plugins, no <base>, forms only to the same origin, and the Studio itself never framed by another site. Styles keep
// 'unsafe-inline' (React style attributes and the user's skin CSS); images may come from https (project content).
func CSP(site fs.FS, frameSrc []string) string {
	script := append([]string{"'self'"}, InlineScriptHashes(site)...)
	frames := append([]string{"'self'"}, frameSrc...)
	return strings.Join([]string{
		"default-src 'self'",
		"script-src " + strings.Join(script, " "),
		"style-src 'self' 'unsafe-inline'",
		"img-src 'self' data: blob: https:",
		"font-src 'self' data:",
		"media-src 'self' data: blob: https:",
		"connect-src 'self'",
		"worker-src 'self' blob:",
		"frame-src " + strings.Join(frames, " "),
		"object-src 'none'",
		"base-uri 'none'",
		"form-action 'self'",
		"frame-ancestors 'self'",
	}, "; ")
}

// WithCSP sets csp (and nosniff, a strict referrer policy) on every answer of h.
func WithCSP(h http.Handler, csp string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-security-policy", csp)
		w.Header().Set("x-content-type-options", "nosniff")
		w.Header().Set("referrer-policy", "strict-origin-when-cross-origin")
		h.ServeHTTP(w, r)
	})
}
