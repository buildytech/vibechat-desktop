package host

import (
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type fsEnv struct {
	e    testEnv
	id   string
	root string
}

func newFsEnv(t *testing.T) fsEnv {
	t.Helper()
	e := newEnv(t, pinnedSeam(t), true)
	p := mustProject(t, e, "fsops")
	id := p["id"].(string)
	proj, err := e.host.opts.Store.Project(id)
	if err != nil {
		t.Fatal(err)
	}
	return fsEnv{e: e, id: id, root: proj.Path}
}

func (f fsEnv) op(t *testing.T, op string, body map[string]any) (int, map[string]any) {
	t.Helper()
	return call(t, f.e.host, "POST", "/projects/"+f.id+"/fs/"+op, body)
}

func (f fsEnv) write(t *testing.T, rel, content string) {
	t.Helper()
	abs := filepath.Join(f.root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (f fsEnv) read(t *testing.T, rel string) (string, bool) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(f.root, filepath.FromSlash(rel)))
	return string(b), err == nil
}

func (f fsEnv) exists(rel string) bool {
	_, err := os.Lstat(filepath.Join(f.root, filepath.FromSlash(rel)))
	return err == nil
}

func (f fsEnv) git(t *testing.T, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", f.root}, args...)...)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}

func wantStatus(t *testing.T, what string, got, want int, out map[string]any) {
	t.Helper()
	if got != want {
		t.Errorf("%s: status %d, want %d (%v)", what, got, want, out)
	}
}

// badPaths are refused by every operation, whatever it does with them: 400 for a malformed path, 403 for a path that
// is or lies inside a protected folder (.git, .cursor, .vibechat; see badStatus).
var badPaths = []string{
	"", "  ", "/etc/passwd", `\windows`, "C:/x", "../x", "a/../../x", "a/..", "..", ".", "a//b", "a/./b", "a\\b",
	".git", ".git/config", "src/.git/x", ".GIT/config", ".cursor", ".cursor/rules/r.mdc", "x/.CURSOR/y", ".vibechat", ".vibechat/preview.log", "x/.VibeChat/y",
	"a\x00b", "a\x01b", strings.Repeat("a", 300), strings.Repeat("a/", 600),
}

func badStatus(p string) int {
	for _, part := range strings.Split(p, "/") {
		if isProtectedName(part) {
			return http.StatusForbidden
		}
	}
	return http.StatusBadRequest
}

func TestFsCreate(t *testing.T) {
	f := newFsEnv(t)
	code, out := f.op(t, "create", map[string]any{"path": "src/new/file.ts", "type": "file"})
	wantStatus(t, "create file", code, 200, out)
	if out["path"] != "src/new/file.ts" || out["type"] != "file" {
		t.Fatal(out)
	}
	if c, ok := f.read(t, "src/new/file.ts"); !ok || c != "" {
		t.Fatal("empty file not created")
	}
	code, out = f.op(t, "create", map[string]any{"path": "notes.md", "type": "file", "content": "# hi\n"})
	wantStatus(t, "create with content", code, 200, out)
	if c, _ := f.read(t, "notes.md"); c != "# hi\n" {
		t.Fatalf("content %q", c)
	}
	code, out = f.op(t, "create", map[string]any{"path": "assets/img/", "type": "dir"})
	wantStatus(t, "create dir (trailing slash)", code, 200, out)
	if out["path"] != "assets/img" {
		t.Fatal(out)
	}
	if st, err := os.Stat(filepath.Join(f.root, "assets", "img")); err != nil || !st.IsDir() {
		t.Fatal("dir not created")
	}
	// An existing file or folder is never replaced.
	for _, typ := range []string{"file", "dir"} {
		code, _ = f.op(t, "create", map[string]any{"path": "notes.md", "type": typ})
		wantStatus(t, "create over a file ("+typ+")", code, 409, nil)
		code, _ = f.op(t, "create", map[string]any{"path": "assets", "type": typ})
		wantStatus(t, "create over a folder ("+typ+")", code, 409, nil)
	}
	if c, _ := f.read(t, "notes.md"); c != "# hi\n" {
		t.Fatal("existing file overwritten")
	}
	// A file where a folder is needed.
	code, _ = f.op(t, "create", map[string]any{"path": "notes.md/inner", "type": "file"})
	wantStatus(t, "parent is a file", code, 409, nil)
	code, _ = f.op(t, "create", map[string]any{"path": "x", "type": "symlink"})
	wantStatus(t, "unknown type", code, 400, nil)
	code, _ = f.op(t, "create", map[string]any{"path": "x", "type": "dir", "content": "no"})
	wantStatus(t, "dir with content", code, 400, nil)
	code, _ = f.op(t, "create", map[string]any{"path": "big.txt", "type": "file", "content": strings.Repeat("a", fileMaxBytes+1)})
	wantStatus(t, "over the editor limit", code, 413, nil)
	if f.exists("big.txt") {
		t.Fatal("oversized file created")
	}
	for _, bad := range badPaths {
		code, out = f.op(t, "create", map[string]any{"path": bad, "type": "file"})
		wantStatus(t, "create "+bad, code, badStatus(bad), out)
	}
	if f.exists(".git/config-new") || f.exists("a") {
		t.Fatal("a refused path left something behind")
	}
	// Recorded as one "Studio edits" commit, tree clean.
	if got := f.git(t, "log", "-1", "--format=%s"); got != "Studio edits" {
		t.Fatalf("last commit %q", got)
	}
	if st := f.git(t, "status", "--porcelain"); st != "" {
		t.Fatalf("dirty after the operations: %s", st)
	}
	if code, _ = call(t, f.e.host, "POST", "/projects/nope/fs/create", map[string]any{"path": "a", "type": "file"}); code != 404 {
		t.Fatal("unknown project:", code)
	}
}

func TestFsRename(t *testing.T) {
	f := newFsEnv(t)
	f.write(t, "src/a.ts", "A")
	f.write(t, "src/deep/b.ts", "B")
	f.write(t, "other.txt", "O")
	code, out := f.op(t, "rename", map[string]any{"from": "src/a.ts", "to": "src/renamed.ts"})
	wantStatus(t, "rename file", code, 200, out)
	if out["from"] != "src/a.ts" || out["path"] != "src/renamed.ts" || out["type"] != "file" {
		t.Fatal(out)
	}
	if f.exists("src/a.ts") {
		t.Fatal("source still there")
	}
	if c, _ := f.read(t, "src/renamed.ts"); c != "A" {
		t.Fatal("content lost")
	}
	// Move into a folder that does not exist yet.
	code, out = f.op(t, "rename", map[string]any{"from": "other.txt", "to": "moved/here/other.txt"})
	wantStatus(t, "move into new folders", code, 200, out)
	if c, _ := f.read(t, "moved/here/other.txt"); c != "O" {
		t.Fatal("not moved")
	}
	// A folder with everything in it.
	code, out = f.op(t, "rename", map[string]any{"from": "src", "to": "lib"})
	wantStatus(t, "rename dir", code, 200, out)
	if out["type"] != "dir" {
		t.Fatal(out)
	}
	if c, _ := f.read(t, "lib/deep/b.ts"); c != "B" || f.exists("src") {
		t.Fatal("folder not moved whole")
	}
	// Refused: a target that exists (nothing changes), the same path, into itself, a missing source.
	code, _ = f.op(t, "rename", map[string]any{"from": "lib/renamed.ts", "to": "moved/here/other.txt"})
	wantStatus(t, "onto an existing file", code, 409, nil)
	if c, _ := f.read(t, "moved/here/other.txt"); c != "O" || !f.exists("lib/renamed.ts") {
		t.Fatal("a refused rename changed files")
	}
	code, _ = f.op(t, "rename", map[string]any{"from": "lib", "to": "moved"})
	wantStatus(t, "onto an existing folder", code, 409, nil)
	code, _ = f.op(t, "rename", map[string]any{"from": "lib", "to": "lib"})
	wantStatus(t, "same path", code, 409, nil)
	code, _ = f.op(t, "rename", map[string]any{"from": "lib", "to": "lib/inside"})
	wantStatus(t, "into itself", code, 400, nil)
	code, _ = f.op(t, "rename", map[string]any{"from": "lib/renamed.ts", "to": "lib/renamed.ts/x"})
	wantStatus(t, "below itself", code, 400, nil)
	code, _ = f.op(t, "rename", map[string]any{"from": "ghost.txt", "to": "x.txt"})
	wantStatus(t, "missing source", code, 404, nil)
	for _, bad := range badPaths {
		code, out = f.op(t, "rename", map[string]any{"from": bad, "to": "fine.txt"})
		wantStatus(t, "rename from "+bad, code, badStatus(bad), out)
		code, out = f.op(t, "rename", map[string]any{"from": "lib/renamed.ts", "to": bad})
		wantStatus(t, "rename to "+bad, code, badStatus(bad), out)
	}
	if !f.exists("lib/renamed.ts") || f.exists("fine.txt") {
		t.Fatal("a refused rename changed files")
	}
	if got := f.git(t, "log", "-1", "--format=%s"); got != "Studio edits" {
		t.Fatalf("last commit %q", got)
	}
	// The history has the move as a rename, so it can be undone.
	if st := f.git(t, "status", "--porcelain"); st != "" {
		t.Fatalf("dirty: %s", st)
	}
}

func TestFsCopy(t *testing.T) {
	f := newFsEnv(t)
	f.write(t, "src/a.ts", "A")
	f.write(t, "src/deep/b.sh", "#!/bin/sh\n")
	if err := os.Chmod(filepath.Join(f.root, "src/deep/b.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	f.write(t, "src/.git/HEAD", "nested repo")
	if err := os.Symlink("a.ts", filepath.Join(f.root, "src", "link.ts")); err != nil {
		t.Fatal(err)
	}
	code, out := f.op(t, "copy", map[string]any{"from": "src/a.ts", "to": "src/a copy.ts"})
	wantStatus(t, "copy file", code, 200, out)
	if out["from"] != "src/a.ts" || out["path"] != "src/a copy.ts" || out["type"] != "file" {
		t.Fatal(out)
	}
	if c, _ := f.read(t, "src/a.ts"); c != "A" {
		t.Fatal("source changed")
	}
	if c, _ := f.read(t, "src/a copy.ts"); c != "A" {
		t.Fatal("copy content")
	}
	code, out = f.op(t, "copy", map[string]any{"from": "src", "to": "backup/src2"})
	wantStatus(t, "copy dir", code, 200, out)
	if out["type"] != "dir" || out["skipped"].(float64) != 2 {
		t.Fatalf("a symlink and a nested .git are left out and counted: %v", out)
	}
	if c, _ := f.read(t, "backup/src2/deep/b.sh"); c != "#!/bin/sh\n" {
		t.Fatal("nested file")
	}
	if st, _ := os.Stat(filepath.Join(f.root, "backup/src2/deep/b.sh")); st == nil || st.Mode().Perm()&0o100 == 0 {
		t.Fatal("the executable bit is lost")
	}
	if f.exists("backup/src2/link.ts") || f.exists("backup/src2/.git") {
		t.Fatal("a symlink or a nested .git was copied")
	}
	// Never over an existing target; the target keeps its content.
	code, _ = f.op(t, "copy", map[string]any{"from": "src/a.ts", "to": "src/a copy.ts"})
	wantStatus(t, "onto an existing file", code, 409, nil)
	code, _ = f.op(t, "copy", map[string]any{"from": "src", "to": "backup"})
	wantStatus(t, "onto an existing folder", code, 409, nil)
	code, _ = f.op(t, "copy", map[string]any{"from": "src/a.ts", "to": "src/a.ts"})
	wantStatus(t, "onto itself", code, 409, nil)
	code, _ = f.op(t, "copy", map[string]any{"from": "src", "to": "src/inner"})
	wantStatus(t, "into itself", code, 400, nil)
	code, _ = f.op(t, "copy", map[string]any{"from": "ghost", "to": "x"})
	wantStatus(t, "missing source", code, 404, nil)
	code, _ = f.op(t, "copy", map[string]any{"from": "src/link.ts", "to": "linkcopy.ts"})
	wantStatus(t, "a symlink as the source", code, 400, nil)
	for _, bad := range badPaths {
		code, out = f.op(t, "copy", map[string]any{"from": bad, "to": "fine.txt"})
		wantStatus(t, "copy from "+bad, code, badStatus(bad), out)
		code, out = f.op(t, "copy", map[string]any{"from": "src/a.ts", "to": bad})
		wantStatus(t, "copy to "+bad, code, badStatus(bad), out)
	}
	if f.exists("fine.txt") {
		t.Fatal("a refused copy left a file")
	}
	// No staging folder is left behind.
	matches, _ := filepath.Glob(filepath.Join(f.root, "*", ".vc-copy-*"))
	root, _ := filepath.Glob(filepath.Join(f.root, ".vc-copy-*"))
	if len(matches)+len(root) != 0 {
		t.Fatalf("staging left: %v %v", matches, root)
	}
}

func TestFsCopyLimits(t *testing.T) {
	f := newFsEnv(t)
	for _, n := range []string{"a", "b", "c"} {
		f.write(t, "many/"+n, strings.Repeat(n, 10))
	}
	oldFiles, oldBytes := copyMaxFiles, copyMaxBytes
	defer func() { copyMaxFiles, copyMaxBytes = oldFiles, oldBytes }()
	copyMaxFiles = 2
	code, out := f.op(t, "copy", map[string]any{"from": "many", "to": "many2"})
	wantStatus(t, "too many files", code, 413, out)
	copyMaxFiles, copyMaxBytes = oldFiles, 25
	code, out = f.op(t, "copy", map[string]any{"from": "many", "to": "many3"})
	wantStatus(t, "too many bytes", code, 413, out)
	if f.exists("many2") || f.exists("many3") {
		t.Fatal("a failed copy left a partial target")
	}
	if left, _ := filepath.Glob(filepath.Join(f.root, ".vc-copy-*")); len(left) != 0 {
		t.Fatalf("staging left: %v", left)
	}
}

func TestFsDelete(t *testing.T) {
	f := newFsEnv(t)
	f.write(t, "a.txt", "A")
	f.write(t, "dir/b.txt", "B")
	f.write(t, "dir/deep/c.txt", "C")
	if err := os.MkdirAll(filepath.Join(f.root, "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	code, out := f.op(t, "delete", map[string]any{"path": "a.txt"})
	wantStatus(t, "delete file", code, 200, out)
	if f.exists("a.txt") || out["type"] != "file" {
		t.Fatal(out)
	}
	code, out = f.op(t, "delete", map[string]any{"path": "empty"})
	wantStatus(t, "delete empty dir without recursive", code, 200, out)
	if f.exists("empty") || out["type"] != "dir" {
		t.Fatal(out)
	}
	code, _ = f.op(t, "delete", map[string]any{"path": "dir"})
	wantStatus(t, "non-empty dir without recursive", code, 409, nil)
	code, _ = f.op(t, "delete", map[string]any{"path": "dir", "recursive": false})
	wantStatus(t, "non-empty dir, recursive false", code, 409, nil)
	if !f.exists("dir/deep/c.txt") {
		t.Fatal("a refused delete removed files")
	}
	code, out = f.op(t, "delete", map[string]any{"path": "dir/", "recursive": true})
	wantStatus(t, "recursive", code, 200, out)
	if f.exists("dir") {
		t.Fatal("dir still there")
	}
	code, _ = f.op(t, "delete", map[string]any{"path": "dir"})
	wantStatus(t, "already gone", code, 404, nil)
	for _, bad := range badPaths {
		code, out = f.op(t, "delete", map[string]any{"path": bad, "recursive": true})
		wantStatus(t, "delete "+bad, code, badStatus(bad), out)
	}
	// The repository, the project root and the host's own folder survived all of that.
	for _, keep := range []string{".git/HEAD", "index.html", "package.json"} {
		if !f.exists(keep) {
			t.Fatalf("%s was removed", keep)
		}
	}
	if got := f.git(t, "log", "-1", "--format=%s"); got != "Studio edits" {
		t.Fatalf("last commit %q", got)
	}
	if st := f.git(t, "status", "--porcelain"); st != "" {
		t.Fatalf("dirty: %s", st)
	}
	// A deleted file can be brought back from the history.
	gone := f.git(t, "log", "--diff-filter=D", "-1", "--format=%H", "--", "a.txt")
	if gone == "" {
		t.Fatal("the delete is not in the history")
	}
	f.git(t, "checkout", gone+"~1", "--", "a.txt")
	if c, ok := f.read(t, "a.txt"); !ok || c != "A" {
		t.Fatal("the deleted file is not in the history")
	}
}

func TestFsDeleteProtectsVibechat(t *testing.T) {
	f := newFsEnv(t)
	f.write(t, ".vibechat/preview.log", "log")
	for _, p := range []string{".vibechat", ".vibechat/preview.log", ".git", ".git/HEAD"} {
		code, out := f.op(t, "delete", map[string]any{"path": p, "recursive": true})
		wantStatus(t, "delete "+p, code, 403, out)
		if msg, _ := out["error"].(string); !strings.Contains(msg, "protected") {
			t.Errorf("delete %s: message %q", p, msg)
		}
	}
	if !f.exists(".vibechat/preview.log") || !f.exists(".git/HEAD") {
		t.Fatal("protected files removed")
	}
	// Names that only look like them are ordinary.
	f.write(t, ".github/ci.yml", "x")
	f.write(t, ".gitignore", "x")
	for _, p := range []string{".github", ".gitignore"} {
		code, out := f.op(t, "delete", map[string]any{"path": p, "recursive": true})
		wantStatus(t, "delete "+p, code, 200, out)
	}
}

func TestFsSymlinksCannotLeadOutOrIn(t *testing.T) {
	f := newFsEnv(t)
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("S"), 0o644); err != nil {
		t.Fatal(err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.Symlink(outside, filepath.Join(f.root, "out")))
	must(os.Symlink(".git", filepath.Join(f.root, "gitlink")))
	must(os.Symlink("index.html", filepath.Join(f.root, "inlink")))
	f.write(t, "keep.txt", "K")

	for _, c := range []struct {
		op   string
		body map[string]any
	}{
		{"create", map[string]any{"path": "out/new.txt", "type": "file"}},
		{"create", map[string]any{"path": "out/sub/new.txt", "type": "file"}},
		{"create", map[string]any{"path": "gitlink/new", "type": "file"}},
		{"delete", map[string]any{"path": "out/secret.txt"}},
		{"delete", map[string]any{"path": "gitlink/HEAD"}},
		{"rename", map[string]any{"from": "out/secret.txt", "to": "stolen.txt"}},
		{"rename", map[string]any{"from": "keep.txt", "to": "out/keep.txt"}},
		{"rename", map[string]any{"from": "keep.txt", "to": "gitlink/keep.txt"}},
		{"copy", map[string]any{"from": "out/secret.txt", "to": "stolen.txt"}},
		{"copy", map[string]any{"from": "keep.txt", "to": "out/keep.txt"}},
		{"copy", map[string]any{"from": "keep.txt", "to": "gitlink/keep.txt"}},
	} {
		code, out := f.op(t, c.op, c.body)
		want := 400
		if strings.Contains(mustJSON(c.body), "gitlink") {
			want = 403 // resolves into .git
		}
		wantStatus(t, c.op+" "+mustJSON(c.body), code, want, out)
	}
	if _, err := os.Stat(filepath.Join(outside, "secret.txt")); err != nil {
		t.Fatal("a file outside the project was touched")
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 1 {
		t.Fatalf("something was written outside the project: %v", entries)
	}
	if f.exists("stolen.txt") || f.exists(".git/new") {
		t.Fatal("a refused operation wrote a file")
	}
	// A link itself is not moved or copied, but it can be deleted: only the link goes.
	code, _ := f.op(t, "rename", map[string]any{"from": "inlink", "to": "moved-link"})
	wantStatus(t, "rename a link", code, 400, nil)
	code, _ = f.op(t, "copy", map[string]any{"from": "inlink", "to": "copied-link"})
	wantStatus(t, "copy a link", code, 400, nil)
	code, out := f.op(t, "delete", map[string]any{"path": "out"})
	wantStatus(t, "delete a link to a folder outside", code, 200, out)
	if f.exists("out") {
		t.Fatal("link still there")
	}
	if _, err := os.Stat(filepath.Join(outside, "secret.txt")); err != nil {
		t.Fatal("deleting the link deleted its target")
	}
	code, out = f.op(t, "delete", map[string]any{"path": "inlink", "recursive": true})
	wantStatus(t, "delete a link to a file", code, 200, out)
	if !f.exists("index.html") {
		t.Fatal("deleting the link deleted its target")
	}
	code, _ = f.op(t, "delete", map[string]any{"path": "gitlink", "recursive": true})
	if code != 200 || !f.exists(".git/HEAD") {
		t.Fatalf("a link to .git: %d; the repository must stay", code)
	}
}

func TestFsRefusedWhileTheAgentWorks(t *testing.T) {
	f := newFsEnv(t)
	other := mustProject(t, f.e, "other")["id"].(string)
	f.write(t, "a.txt", "A")
	f.e.host.mu.Lock()
	f.e.host.runs["s1"] = &activeRun{runID: "r1", projectID: f.id}
	f.e.host.mu.Unlock()
	for op, body := range map[string]map[string]any{
		"create": {"path": "n.txt", "type": "file"},
		"rename": {"from": "a.txt", "to": "b.txt"},
		"copy":   {"from": "a.txt", "to": "b.txt"},
		"delete": {"path": "a.txt"},
	} {
		code, out := f.op(t, op, body)
		wantStatus(t, op+" during a run", code, http.StatusConflict, out)
		if msg, _ := out["error"].(string); !strings.Contains(msg, "agent is working") {
			t.Errorf("%s: %q", op, msg)
		}
	}
	if !f.exists("a.txt") || f.exists("b.txt") || f.exists("n.txt") {
		t.Fatal("an operation ran during an agent run")
	}
	// Another project is not held up; the saves of the editor (PUT file) keep their own rules.
	if code, out := call(t, f.e.host, "POST", "/projects/"+other+"/fs/create", map[string]any{"path": "n.txt", "type": "file"}); code != 200 {
		t.Fatalf("other project: %d %v", code, out)
	}
	f.e.host.mu.Lock()
	delete(f.e.host.runs, "s1")
	f.e.host.mu.Unlock()
	if code, out := f.op(t, "delete", map[string]any{"path": "a.txt"}); code != 200 {
		t.Fatalf("after the run: %d %v", code, out)
	}
}

func TestFsOpsMergeWithAgentWork(t *testing.T) {
	f := newFsEnv(t)
	_, a := call(t, f.e.host, "POST", "/projects/"+f.id+"/agent/sessions", nil)
	sa := a["session"].(map[string]any)["id"].(string)
	// The Studio renames a file, then the agent runs and lands its file: both end up on main.
	code, out := f.op(t, "rename", map[string]any{"from": "AGENTS.md", "to": "docs/RULES.md"})
	wantStatus(t, "rename", code, 200, out)
	code, out = prompt(t, f.e, f.id, sa, "alpha")
	if code != 200 || out["status"] != "idle" {
		t.Fatalf("%d %v", code, out)
	}
	if !f.exists("docs/RULES.md") || f.exists("AGENTS.md") || !f.exists("alpha.txt") {
		t.Fatal("the rename and the agent's file did not both land on main")
	}
	if st := f.git(t, "status", "--porcelain"); st != "" {
		t.Fatalf("dirty: %s", st)
	}
}

// .cursor/ stays visible and the Studio user can edit and save a file there (PUT /file); the structural operations
// (create, rename, move, copy, delete) are refused inside it with 403, like .git and .vibechat. The agent's sandbox
// mounts it read-only on its own.
func TestFsOpsRefusedInsideProtectedFolders(t *testing.T) {
	f := newFsEnv(t)
	f.write(t, ".cursor/foo.json", `{"a":1}`)
	f.write(t, ".cursor/rules/r.mdc", "rule")
	f.write(t, ".vibechat/preview.log", "log")
	f.write(t, "ok.txt", "ok")
	for _, dir := range []string{".cursor", ".git", ".vibechat"} {
		inside := dir + "/foo.json"
		for _, c := range []struct {
			what string
			op   string
			body map[string]any
		}{
			{"create file in " + dir, "create", map[string]any{"path": inside + ".new", "type": "file"}},
			{"create the folder " + dir + "/sub", "create", map[string]any{"path": dir + "/sub", "type": "dir"}},
			{"rename from " + dir, "rename", map[string]any{"from": inside, "to": "moved.json"}},
			{"rename into " + dir, "rename", map[string]any{"from": "ok.txt", "to": inside + ".moved"}},
			{"rename " + dir + " itself", "rename", map[string]any{"from": dir, "to": "other"}},
			{"copy from " + dir, "copy", map[string]any{"from": inside, "to": "copy.json"}},
			{"copy into " + dir, "copy", map[string]any{"from": "ok.txt", "to": dir + "/copy.txt"}},
			{"delete in " + dir, "delete", map[string]any{"path": inside}},
			{"delete " + dir + " itself", "delete", map[string]any{"path": dir, "recursive": true}},
		} {
			code, out := f.op(t, c.op, c.body)
			wantStatus(t, c.what, code, http.StatusForbidden, out)
			if msg, _ := out["error"].(string); !strings.Contains(msg, "protected") {
				t.Errorf("%s: message %q", c.what, msg)
			}
		}
	}
	for _, rel := range []string{".cursor/foo.json", ".cursor/rules/r.mdc", ".vibechat/preview.log", ".git/HEAD", "ok.txt"} {
		if !f.exists(rel) {
			t.Fatalf("%s is gone", rel)
		}
	}
	for _, rel := range []string{"moved.json", "other", "copy.json", ".cursor/foo.json.new", ".cursor/sub", ".cursor/copy.txt", ".cursor/foo.json.moved"} {
		if f.exists(rel) {
			t.Fatalf("a refused operation left %s", rel)
		}
	}
	// The same through a symlink that resolves into .cursor.
	if err := os.Symlink(".cursor", filepath.Join(f.root, "curlink")); err != nil {
		t.Fatal(err)
	}
	code, out := f.op(t, "create", map[string]any{"path": "curlink/x.json", "type": "file"})
	wantStatus(t, "create through a link to .cursor", code, 403, out)
	code, out = f.op(t, "delete", map[string]any{"path": "curlink/foo.json"})
	wantStatus(t, "delete through a link to .cursor", code, 403, out)
	if !f.exists(".cursor/foo.json") {
		t.Fatal("a link let a delete through")
	}
	// Names that only look like them are ordinary.
	code, out = f.op(t, "create", map[string]any{"path": ".cursorrules", "type": "file"})
	wantStatus(t, "create .cursorrules", code, 200, out)
}

// Saving a file inside .cursor (PUT /file) stays allowed for the Studio user: rule refinements.
func TestPutFileInsideCursorStillWorks(t *testing.T) {
	f := newFsEnv(t)
	f.write(t, ".cursor/rules/r.mdc", "rule")
	for _, c := range []struct{ path, content string }{
		{".cursor/rules/r.mdc", "rule v2"},
		{".cursor/rules/new.mdc", "brand new"},
	} {
		code, out := call(t, f.e.host, "PUT", "/projects/"+f.id+"/file", map[string]any{"path": c.path, "content": c.content})
		if code != 200 {
			t.Fatalf("PUT %s: %d %v", c.path, code, out)
		}
		if got, ok := f.read(t, c.path); !ok || got != c.content {
			t.Fatalf("%s holds %q", c.path, got)
		}
	}
}

// A folder that contains a nested .cursor can be deleted or moved as a whole (the owner's rules go with their
// parent); a nested .git or .vibechat is host internals and keeps the parent refused. A copy leaves nested protected
// folders out and counts them.
func TestFsParentWithNestedProtectedFolders(t *testing.T) {
	f := newFsEnv(t)
	f.write(t, "apps/web/.cursor/rules/r.mdc", "rule")
	f.write(t, "apps/web/src/a.ts", "a")
	f.write(t, "apps2/web/.cursor/rules/r.mdc", "rule")
	f.write(t, "vendor/lib/.git/HEAD", "ref")
	f.write(t, "vendor/lib/x.go", "x")
	f.write(t, "tools/.VibeChat/log", "log")

	// Copy: nested protected folders stay out and are counted.
	code, out := f.op(t, "copy", map[string]any{"from": "apps/web", "to": "copied-web"})
	wantStatus(t, "copy the parent", code, 200, out)
	if f.exists("copied-web/.cursor") || !f.exists("copied-web/src/a.ts") {
		t.Fatal("a copy took a nested .cursor along or lost files")
	}
	if n, _ := out["skipped"].(float64); n != 1 {
		t.Fatalf("skipped %v, want 1", out["skipped"])
	}
	// Move: allowed with a nested .cursor, the folder travels with it.
	code, out = f.op(t, "rename", map[string]any{"from": "apps2", "to": "moved/apps2"})
	wantStatus(t, "move a parent with a nested .cursor", code, 200, out)
	if !f.exists("moved/apps2/web/.cursor/rules/r.mdc") || f.exists("apps2") {
		t.Fatal("the move did not carry the nested .cursor")
	}
	// Delete: allowed, the nested .cursor goes with its parent.
	code, out = f.op(t, "delete", map[string]any{"path": "apps", "recursive": true})
	wantStatus(t, "delete a parent with a nested .cursor", code, 200, out)
	if f.exists("apps") {
		t.Fatal("apps is still there")
	}
	// A nested .git or .vibechat keeps the parent in place.
	for _, c := range []struct {
		op   string
		body map[string]any
	}{
		{"delete", map[string]any{"path": "vendor", "recursive": true}},
		{"delete", map[string]any{"path": "vendor/lib", "recursive": true}},
		{"rename", map[string]any{"from": "vendor", "to": "third"}},
		{"delete", map[string]any{"path": "tools", "recursive": true}},
		{"rename", map[string]any{"from": "tools", "to": "tools2"}},
	} {
		code, out = f.op(t, c.op, c.body)
		wantStatus(t, c.op+" "+mustJSON(c.body), code, 403, out)
		if msg, _ := out["error"].(string); !strings.Contains(msg, "protected") {
			t.Errorf("message %q", msg)
		}
	}
	if !f.exists("vendor/lib/.git/HEAD") || !f.exists("tools/.VibeChat/log") || f.exists("third") || f.exists("tools2") {
		t.Fatal("a refused operation changed files")
	}
	// A copy of such a folder is fine: the nested one is left out.
	code, out = f.op(t, "copy", map[string]any{"from": "vendor", "to": "vendor-copy"})
	wantStatus(t, "copy a parent with a nested .git", code, 200, out)
	if f.exists("vendor-copy/lib/.git") || !f.exists("vendor-copy/lib/x.go") {
		t.Fatal("copy kept a nested .git or lost files")
	}
}
