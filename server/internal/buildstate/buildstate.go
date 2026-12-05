// Package buildstate is the build state machine of a project's live preview and the files it leaves in the project
// folder, so that anyone (the host, the Studio, the coding agent through the host's copy) can tell whether a change was
// built, not only that the dev server is alive:
//
//	.vibechat/build-state.json  the phase (idle | building | ready | failed), the build number, the source revision and
//	                            fingerprint that were built, when the build started and finished, the last error
//	.vibechat/build.log         the compiler and generator output of every build (not the site's own output), capped
//
// One Recorder per dev loop (cargo-dev, go-dev write it from inside the tools jail; the host writes it for a Vite
// dev server). Phases:
//
//	idle      nothing has been built since the preview started
//	building  a build runs (Begin was called, Finish was not)
//	ready     the last build succeeded and the site it produced is up
//	failed    the last build failed, or the site did not come up (Error says why); a site built earlier may still be
//	          running: LastGood says which build it came from
//
// Heartbeat is deliberately not here: a timestamp that moves every few seconds says nothing about the build. The
// host adds its own heartbeat next to this state.
package buildstate

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Phase of the last build.
type Phase string

const (
	Idle     Phase = "idle"
	Building Phase = "building"
	Ready    Phase = "ready"
	Failed   Phase = "failed"
)

const (
	// Dir is the folder (relative to the project) that holds the files.
	Dir = ".vibechat"
	// StateFile and LogFile are the file names inside Dir.
	StateFile = "build-state.json"
	LogFile   = "build.log"

	// LogCap is the size at which build.log is rotated to build.log.1 (so at most about twice this stays on disk).
	LogCap = 256 << 10
	// BuildCap is how much output one build may add to the log; the rest is dropped with a note.
	BuildCap = 512 << 10
	// ErrorCap is the size of the error summary kept in the state.
	ErrorCap = 1500

	stepWriteEvery = 500 * time.Millisecond
)

// Good is the build the running site came from.
type Good struct {
	BuildID           int    `json:"buildId"`
	SourceRevision    string `json:"sourceRevision,omitempty"`
	SourceFingerprint string `json:"sourceFingerprint"`
	FinishedAt        string `json:"finishedAt"`
}

// State is build-state.json.
type State struct {
	Runner string `json:"runner"`
	Phase  Phase  `json:"phase"`
	// BuildID counts the builds since the project folder got its first state file; 0 before any.
	BuildID int `json:"buildId"`
	// SourceRevision is the git commit (HEAD of the project folder, 12 hex) the build started from; "" without git.
	// SourceFingerprint is a hash of the build inputs on disk (path, size, mtime) when the build started: it is
	// what the dev loop itself watches, so "the same fingerprint as now" means "this build has your change".
	SourceRevision    string `json:"sourceRevision,omitempty"`
	SourceFingerprint string `json:"sourceFingerprint,omitempty"`
	StartedAt         string `json:"buildStartedAt,omitempty"`
	FinishedAt        string `json:"buildFinishedAt,omitempty"`
	DurationMs        int64  `json:"durationMs,omitempty"`
	Step              string `json:"step,omitempty"`
	Compiled          int    `json:"compiled,omitempty"`
	// Error is the trimmed compiler error of a failed build ("" otherwise); the full output is in build.log.
	Error    string `json:"error,omitempty"`
	LastGood *Good  `json:"lastGood,omitempty"`
}

// Recorder writes the state and the log of one project. Safe for concurrent use.
type Recorder struct {
	dir    string
	runner string
	now    func() time.Time
	fp     func() string // the build inputs' fingerprint text (hashed here)

	mu       sync.Mutex
	st       State
	started  time.Time
	logged   int // bytes added to the log by this build
	dropped  bool
	lastSave time.Time
	buf      bytes.Buffer // output of this build, for the error summary (bounded)
	exact    bool
	partial  string // unfinished last line from Write
	pending  bool   // a delayed write of the state is scheduled
}

// New is a Recorder for the project folder dir. fp answers the fingerprint text of the build inputs (cheap, may be nil).
// It resumes the build number and the last good build from an existing state file, and marks nothing as building: a
// Recorder starts idle.
func New(dir, runner string, fp func() string) *Recorder {
	r := &Recorder{dir: dir, runner: runner, now: time.Now, fp: fp}
	r.st = State{Runner: runner, Phase: Idle}
	if old, err := Read(dir); err == nil {
		r.st.BuildID, r.st.LastGood = old.BuildID, old.LastGood
	}
	r.saveLocked(true)
	return r
}

