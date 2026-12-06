// Package cssstep is the CSS step of the native dev loops (cargo-dev, go-dev; ADR 0011). Projects on the starters build
// their stylesheet with the standalone Tailwind CLI (scripts/css.sh: styles + the classes in views and code -> one CSS
// file the site serves), so a change to a style or a class does nothing until that script runs. The dev loop runs it
// offline with the host's pinned CLI (TAILWIND in the jail's environment) before it builds, and records it as a step of
// the build (build state and .vibechat/build.log).
package cssstep

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/buildytech/vibechat-desktop/server/internal/agenttools"
	"github.com/buildytech/vibechat-desktop/server/internal/procgroup"
)

// Step is the name the build state and log show.
const Step = "css: bash " + agenttools.CSSScript

// Has reports a project with a CSS step.
func Has(dir string) bool { return agenttools.HasCSSStep(dir) }

// Input reports a file whose change can change the built CSS: stylesheets and the files Tailwind scans for classes
// (templates, code, the kit's JSON recipes). Not the site's data (SQLite, uploads): the loops skip those folders.
func Input(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".css", ".html", ".htm", ".jinja", ".j2", ".twig", ".rs", ".go", ".templ", ".js", ".ts", ".jsx", ".tsx", ".svelte", ".json", ".md":
		return true
	}
	return false
}

// Output is the stylesheet the project's CSS script writes (its `OUT=` line: crates/ui/assets/ui8kit.css in
// fastyrusty/starter, resources/assets/ui8kit.css in fastygo/laravel-starter), as an absolute path; "" when the script
// does not say. The build state's fingerprint leaves it out: the step rewrites it during every build, so it is a result
// of the build, not an input of it.
func Output(dir string) string {
	raw, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(agenttools.CSSScript)))
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(raw), "\n") {
		v, ok := strings.CutPrefix(strings.TrimSpace(line), "OUT=")
		if !ok {
			continue
		}
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		if v == "" || strings.ContainsAny(v, "$`\\") || filepath.IsAbs(v) || strings.Contains(v, "..") {
			return ""
		}
		return filepath.Join(dir, filepath.FromSlash(v))
	}
	return ""
}

// Env is environ for the step: TAILWIND is dropped when it names a missing file, so the script falls back to its own
// pinned download (the tools jail has the network) instead of failing on a path that is not there yet.
func Env(environ []string) []string {
	out := make([]string, 0, len(environ))
	for _, kv := range environ {
		if v, ok := strings.CutPrefix(kv, "TAILWIND="); ok {
			if st, err := os.Stat(v); err != nil || !st.Mode().IsRegular() {
				continue
			}
		}
		out = append(out, kv)
	}
	return out
}

// Run runs the project's CSS script with bash in dir (output to w) and answers its error.
func Run(ctx context.Context, dir string, w io.Writer) error {
	fmt.Fprintf(w, "$ bash %s\n", agenttools.CSSScript)
	c := procgroup.CommandContext(ctx, "bash", agenttools.CSSScript)
	c.Dir, c.Stdout, c.Stderr = dir, w, w
	c.Env = Env(os.Environ())
	if err := c.Run(); err != nil {
		return fmt.Errorf("the CSS step (%s) failed: %v", agenttools.CSSScript, err)
	}
	return nil
}
