package buildstate

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time      { return c.t }
func (c *clock) add(d time.Duration) { c.t = c.t.Add(d) }

func newRec(t *testing.T, fp *string) (*Recorder, *clock, string) {
	t.Helper()
	dir := t.TempDir()
	c := &clock{t: time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)}
	r := New(dir, "test", func() string { return *fp })
	r.SetClock(c.now)
	return r, c, dir
}

func TestStateMachineIdleBuildingReadyFailed(t *testing.T) {
	fp := "a 1 1\n"
	r, c, dir := newRec(t, &fp)
	if st := r.State(); st.Phase != Idle || st.BuildID != 0 {
		t.Fatalf("new: %+v", st)
	}
	if st, err := Read(dir); err != nil || st.Phase != Idle {
		t.Fatalf("file after New: %+v %v", st, err)
	}

	r.Begin("cargo build")
	st := r.State()
	if st.Phase != Building || st.BuildID != 1 || st.StartedAt != "2026-12-06T12:00:00Z" || st.FinishedAt != "" || st.SourceFingerprint != Hash(fp) || st.Step != "cargo build" {
		t.Fatalf("begin: %+v", st)
	}
	c.add(2500 * time.Millisecond)
	r.Line("   Compiling demo v0.1.0")
	r.Step("Compiling demo v0.1.0", 1)
	r.Succeed()
	st = r.State()
	if st.Phase != Ready || st.FinishedAt != "2026-12-06T12:00:02Z" || st.DurationMs != 2500 || st.Error != "" || st.Step != "" || st.Compiled != 1 ||
		st.LastGood == nil || st.LastGood.BuildID != 1 || st.LastGood.SourceFingerprint != Hash(fp) {
		t.Fatalf("succeed: %+v", st)
	}

	// A second build on other sources fails: the error is the trimmed compiler error, lastGood stays build 1.
	fp = "a 2 2\n"
	c.add(time.Minute)
	r.Begin("cargo build")
	r.Line("warning: unused variable `x`")
	r.Line("error[E0425]: cannot find value `y` in this scope")
	r.Line(" --> src/main.rs:3:5")
	r.Line("error: could not compile `demo`")
	r.Fail("exit status 101")
	st = r.State()
	if st.Phase != Failed || st.BuildID != 2 || !strings.HasPrefix(st.Error, "error[E0425]") || strings.Contains(st.Error, "unused variable") ||
		st.LastGood.BuildID != 1 || st.SourceFingerprint != Hash("a 2 2\n") {
		t.Fatalf("fail: %+v", st)
	}
	// The file carries the same.
	got, err := Read(dir)
	if err != nil || got.Phase != Failed || got.Error != st.Error || got.LastGood.BuildID != 1 {
		t.Fatalf("file: %+v %v", got, err)
	}

	// Calls outside a build do nothing: no phantom ready, no step on an idle recorder.
	r.Succeed()
	r.Step("x", 9)
	if r.State().Phase != Failed || r.State().Step != "" {
		t.Fatalf("outside a build: %+v", r.State())
	}
}

func TestSiteThatDiesAfterReadyFailsWithoutANewBuildNumber(t *testing.T) {
	fp := "x"
	r, _, _ := newRec(t, &fp)
	r.Begin("go build")
	r.Succeed()
	r.Fail("the dev server exited (exit status 2)\npanic: boom")
	st := r.State()
	if st.Phase != Failed || st.BuildID != 1 || !strings.Contains(st.Error, "panic: boom") || st.LastGood == nil {
		t.Fatalf("%+v", st)
	}
}

func TestFailTextIsExactlyTheReason(t *testing.T) {
	fp := "x"
	r, _, dir := newRec(t, &fp)
	r.Begin("starting")
	r.Line("    Finished dev [unoptimized] target(s)")
	r.Line("error: this line is compile-looking output of an earlier step")
	r.FailText("The site exited right after it started\nthread main panicked: no such table")
	if st := r.State(); strings.Contains(st.Error, "Finished") || strings.Contains(st.Error, "compile-looking") || !strings.Contains(st.Error, "no such table") {
		t.Fatalf("%+v", st)
	}
	if log := ReadLog(dir, 1<<20); !strings.Contains(log, "compile-looking") || !strings.Contains(log, "failed after") {
		t.Fatalf("log:\n%s", log)
	}
}

