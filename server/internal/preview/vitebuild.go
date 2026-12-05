package preview

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/buildytech/vibechat-desktop/server/internal/buildstate"
)

// A Vite dev server has no build step: it compiles a module when a browser asks for it, so a broken edit shows up only
// when someone opens the preview. The cargo and Go loops report their builds themselves (package buildstate, written
// from inside the jail); for Vite the host does it: it watches the project's sources, and after a change it asks the
// dev server for the page and every module it imports (what a browser does on a reload) and records the answer:
// building while it asks, ready when every module transforms, failed with the dev server's own error message when one
// does not. Dependencies (/node_modules, /@vite, /@id) are not walked.

const (
	viteCrawlLimit   = 800
	viteCrawlTimeout = 90 * time.Second
	viteMaxErrors    = 3
	viteSettle       = 400 * time.Millisecond
)

type viteWatch struct {
	dir    string
	base   string // http://127.0.0.1:<dev port>
	rec    *buildstate.Recorder
	client *http.Client
	poll   time.Duration
	sink   *viteLineSink
	// since is when the last build ended: the dev server's error reports after it belong to the edits made since.
	since time.Time
	// sticky are the log-reported errors of files that have not been saved since: Vite reports a broken file once and
	// then serves its last good result, so a later build that does not touch the file must still say it is broken.
	sticky []*viteLogErr
}

// viteLineSink is the dev server's stdout and stderr as lines in build.log. It also picks out the dev server's own error
// reports ("Pre-transform error", "Internal server error"): Vite compiles a changed file by itself the moment it is saved
// (for hot reload) and reports a failure only in its log; asking for the module afterwards can answer the stale result,
// so the log is the one place that always says it. Each report is kept with its time and the file it names.
type viteLineSink struct {
	mu   sync.Mutex
	rec  *buildstate.Recorder
	part string
	cur  *viteLogErr
	errs []*viteLogErr
}

// viteLogErr is one error report of the dev server's log.
type viteLogErr struct {
	msg   string // the first line after "error: " (the dedupe key)
	lines []string
	file  string // the file the report names, "" if none
	at    time.Time
	last  time.Time
}

var (
	viteErrStart = regexp.MustCompile(`\[vite[^\]]*\]\s+(?:\([a-z]+\)\s+)?(?:Pre-transform error|Internal server error|error during build)[: ]\s*(.*)$`)
	viteLogStamp = regexp.MustCompile(`^\s*\d{1,2}:\d{2}:\d{2}(?:\s?[AP]M)?\s+\[vite`)
	viteFileLine = regexp.MustCompile(`^\s*File:\s+(\S+?)(?::\d+){0,2}\s*$`)
	viteFirstRef = regexp.MustCompile(`^(/\S+?)(?::\d+){0,2}(?:\s|$)`)
)

func (w *viteLineSink) Write(p []byte) (int, error) {
	w.mu.Lock()
	w.part += string(p)
	var lines []string
	for {
		i := strings.IndexByte(w.part, '\n')
		if i < 0 {
			break
		}
		lines = append(lines, strings.TrimRight(w.part[:i], "\r"))
		w.part = w.part[i+1:]
	}
	if len(w.part) > 64<<10 {
		lines, w.part = append(lines, w.part), ""
	}
	for _, l := range lines {
		w.scanLocked(l)
	}
	w.mu.Unlock()
	for _, l := range lines {
		w.rec.Line(l)
	}
	return len(p), nil
}

func (w *viteLineSink) scanLocked(line string) {
	now := time.Now()
	if m := viteErrStart.FindStringSubmatch(line); m != nil {
		w.finishLocked()
		e := &viteLogErr{msg: strings.TrimSpace(m[1]), at: now, last: now, lines: []string{line}}
		if f := viteFirstRef.FindStringSubmatch(e.msg); f != nil {
			e.file = f[1]
		}
		w.cur = e
		return
	}
	if w.cur == nil {
		return
	}
	if viteLogStamp.MatchString(line) {
		w.finishLocked()
		return
	}
	if len(w.cur.lines) < 40 {
		w.cur.lines = append(w.cur.lines, line)
	}
	w.cur.last = now
	if m := viteFileLine.FindStringSubmatch(line); m != nil {
		w.cur.file = m[1]
	}
}

func (w *viteLineSink) finishLocked() {
	if w.cur != nil {
		w.errs = append(w.errs, w.cur)
		if len(w.errs) > 50 {
			w.errs = w.errs[len(w.errs)-50:]
		}
		w.cur = nil
	}
}