// SetClock replaces the clock (tests).
func (r *Recorder) SetClock(now func() time.Time) { r.mu.Lock(); r.now = now; r.mu.Unlock() }

// Begin starts build number BuildID+1: the phase is building and a header goes to the log.
func (r *Recorder) Begin(step string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	r.started = now
	prev := r.st
	r.st = State{Runner: r.runner, Phase: Building, BuildID: prev.BuildID + 1, StartedAt: stamp(now), Step: step, LastGood: prev.LastGood}
	if r.fp != nil {
		r.st.SourceFingerprint = Hash(r.fp())
	}
	r.st.SourceRevision = Head(r.dir)
	r.logged, r.dropped, r.partial = 0, false, ""
	r.buf.Reset()
	r.rotateLocked()
	r.appendLocked(fmt.Sprintf("=== build #%d started %s (revision %s, sources %s) ===\n", r.st.BuildID, r.st.StartedAt, orDash(r.st.SourceRevision), orDash(r.st.SourceFingerprint)))
	r.saveLocked(true)
}

// Step records what the build is doing now and how many units (crates) are done.
func (r *Recorder) Step(step string, compiled int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.st.Phase != Building {
		return
	}
	r.st.Step, r.st.Compiled = step, compiled
	r.saveLocked(false)
}

// Line adds one line of output to the log; while a build runs it also feeds the error summary.
func (r *Recorder) Line(line string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.st.Phase == Building && r.buf.Len() < 4*BuildCap {
		r.buf.WriteString(line)
		r.buf.WriteByte('\n')
	}
	r.appendLocked(line + "\n")
}

// Write makes a Recorder an io.Writer for whole-output sinks (a command's stdout and stderr): it logs whole lines, and
// keeps an unfinished last line until the rest arrives (or the build ends).
func (r *Recorder) Write(p []byte) (int, error) {
	r.mu.Lock()
	r.partial += string(p)
	var lines []string
	for {
		i := strings.IndexByte(r.partial, '\n')
		if i < 0 {
			break
		}
		lines = append(lines, strings.TrimRight(r.partial[:i], "\r"))
		r.partial = r.partial[i+1:]
	}
	if len(r.partial) > 64<<10 {
		lines, r.partial = append(lines, r.partial), ""
	}
	r.mu.Unlock()
	for _, l := range lines {
		r.Line(l)
	}
	return len(p), nil
}

func (r *Recorder) flushPartialLocked() {
	if r.partial != "" && r.st.Phase == Building {
		p := strings.TrimRight(r.partial, "\r\n")
		r.partial = ""
		r.buf.WriteString(p + "\n")
		r.appendLocked(p + "\n")
	}
	r.partial = ""
}

// Succeed ends the build as ready: the site is up (or, for a Vite dev server, the sources transform).
func (r *Recorder) Succeed() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.st.Phase != Building {
		return
	}
	r.finishLocked(Ready, "")
}

// Fail ends the build as failed. detail is the error text; when empty the summary is taken from the logged output.
func (r *Recorder) Fail(detail string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.st.Phase != Building {
		// A site that dies later (after ready) is a failure too: record it without a new build number.
		if r.st.Phase == Ready {
			r.st.Phase, r.st.Error = Failed, Summarize(detail)
			r.appendLocked("=== " + oneLine(detail) + " ===\n")
			r.saveLocked(true)
		}
		return
	}
	r.finishLocked(Failed, detail)
}

// FailText is Fail with an error that is exactly text (trimmed), not mixed with the logged build output: for a failure
// the build output does not explain, such as a site that died while it started.
func (r *Recorder) FailText(text string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.st.Phase != Building {
		return
	}
	r.exact = true
	r.finishLocked(Failed, text)
}