func TestNewResumesTheBuildNumberAndLastGoodButStartsIdle(t *testing.T) {
	fp := "x"
	r, _, dir := newRec(t, &fp)
	r.Begin("a")
	r.Succeed()
	r.Begin("b")
	r.Fail("x")
	// A new preview run (the host or the loop starts again in the same folder): never trust the old phase.
	r2 := New(dir, "test", nil)
	st := r2.State()
	if st.Phase != Idle || st.BuildID != 2 || st.LastGood == nil || st.LastGood.BuildID != 1 || st.Error != "" {
		t.Fatalf("%+v", st)
	}
	if onDisk, _ := Read(dir); onDisk.Phase != Idle {
		t.Fatalf("a stale ready or failed is still on disk: %+v", onDisk)
	}
	r2.Begin("c")
	if r2.State().BuildID != 3 {
		t.Fatalf("%+v", r2.State())
	}
}

func TestWriteLogsWholeLinesAcrossChunks(t *testing.T) {
	fp := "x"
	r, _, dir := newRec(t, &fp)
	r.Begin("go build")
	_, _ = r.Write([]byte("# example.com/site\n./main.go:5:2: undef"))
	_, _ = r.Write([]byte("ined: x\r\n./main.go:6:1: syntax error"))
	r.Fail("exit status 1")
	log := ReadLog(dir, 1<<20)
	for _, want := range []string{"\n# example.com/site\n", "\n./main.go:5:2: undefined: x\n", "\n./main.go:6:1: syntax error\n"} {
		if !strings.Contains(log, want) {
			t.Errorf("log lacks %q:\n%s", want, log)
		}
	}
	// A Go build failure starts at its package header.
	if st := r.State(); !strings.Contains(st.Error, "# example.com/site") || !strings.Contains(st.Error, "undefined: x") {
		t.Fatalf("%+v", st)
	}
}

func TestLogIsCappedAndRotated(t *testing.T) {
	fp := "x"
	r, _, dir := newRec(t, &fp)
	chunk := strings.Repeat("x", 1000)
	// One runaway build stops at BuildCap and says so.
	r.Begin("loud")
	for i := 0; i < 2*BuildCap/1000; i++ {
		r.Line(chunk)
	}
	r.Succeed()
	st, err := os.Stat(filepath.Join(dir, Dir, LogFile))
	if err != nil || st.Size() > BuildCap+4096 {
		t.Fatalf("one build wrote %v bytes (%v)", st, err)
	}
	if log := ReadLog(dir, 2*BuildCap); !strings.Contains(log, "the rest is not kept here") || !strings.HasSuffix(log, "=== build #1 ready after 0.0s ===\n") {
		t.Fatalf("the cut is not announced (%d bytes, tail %q)", len(log), log[max(0, len(log)-100):])
	}
	// The next build finds the log over LogCap: it rotates to build.log.1 and starts a fresh file.
	r.Begin("next")
	r.Succeed()
	if _, err := os.Stat(filepath.Join(dir, Dir, LogFile+".1")); err != nil {
		t.Fatalf("no rotation: %v", err)
	}
	cur, _ := os.ReadFile(filepath.Join(dir, Dir, LogFile))
	if len(cur) > 1024 || !strings.Contains(string(cur), "=== build #2 started") {
		t.Fatalf("fresh log is %d bytes:\n%s", len(cur), cur)
	}
	// ReadLog reads only the end, from a line start.
	r.Begin("tail")
	for i := 0; i < 50; i++ {
		r.Line("line " + strings.Repeat("y", 40))
	}
	r.Succeed()
	tail := ReadLog(dir, 500)
	if len(tail) > 500 || !strings.HasPrefix(tail, "line ") || !strings.Contains(tail, "=== build #3 ready") {
		t.Fatalf("tail (%d): %q", len(tail), tail)
	}
}

func TestOutputBetweenBuildsDoesNotGrowTheLogWithoutBound(t *testing.T) {
	fp := "x"
	r, _, dir := newRec(t, &fp)
	r.Begin("start")
	r.Succeed()
	for i := 0; i < 3*LogCap/100; i++ {
		r.Line(strings.Repeat("h", 99)) // dev server lines after the build
	}
	size := func(n string) int64 {
		st, err := os.Stat(filepath.Join(dir, Dir, n))
		if err != nil {
			return 0
		}
		return st.Size()
	}
	if size(LogFile) > 2*LogCap || size(LogFile)+size(LogFile+".1") > 4*LogCap {
		t.Fatalf("log %d, rotated %d", size(LogFile), size(LogFile+".1"))
	}
}

