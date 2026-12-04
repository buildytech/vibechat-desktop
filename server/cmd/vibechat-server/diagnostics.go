package main

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/buildytech/vibechat-desktop/internal/appid"
	"github.com/buildytech/vibechat-desktop/server/internal/procgroup"
)

// Diagnostics without SSH (Settings > Server, host.Diagnostics): the service journal (memory when the journal is not
// readable), `vibechat-server doctor` run as the service, and a ZIP report. Every text goes through redact.

// logRing keeps the server's last log lines of this run (the fallback when journalctl cannot read the journal).
type logRing struct {
	mu    sync.Mutex
	lines []string
	part  string
	max   int
}

func newLogRing(max int) *logRing { return &logRing{max: max} }

func (r *logRing) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.part + string(p)
	parts := strings.Split(s, "\n")
	r.part = parts[len(parts)-1]
	r.lines = append(r.lines, parts[:len(parts)-1]...)
	if n := len(r.lines); n > r.max {
		r.lines = append([]string(nil), r.lines[n-r.max:]...)
	}
	return len(p), nil
}

func (r *logRing) tail(n int) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	l := r.lines
	if len(l) > n {
		l = l[len(l)-n:]
	}
	return strings.Join(l, "\n")
}

// secretRes are shapes of secrets that may end up in a log line (the known values are replaced first).
var secretRes = []*regexp.Regexp{
	regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----`),
	regexp.MustCompile(`(?i)(bearer\s+)[A-Za-z0-9._~+/=-]{8,}`),
	regexp.MustCompile(`(?i)((?:api[_-]?key|access[_-]?key|secret|token|password|passwd|ticket)["']?\s*[=:]\s*["']?)[^\s"'&,;]{6,}`),
	regexp.MustCompile(`\b(?:key|crsr|sk|sk-proj|sk-ant|ghp|gho|github_pat|xox[abp])[_-][A-Za-z0-9_-]{16,}`),
	regexp.MustCompile(`AGE-SECRET-KEY-1[0-9A-Z]{20,}`),
}

// redact replaces the known secret values and anything shaped like a secret with [redacted].
func redact(s string, known []string) string {
	sort.Slice(known, func(i, j int) bool { return len(known[i]) > len(known[j]) })
	for _, k := range known {
		if k = strings.TrimSpace(k); len(k) >= 6 {
			s = strings.ReplaceAll(s, k, "[redacted]")
		}
	}
	for i, re := range secretRes {
		if i == 1 || i == 2 {
			s = re.ReplaceAllString(s, "${1}[redacted]")
			continue
		}
		s = re.ReplaceAllString(s, "[redacted]")
	}
	return s
}

var secretEnvRe = regexp.MustCompile(`(?i)(KEY|TOKEN|SECRET|PASSWORD|PASSWD)`)

// serverDiag is host.Diagnostics of vibechat-server.
type serverDiag struct {
	p    paths
	ring *logRing
	// run runs a command with a deadline (tests replace it).
	run func(ctx context.Context, name string, args ...string) ([]byte, int, error)
	// doctor is `vibechat-server doctor` in this process (the same checks, the service's own user and limits).
	doctor func(out io.Writer) int
}

func newServerDiag(p paths, listen string, ring *logRing) *serverDiag {
	return &serverDiag{p: p, ring: ring, run: runCmd, doctor: func(out io.Writer) int { return doctor(p, listen, out) }}
}

func runCmd(ctx context.Context, name string, args ...string) ([]byte, int, error) {
	cmd := procgroup.CommandContext(ctx, name, args...)
	cmd.Env = os.Environ()
	out, err := cmd.CombinedOutput()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code, err = ee.ExitCode(), nil
	}
	return out, code, err
}

// known are this server's secret values: the Cursor key and secret-looking environment variables (provider keys).
func (d *serverDiag) known() []string {
	var out []string
	if k, _ := d.p.keys().Key(); k != "" {
		out = append(out, k)
	}
	for _, kv := range os.Environ() {
		name, v, _ := strings.Cut(kv, "=")
		if secretEnvRe.MatchString(name) && len(v) >= 6 {
			out = append(out, v)
		}
	}
	return out
}

func (d *serverDiag) Logs(ctx context.Context, lines int) (string, string, error) {
	out, code, err := d.run(ctx, "journalctl", "-u", "vibechat-server", "-u", "vibechat-update", "-n", fmt.Sprint(lines), "--no-pager", "-o", "short-iso", "-q")
	text := strings.TrimRight(string(out), "\n")
	if err == nil && code == 0 && text != "" && !strings.Contains(text, "No journal files") && !strings.Contains(text, "insufficient permissions") {
		return redact(text, d.known()), "journal", nil
	}
	return redact(d.ring.tail(lines), d.known()), "memory", nil
}

func (d *serverDiag) Doctor(ctx context.Context) (string, bool, error) {
	var out bytes.Buffer
	done := make(chan int, 1)
	go func() { done <- d.doctor(&out) }()
	select {
	case code := <-done:
		return redact(strings.TrimRight(out.String(), "\n"), d.known()), code == 0, nil
	case <-ctx.Done():
		return "", false, fmt.Errorf("doctor: %w", ctx.Err())
	}
}

func (d *serverDiag) Report(ctx context.Context) ([]byte, string, error) {
	now := time.Now().UTC()
	var sys strings.Builder
	fmt.Fprintf(&sys, "vibechat-server %s %s/%s\nreport made %s\ndata %s\n", appid.Version, runtime.GOOS, runtime.GOARCH, now.Format(time.RFC3339), d.p.data)
	if raw, err := os.ReadFile(d.p.instanceID()); err == nil {
		fmt.Fprintf(&sys, "instance %s\n", strings.TrimSpace(string(raw)))
	}
	for _, c := range [][]string{{"uname", "-a"}, {"cat", "/etc/os-release"}, {"uptime"}, {"free", "-m"}, {"df", "-h", d.p.data, "/tmp"}, {"nproc"}} {
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		out, _, err := d.run(cctx, c[0], c[1:]...)
		cancel()
		fmt.Fprintf(&sys, "\n$ %s\n", strings.Join(c, " "))
		if err != nil {
			fmt.Fprintf(&sys, "(%v)\n", err)
			continue
		}
		sys.Write(out)
	}
	doc, ok, err := d.Doctor(ctx)
	if err != nil {
		doc = "doctor did not run: " + err.Error()
	} else if !ok {
		doc += "\n\n(doctor found a FAIL line)"
	}
	logs, source, _ := d.Logs(ctx, 2000)
	files := []struct{ name, body string }{
		{"system.txt", redact(sys.String(), d.known())},
		{"doctor.txt", doc + "\n"},
		{"log-" + source + ".txt", logs + "\n"},
		{"README.txt", "BuildY VibeChat server report. Keys, tokens and passwords are replaced by [redacted]; check the files before you share them.\n"},
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, f := range files {
		w, err := zw.CreateHeader(&zip.FileHeader{Name: f.name, Method: zip.Deflate, Modified: now})
		if err != nil {
			return nil, "", err
		}
		if _, err := w.Write([]byte(f.body)); err != nil {
			return nil, "", err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, "", err
	}
	return buf.Bytes(), "vibechat-report-" + now.Format("20060102-150405") + ".zip", nil
}