// reportsSince are the dev server's error reports logged after t (an unfinished one counts once it has been quiet for a
// moment), oldest first, each message once.
func (w *viteLineSink) reportsSince(t time.Time) []*viteLogErr {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.cur != nil && time.Since(w.cur.last) > 150*time.Millisecond {
		w.finishLocked()
	}
	var out []*viteLogErr
	seen := map[string]bool{}
	for _, e := range w.errs {
		if e.at.Before(t) || seen[e.msg] {
			continue
		}
		seen[e.msg] = true
		out = append(out, e)
	}
	return out
}

func (e *viteLogErr) text() string {
	var b strings.Builder
	b.WriteString("error: " + e.msg)
	for _, l := range e.lines[1:] {
		if strings.TrimSpace(l) == "" {
			continue
		}
		b.WriteString("\n" + l)
	}
	return b.String()
}

// viteFingerprint is the size and mtime of every source file of a Vite project (node_modules, build output, git and
// host folders left out).
func viteFingerprint(dir string) string {
	var b strings.Builder
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if p != dir {
				switch d.Name() {
				case ".git", "node_modules", ".vibechat", ".cursor", "dist", ".svelte-kit", ".vite", ".next", "coverage", "target":
					return fs.SkipDir
				}
			}
			return nil
		}
		info, err := d.Info()
		if err != nil || !info.Mode().IsRegular() {
			return nil
		}
		fmt.Fprintf(&b, "%s %d %d\n", p, info.Size(), info.ModTime().UnixNano())
		return nil
	})
	return b.String()
}

// run follows the dev server: the first check once it answers, then a check after every settled change, until ctx ends.
func (v *viteWatch) run(ctx context.Context, ready func(context.Context) bool) {
	if !ready(ctx) {
		return
	}
	last := viteFingerprint(v.dir)
	v.crawl(ctx)
	t := time.NewTicker(v.poll)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		fp := viteFingerprint(v.dir)
		if fp == last {
			continue
		}
		// An agent edit is several files: wait for the writes to settle.
		select {
		case <-ctx.Done():
			return
		case <-time.After(viteSettle):
		}
		last = viteFingerprint(v.dir)
		v.rec.Begin("Checking the changed sources")
		// Vite's own watcher drops its cached transform of a changed file a moment after the write.
		select {
		case <-ctx.Done():
			return
		case <-time.After(viteSettle):
		}
		v.crawl(ctx)
	}
}

var (
	viteModuleSrc = regexp.MustCompile(`<script[^>]*\btype=["']module["'][^>]*\bsrc=["']([^"']+)["']|<script[^>]*\bsrc=["']([^"']+)["'][^>]*\btype=["']module["']|<link[^>]*\bhref=["'](/[^"']+\.css)["']`)
	viteImport    = regexp.MustCompile(`(?:\bfrom|\bimport)\s*\(?\s*["'](/[^"']+)["']`)
)

// crawl asks for the page and walks the modules it imports; it ends the build the recorder has open.
func (v *viteWatch) crawl(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, viteCrawlTimeout)
	defer cancel()
	queue := []string{"/"}
	seen := map[string]bool{"/": true}
	var errs []string
	n := 0
	for len(queue) > 0 && n < viteCrawlLimit && len(errs) < viteMaxErrors {
		if ctx.Err() != nil {
			break
		}
		u := queue[0]
		queue = queue[1:]
		n++
		if n%10 == 0 {
			v.rec.Step("Checking modules", n)
		}
		code, ctype, body, err := v.get(ctx, u)
		if err != nil && ctx.Err() != nil {
			break
		}
		switch {
		case err != nil:
			errs = append(errs, "GET "+shortURL(u)+": "+err.Error())
			continue
		case code >= 500:
			msg := viteErrorText(body)
			v.rec.Line(fmt.Sprintf("[host check] %s answered %d: %s", shortURL(u), code, oneLine(msg, 300)))
			errs = append(errs, msg)
			continue
		case code >= 400:
			// A missing file the page refers to is the page's own 404, not a build failure: note it.
			v.rec.Line(fmt.Sprintf("[host check] %s answered %d", shortURL(u), code))
			continue
		}
		var refs []string
		switch {
		case u == "/" && strings.Contains(ctype, "html"):
			for _, m := range viteModuleSrc.FindAllStringSubmatch(string(body), -1) {
				refs = append(refs, firstNonEmpty(m[1], m[2], m[3]))
			}
		case strings.Contains(ctype, "javascript"), strings.Contains(ctype, "css"):
			for _, m := range viteImport.FindAllStringSubmatch(string(body), -1) {
				refs = append(refs, m[1])
			}
		}
		for _, r := range refs {
			if !localModule(r) || seen[r] {
				continue
			}
			seen[r] = true
			queue = append(queue, r)
		}
	}
	if v.sink != nil && ctx.Err() == nil {
		// Let the dev server's log catch up with what was asked, then add what it reported on its own.
		select {
		case <-ctx.Done():
		case <-time.After(250 * time.Millisecond):
		}
		errs = v.addLogErrors(errs)
	}
	v.since = time.Now()
	if ctx.Err() != nil && len(errs) == 0 {
		// The build was cut off (the preview stopped or the walk took too long): say so, do not claim ready.
		if deadlineExceeded(ctx) {
			v.rec.FailText("The check of the dev server's modules did not finish within " + viteCrawlTimeout.String())
		}
		return
	}
	v.rec.Step("Checked modules", n)
	if len(errs) > 0 {
		v.rec.FailText(strings.Join(errs, "\n\n"))
		return
	}
	v.rec.Line(fmt.Sprintf("[host check] %d modules transformed without errors", n))
	v.rec.Succeed()
}

