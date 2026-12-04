package host

import (
	"context"
	"io"
	"regexp"
	"strings"
	"sync"
	"time"
)

// setupProgress is what a project's first setup is doing right now: the ZIP import of a Cargo project installs the
// toolchain, fetches crates and compiles everything (minutes). The tool runner feeds it the output lines (through the
// context) and GET /projects/:id/status shows it as "setup" while the import request is still open, so the Studio can say
// more than "wait".
type setupProgress struct {
	mu       sync.Mutex
	phase    string // toolchain | fetch | build
	line     string
	compiled int
	since    time.Time
}

type progressKey struct{}

func withProgress(ctx context.Context, p *setupProgress) context.Context {
	return context.WithValue(ctx, progressKey{}, p)
}

func progressOf(ctx context.Context) *setupProgress {
	p, _ := ctx.Value(progressKey{}).(*setupProgress)
	return p
}

// Phase starts a step (nil-safe: most runs have no progress).
func (p *setupProgress) Phase(name string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.phase, p.line, p.compiled = name, "", 0
	p.mu.Unlock()
}

var ansiEscape = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)

// Line records one output line of the running step (nil-safe).
func (p *setupProgress) Line(s string) {
	if p == nil {
		return
	}
	s = strings.TrimSpace(ansiEscape.ReplaceAllString(s, ""))
	if s == "" {
		return
	}
	if r := []rune(s); len(r) > 160 {
		s = string(r[:160])
	}
	p.mu.Lock()
	p.line = s
	if strings.HasPrefix(s, "Compiling ") {
		p.compiled++
	}
	p.mu.Unlock()
}

// snapshot is the JSON of the status route's "setup".
func (p *setupProgress) snapshot() map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	return map[string]any{"phase": p.phase, "line": redact(p.line), "compiled": p.compiled, "elapsedSeconds": int(time.Since(p.since).Seconds())}
}

func (h *Host) beginProgress(id string) *setupProgress {
	p := &setupProgress{since: time.Now()}
	h.mu.Lock()
	h.progress[id] = p
	h.mu.Unlock()
	return p
}

func (h *Host) endProgress(id string, p *setupProgress) {
	h.mu.Lock()
	if h.progress[id] == p {
		delete(h.progress, id)
	}
	h.mu.Unlock()
}

func (h *Host) progressFor(id string) *setupProgress {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.progress[id]
}

// lineWriter splits what a tool prints into lines (a progress bar's carriage returns too) for fn. One writer, one
// goroutine (os/exec copies stdout and stderr through a single writer when they are the same value).
type lineWriter struct {
	fn  func(string)
	buf []byte
}

func newLineWriter(fn func(string)) io.Writer { return &lineWriter{fn: fn} }

func (w *lineWriter) Write(b []byte) (int, error) {
	w.buf = append(w.buf, b...)
	for {
		i := strings.IndexAny(string(w.buf), "\r\n")
		if i < 0 {
			break
		}
		w.fn(string(w.buf[:i]))
		w.buf = w.buf[i+1:]
	}
	if len(w.buf) > 8192 {
		w.fn(string(w.buf))
		w.buf = nil
	}
	return len(b), nil
}
