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

// badPaths are refused by every operation, whatever it does with them.
var badPaths = []string{
	"", "  ", "/etc/passwd", `\windows`, "C:/x", "../x", "a/../../x", "a/..", "..", ".", "a//b", "a/./b", "a\\b",
	".git", ".git/config", "src/.git/x", ".GIT/config", ".vibechat", ".vibechat/preview.log", "x/.VibeChat/y",
	"a\x00b", "a\x01b", strings.Repeat("a", 300), strings.Repeat("a/", 600),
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
		wantStatus(t, "create "+bad, code, 400, out)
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
		wantStatus(t, "rename from "+bad, code, 400, out)
		code, out = f.op(t, "rename", map[string]any{"from": "lib/renamed.ts", "to": bad})
		wantStatus(t, "rename to "+bad, code, 400, out)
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
		wantStatus(t, "copy from "+bad, code, 400, out)
		code, out = f.op(t, "copy", map[string]any{"from": "src/a.ts", "to": bad})
		wantStatus(t, "copy to "+bad, code, 400, out)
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
		wantStatus(t, "delete "+bad, code, 400, out)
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
		wantStatus(t, "delete "+p, code, 400, out)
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
		wantStatus(t, c.op+" "+mustJSON(c.body), code, 400, out)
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

// .cursor/ is the owner's content (the agent's sandbox mounts it read-only, so only the Studio can change it): every
// operation works there, unlike .git and .vibechat.
func TestFsOpsWorkInsideCursorFolder(t *testing.T) {
	f := newFsEnv(t)
	f.write(t, ".cursor/foo.json", `{"a":1}`)
	f.write(t, ".cursor/rules/r.mdc", "rule")
	// The agent's sandbox keeps the folder read-only; the host (the Studio's request) is not bound by that.
	if err := os.Chmod(filepath.Join(f.root, ".cursor", "foo.json"), 0o444); err != nil {
		t.Fatal(err)
	}
	code, out := f.op(t, "create", map[string]any{"path": ".cursor/new.json", "type": "file", "content": "{}"})
	wantStatus(t, "create in .cursor", code, 200, out)
	if code, out = call(t, f.e.host, "PUT", "/projects/"+f.id+"/file", map[string]any{"path": ".cursor/new.json", "content": `{"b":2}`}); code != 200 {
		t.Fatalf("edit in .cursor: %d %v", code, out)
	}
	code, out = f.op(t, "copy", map[string]any{"from": ".cursor/new.json", "to": ".cursor/copy.json"})
	wantStatus(t, "copy in .cursor", code, 200, out)
	code, out = f.op(t, "rename", map[string]any{"from": ".cursor/copy.json", "to": ".cursor/moved/copy.json"})
	wantStatus(t, "rename in .cursor", code, 200, out)
	code, out = f.op(t, "delete", map[string]any{"path": ".cursor/foo.json"})
	wantStatus(t, "delete .cursor/foo.json", code, 200, out)
	if f.exists(".cursor/foo.json") {
		t.Fatal(".cursor/foo.json is still there")
	}
	code, out = f.op(t, "delete", map[string]any{"path": ".cursor/rules", "recursive": true})
	wantStatus(t, "delete a folder in .cursor", code, 200, out)
	if f.exists(".cursor/rules") || !f.exists(".cursor/moved/copy.json") {
		t.Fatal("wrong files removed")
	}
	// Still refused next to it.
	code, out = f.op(t, "delete", map[string]any{"path": ".vibechat/preview.log"})
	wantStatus(t, "delete .vibechat", code, 400, out)
	code, out = f.op(t, "create", map[string]any{"path": ".git/x", "type": "file"})
	wantStatus(t, "create in .git", code, 400, out)
}