// addLogErrors adds the errors the dev server reported in its log since the last build ended, and the earlier ones of files
// that have not been saved since, to errs (an error already there, with the same message, is not repeated).
func (v *viteWatch) addLogErrors(errs []string) []string {
	known := strings.Join(errs, "\n")
	for _, e := range v.sink.reportsSince(v.since) {
		if e.file != "" {
			v.sticky = append(v.sticky, e)
		}
	}
	// Retire the sticky errors whose file was saved after the report (or is gone): Vite says again if it is still broken.
	kept := v.sticky[:0]
	seen := map[string]bool{}
	for _, e := range v.sticky {
		if st, err := os.Stat(e.file); err != nil || st.ModTime().After(e.at) || seen[e.msg] {
			continue
		}
		seen[e.msg] = true
		kept = append(kept, e)
	}
	v.sticky = kept
	add := func(e *viteLogErr) {
		if len(errs) < viteMaxErrors && !strings.Contains(known, e.msg) {
			errs = append(errs, e.text())
			known += "\n" + e.msg
		}
	}
	for _, e := range v.sticky {
		add(e)
	}
	for _, e := range v.sink.reportsSince(v.since) {
		add(e)
	}
	return errs
}

func deadlineExceeded(ctx context.Context) bool { return ctx.Err() == context.DeadlineExceeded }

func (v *viteWatch) get(ctx context.Context, u string) (int, string, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, v.base+u, nil)
	if err != nil {
		return 0, "", nil, err
	}
	res, err := v.client.Do(req)
	if err != nil {
		return 0, "", nil, err
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	return res.StatusCode, res.Header.Get("content-type"), body, nil
}

// localModule: a project module the browser would fetch (not a dependency, not Vite's own client, not another origin).
func localModule(r string) bool {
	if !strings.HasPrefix(r, "/") || strings.HasPrefix(r, "//") {
		return false
	}
	for _, p := range []string{"/node_modules/", "/@", "/__"} {
		if strings.HasPrefix(r, p) {
			return false
		}
	}
	u, err := url.Parse(r)
	return err == nil && u.Host == ""
}

var viteErrJSON = regexp.MustCompile(`const error = (\{.*\})\s*$`)

// viteErrorText is the message of a Vite error page (its overlay carries the error as JSON: message and code frame), or
// the start of the body when it is not one.
func viteErrorText(body []byte) string {
	for _, line := range bytes.Split(body, []byte("\n")) {
		if m := viteErrJSON.FindSubmatch(bytes.TrimSpace(line)); m != nil {
			var e struct {
				Message string `json:"message"`
				Frame   string `json:"frame"`
				ID      string `json:"id"`
				Plugin  string `json:"plugin"`
			}
			if json.Unmarshal(m[1], &e) == nil && e.Message != "" {
				out := "error: " + e.Message
				if e.Plugin != "" {
					out += "\nplugin: " + e.Plugin
				}
				if e.Frame != "" {
					out += "\n" + e.Frame
				}
				return out
			}
		}
	}
	s := strings.TrimSpace(string(body))
	if len(s) > 600 {
		s = s[:600]
	}
	if s == "" {
		return "error: the dev server answered 500 with no message"
	}
	return "error: " + s
}

func shortURL(u string) string {
	if i := strings.IndexByte(u, '?'); i >= 0 {
		return u[:i] + "?…"
	}
	return u
}

func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > n {
		s = s[:n] + "…"
	}
	return s
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}