func (r *Recorder) finishLocked(p Phase, detail string) {
	r.flushPartialLocked()
	now := r.now()
	finished, dur := stamp(now), now.Sub(r.started).Milliseconds()
	secs := float64(dur) / 1000
	// The trailer goes to the log while the phase is still building (output between builds may rotate the log; a
	// build's own last line must not), and even after the build's output was cut.
	if p == Failed {
		detail = strings.TrimSpace(detail)
		exact := r.exact
		r.exact = false
		// The compiler's own words say more than the reason that came with them ("exit status 101").
		if sum := Summarize(r.buf.String()); sum != "" && !exact {
			r.st.Error = sum
		} else {
			r.st.Error = Summarize(detail)
		}
		r.trailerLocked(fmt.Sprintf("=== build #%d failed after %.1fs ===\n", r.st.BuildID, secs))
	} else {
		r.st.Error = ""
		r.st.LastGood = &Good{BuildID: r.st.BuildID, SourceRevision: r.st.SourceRevision, SourceFingerprint: r.st.SourceFingerprint, FinishedAt: finished}
		r.trailerLocked(fmt.Sprintf("=== build #%d ready after %.1fs ===\n", r.st.BuildID, secs))
	}
	r.st.Phase, r.st.FinishedAt, r.st.DurationMs, r.st.Step = p, finished, dur, ""
	r.saveLocked(true)
}

// State is a copy of the current state.
func (r *Recorder) State() State { r.mu.Lock(); defer r.mu.Unlock(); return r.st }

func (r *Recorder) saveLocked(force bool) {
	if !force {
		if wait := stepWriteEvery - r.now().Sub(r.lastSave); wait > 0 {
			// Too soon after the last write: write the latest state a moment later, so the last step before a quiet
			// stretch is not lost.
			if !r.pending {
				r.pending = true
				time.AfterFunc(wait, func() {
					r.mu.Lock()
					defer r.mu.Unlock()
					r.pending = false
					if r.st.Phase == Building { // anything else was saved when it ended
						r.saveLocked(true)
					}
				})
			}
			return
		}
	}
	r.lastSave = r.now()
	raw, _ := json.MarshalIndent(r.st, "", "  ")
	_ = writeFile(r.dir, Dir+"/"+StateFile, append(raw, '\n'), false)
}

// trailerLocked writes the closing line of a build, whatever the cap cut.
func (r *Recorder) trailerLocked(s string) {
	r.logged += len(s)
	_ = writeFile(r.dir, Dir+"/"+LogFile, []byte(s), true)
}

func (r *Recorder) appendLocked(s string) {
	if r.st.Phase != Building && r.logged > LogCap {
		// Output between builds (a dev server's own lines) never grows the log without bound.
		r.rotateLocked()
		r.logged, r.dropped = 0, false
	}
	if r.dropped {
		return
	}
	if r.logged+len(s) > BuildCap {
		r.dropped = true
		s = fmt.Sprintf("[VibeChat] this build's output passed %d KiB; the rest is not kept here]\n", BuildCap>>10)
	}
	r.logged += len(s)
	_ = writeFile(r.dir, Dir+"/"+LogFile, []byte(s), true)
}

// rotateLocked moves build.log to build.log.1 once it is over LogCap (the older .1 is dropped).
func (r *Recorder) rotateLocked() {
	root, err := os.OpenRoot(r.dir)
	if err != nil {
		return
	}
	defer root.Close()
	if st, err := root.Stat(Dir + "/" + LogFile); err == nil && st.Size() > LogCap {
		_ = root.Remove(Dir + "/" + LogFile + ".1")
		_ = root.Rename(Dir+"/"+LogFile, Dir+"/"+LogFile+".1")
	}
}