func TestSummarize(t *testing.T) {
	for name, tc := range map[string]struct{ in, want, banned string }{
		"cargo":     {"   Compiling a\nwarning: w\nerror[E0308]: mismatched\n  --> x.rs:1\n", "error[E0308]: mismatched", "Compiling"},
		"go":        {"go: downloading x\n# example.com/site/cmd\n./a.go:3:1: syntax error\n", "# example.com/site/cmd", "downloading"},
		"tsc":       {"ok\nsrc/a.ts(1,2): error TS2304: Cannot find name 'x'.\n", "src/a.ts(1,2): error TS2304", "ok"},
		"vite":      {"1:01:26 AM [vite] Internal server error: bad\n  Plugin: x\n", "1:01:26 AM [vite] Internal server error", ""},
		"no marker": {"line1\nline2", "line1\nline2", ""},
	} {
		got := Summarize(tc.in)
		if !strings.HasPrefix(got, tc.want) || (tc.banned != "" && strings.Contains(got, tc.banned)) {
			t.Errorf("%s: %q", name, got)
		}
	}
	long := "error: " + strings.Repeat("é", ErrorCap)
	if got := Summarize(long); len(got) > ErrorCap+4 || !strings.HasSuffix(got, "…") || strings.ContainsRune(got, '\uFFFD') {
		t.Errorf("long head: %d bytes", len(got))
	}
	tail := strings.Repeat("\u0451", ErrorCap)
	if got := Summarize(tail); len(got) > ErrorCap+4 || !strings.HasPrefix(got, "…") || strings.ContainsRune(got, '\uFFFD') {
		t.Errorf("long tail: %d bytes", len(got))
	}
	if Summarize("  \n") != "" {
		t.Error("blank")
	}
}

func TestHeadReadsGitWithoutGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("needs git")
	}
	dir := t.TempDir()
	run := func(args ...string) string {
		c := exec.Command("git", append([]string{"-C", dir, "-c", "user.email=a@b", "-c", "user.name=a"}, args...)...)
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("init", "-q", "-b", "main")
	if Head(dir) != "" {
		t.Fatal("unborn HEAD")
	}
	_ = os.WriteFile(filepath.Join(dir, "a"), []byte("a"), 0o644)
	run("add", "a")
	run("commit", "-q", "-m", "one")
	want := run("rev-parse", "--short=12", "HEAD")
	if got := Head(dir); got != want {
		t.Fatalf("loose ref: %q want %q", got, want)
	}
	run("pack-refs", "--all")
	if got := Head(dir); got != want {
		t.Fatalf("packed ref: %q want %q", got, want)
	}
	if Head(t.TempDir()) != "" {
		t.Fatal("no repository")
	}
}

func TestWritesStayInsideTheProjectFolder(t *testing.T) {
	fp := "x"
	dir, outside := t.TempDir(), t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, Dir)); err != nil {
		t.Skip("no symlinks here")
	}
	r := New(dir, "test", func() string { return fp })
	r.Begin("a")
	r.Line("hello")
	r.Succeed()
	if ents, _ := os.ReadDir(outside); len(ents) != 0 {
		t.Fatalf("wrote through a link: %v", ents)
	}
	if st, err := Read(dir); err != nil || st.Phase != Ready {
		t.Fatalf("%+v %v", st, err)
	}
}

func TestTailKeepsTheEndUntilFrozen(t *testing.T) {
	tl := &Tail{Max: 10}
	_, _ = tl.Write([]byte("0123456789abcdef"))
	if tl.String() != "6789abcdef" {
		t.Fatalf("%q", tl.String())
	}
	tl.Freeze()
	_, _ = tl.Write([]byte("zzz"))
	if tl.String() != "6789abcdef" {
		t.Fatalf("frozen: %q", tl.String())
	}
	tl.Reset()
	_, _ = tl.Write([]byte("ok"))
	if tl.String() != "ok" {
		t.Fatalf("reset: %q", tl.String())
	}
}