// writeFile writes rel inside dir through os.Root (a link planted as .vibechat or inside it never leads out of dir).
func writeFile(dir, rel string, body []byte, appendTo bool) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	if st, err := root.Lstat(Dir); err == nil && !st.IsDir() {
		if err := root.Remove(Dir); err != nil {
			return err
		}
	}
	if err := root.Mkdir(Dir, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	if appendTo {
		f, err := root.OpenFile(rel, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
		if err != nil {
			return err
		}
		_, werr := f.Write(body)
		return errors.Join(werr, f.Close())
	}
	tmp := rel + ".tmp"
	_ = root.Remove(tmp)
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	_, werr := f.Write(body)
	if cerr := f.Close(); werr != nil || cerr != nil {
		_ = root.Remove(tmp)
		return errors.Join(werr, cerr)
	}
	return root.Rename(tmp, rel)
}

// Read is the state file of the project folder dir (a missing or unreadable file is an error).
func Read(dir string) (State, error) {
	var st State
	root, err := os.OpenRoot(dir)
	if err != nil {
		return st, err
	}
	defer root.Close()
	raw, err := root.ReadFile(Dir + "/" + StateFile)
	if err != nil {
		return st, err
	}
	if len(raw) > 1<<20 {
		return st, errors.New("build state too large")
	}
	return st, json.Unmarshal(raw, &st)
}

// ReadLog is the end of build.log of the project folder dir (at most max bytes, from a line start), "" if none.
func ReadLog(dir string, max int) string {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return ""
	}
	defer root.Close()
	f, err := root.Open(Dir + "/" + LogFile)
	if err != nil {
		return ""
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return ""
	}
	off := st.Size() - int64(max)
	if off < 0 {
		off = 0
	}
	buf := make([]byte, st.Size()-off)
	n, _ := f.ReadAt(buf, off)
	s := string(buf[:n])
	if off > 0 {
		if i := strings.IndexByte(s, '\n'); i >= 0 {
			s = s[i+1:]
		}
	}
	return s
}

// Hash is the short hash (16 hex) of a fingerprint text.
func Hash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:8])
}

// Head is the commit (12 hex) the project folder's git HEAD points at, read from .git without running git; "" when
// the folder is not a plain repository or HEAD is unborn.
func Head(dir string) string {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return ""
	}
	defer root.Close()
	raw, err := root.ReadFile(".git/HEAD")
	if err != nil {
		return ""
	}
	head := strings.TrimSpace(string(raw))
	if ref, ok := strings.CutPrefix(head, "ref: "); ok {
		if b, err := root.ReadFile(".git/" + ref); err == nil {
			head = strings.TrimSpace(string(b))
		} else if b, err := root.ReadFile(".git/packed-refs"); err == nil {
			head = ""
			for _, l := range strings.Split(string(b), "\n") {
				if f := strings.Fields(l); len(f) == 2 && f[1] == ref {
					head = f[0]
				}
			}
		} else {
			return ""
		}
	}
	if len(head) < 12 || strings.Trim(head, "0123456789abcdef") != "" {
		return ""
	}
	return head[:12]
}

var errLine = regexp.MustCompile(`(?m)^\s*(error(\[\w+\])?:|ERROR\b|Error:|# \S|.*\berror TS\d+|.*: error:|.*\[vite[^\]]*\].*[Ee]rror|.*Internal server error)`)

// Summarize is the part of compiler output worth showing in a status: from the first error line on, at most ErrorCap
// bytes; with no recognisable error line, the end of the output. Never more than ErrorCap bytes.
func Summarize(out string) string {
	out = strings.TrimSpace(out)
	if out == "" {
		return ""
	}
	if loc := errLine.FindStringIndex(out); loc != nil {
		out = out[loc[0]:]
		out = strings.TrimLeft(out, "\n")
		return strings.TrimSpace(clip(out, false))
	}
	return clip(out, true)
}

// clip keeps at most ErrorCap bytes (the end when tail, else the start), on a rune boundary, marked with an ellipsis.
func clip(s string, tail bool) string {
	if len(s) <= ErrorCap {
		return s
	}
	if tail {
		s = s[len(s)-ErrorCap:]
		for len(s) > 0 && !utf8.RuneStart(s[0]) {
			s = s[1:]
		}
		return "…" + s
	}
	s = s[:ErrorCap]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s + "…"
}

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// Tail keeps the last Max bytes written to it until Freeze; it is how a dev loop gets the first output of a site that
// failed to start (a panic, a bad migration) into the failed build's error, without keeping the site's whole output.
type Tail struct {
	Max int

	mu     sync.Mutex
	b      []byte
	frozen bool
}

func (t *Tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.frozen {
		t.b = append(t.b, p...)
		if max := t.Max; max > 0 && len(t.b) > max {
			t.b = t.b[len(t.b)-max:]
		}
	}
	return len(p), nil
}

// Freeze stops keeping output (the site is up).
func (t *Tail) Freeze() { t.mu.Lock(); t.frozen = true; t.mu.Unlock() }

// Reset starts keeping output again (a new start of the site).
func (t *Tail) Reset() { t.mu.Lock(); t.b, t.frozen = nil, false; t.mu.Unlock() }

func (t *Tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.ToValidUTF8(string(t.b), "")
}
