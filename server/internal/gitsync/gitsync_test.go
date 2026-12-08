package gitsync

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/buildytech/vibechat-desktop/server/internal/gitx"
)

func sh(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=T", "-c", "user.email=t@example.invalid", "-c", "init.defaultBranch=main"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, dir, name, body string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func setup(t *testing.T) (project, bare string, r Remote) {
	t.Helper()
	root := t.TempDir()
	project, bare = filepath.Join(root, "p"), filepath.Join(root, "remote.git")
	if out, err := exec.Command("git", "init", "-q", "--bare", bare).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, project, "main.go", "package main\n")
	write(t, project, ".env", "APP_KEY=secret\n")
	write(t, project, ".env.example", "APP_KEY=\n")
	write(t, project, "data/app.db", "sqlite")
	write(t, project, "storage/app/uploads/a.png", "png")
	write(t, project, ".vibechat/live/site", "bin")
	if err := gitx.InitCommit(context.Background(), project, "init"); err != nil {
		t.Fatal(err)
	}
	return project, bare, Remote{URL: bare, Prefix: "https://example.invalid/", Header: "Authorization: Basic c2VjcmV0dG9rZW4="}
}

func TestDenied(t *testing.T) {
	for p, want := range map[string]bool{
		".env": true, "app/.env.production": true, ".env.example": false, "preview.env": true, "a/b.sqlite3": true,
		"storage/app/uploads/x.png": true, "storage/app/.gitignore": false, ".vibechat/x": true, "node_modules/a/b.js": true,
		"main.go": false, "web/static/app.css": false, "certs/server.key": true, "README.md": false, "keys/id_ed25519": true,
	} {
		if got := Denied(p); got != want {
			t.Errorf("Denied(%q) = %v, want %v", p, got, want)
		}
	}
}

func TestPushPullCycle(t *testing.T) {
	ctx := context.Background()
	project, bare, r := setup(t)
	res, err := Push(ctx, project, r, "main", "", "First", Author{"Bot", "bot@users.noreply.example"})
	if err != nil {
		t.Fatal(err)
	}
	files := sh(t, bare, "ls-tree", "-r", "--name-only", "main")
	for _, bad := range []string{".env\n", "app.db", "uploads", ".vibechat"} {
		if strings.Contains(files+"\n", bad) {
			t.Fatalf("pushed a local-only file %q:\n%s", bad, files)
		}
	}
	if !strings.Contains(files, ".env.example") || !strings.Contains(files, "main.go") {
		t.Fatalf("missing files:\n%s", files)
	}
	if len(res.Excluded) < 4 {
		t.Fatalf("excluded = %v", res.Excluded)
	}
	if a := sh(t, bare, "log", "-1", "--format=%an <%ae>", "main"); a != "Bot <bot@users.noreply.example>" {
		t.Fatalf("author %q", a)
	}
	synced := res.SHA
	// nothing changed: no commit
	if again, err := Push(ctx, project, r, "main", synced, "x", Author{"Bot", "b@x"}); err != nil || !again.NoChange {
		t.Fatalf("second push: %+v %v", again, err)
	}
	// a change in the repository (another clone), then pull
	clone := filepath.Join(t.TempDir(), "c")
	if out, err := exec.Command("git", "clone", "-q", "-b", "main", bare, clone).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	write(t, clone, "main.go", "package main\n\n// changed in the repo\n")
	write(t, clone, ".env", "LEAK=1\n")
	sh(t, clone, "add", "-A")
	sh(t, clone, "commit", "-q", "-m", "remote change")
	sh(t, clone, "push", "-q", "origin", "HEAD:main")
	// push is refused while the branch is ahead
	write(t, project, "other.txt", "x")
	if _, err := Push(ctx, project, r, "main", synced, "x", Author{"Bot", "b@x"}); !errors.Is(err, ErrRemoteAhead) {
		t.Fatalf("push over a newer branch: %v", err)
	}
	// pull is refused while the project has its own change
	if _, err := Pull(ctx, project, r, "main", synced, "repo"); !errors.Is(err, ErrLocalChanges) {
		t.Fatalf("pull over local changes: %v", err)
	}
	os.Remove(filepath.Join(project, "other.txt"))
	pr, err := Pull(ctx, project, r, "main", synced, "repo")
	if err != nil {
		t.Fatal(err)
	}
	if pr.Files != 1 || len(pr.Skipped) != 1 {
		t.Fatalf("pull result %+v", pr)
	}
	if b, _ := os.ReadFile(filepath.Join(project, "main.go")); !strings.Contains(string(b), "changed in the repo") {
		t.Fatalf("main.go not updated: %s", b)
	}
	if b, _ := os.ReadFile(filepath.Join(project, ".env")); string(b) != "APP_KEY=secret\n" {
		t.Fatalf("local .env overwritten: %s", b)
	}
	synced = pr.SHA
	if up, err := Pull(ctx, project, r, "main", synced, "repo"); err != nil || !up.UpToDate {
		t.Fatalf("pull again: %+v %v", up, err)
	}
	if changed, err := LocalChanged(ctx, project, synced); err != nil || changed {
		t.Fatalf("local changed after pull: %v %v", changed, err)
	}
	write(t, project, "main.go", "package main\n// local\n")
	if changed, _ := LocalChanged(ctx, project, synced); !changed {
		t.Fatal("local change not seen")
	}
	next, err := Push(ctx, project, r, "main", synced, "Second", Author{"Bot", "b@x"})
	if err != nil {
		t.Fatal(err)
	}
	if parent := sh(t, bare, "rev-parse", "main^"); parent != synced {
		t.Fatalf("parent %s, want %s", parent, synced)
	}
	if next.SHA != sh(t, bare, "rev-parse", "main") {
		t.Fatal("branch not at the pushed commit")
	}
	// the repository config of the project has no remote, header or token
	cfg, _ := os.ReadFile(filepath.Join(project, ".git", "config"))
	if strings.Contains(string(cfg), "c2VjcmV0dG9rZW4") || strings.Contains(string(cfg), "remote") || strings.Contains(string(cfg), "extraheader") {
		t.Fatalf(".git/config changed:\n%s", cfg)
	}
}

func TestForeignAndRewritten(t *testing.T) {
	ctx := context.Background()
	project, bare, r := setup(t)
	clone := filepath.Join(t.TempDir(), "c")
	if out, err := exec.Command("git", "clone", "-q", bare, clone).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	write(t, clone, "README.md", "hi")
	sh(t, clone, "add", "-A")
	sh(t, clone, "commit", "-q", "-m", "readme")
	sh(t, clone, "push", "-q", "origin", "HEAD:main")
	if _, err := Push(ctx, project, r, "main", "", "x", Author{"B", "b@x"}); !errors.Is(err, ErrForeign) {
		t.Fatalf("push onto foreign history: %v", err)
	}
	if _, err := Pull(ctx, project, r, "main", "", "x"); !errors.Is(err, ErrForeign) {
		t.Fatalf("pull of foreign history: %v", err)
	}
	// a new branch works
	res, err := Push(ctx, project, r, "buildy", "", "x", Author{"B", "b@x"})
	if err != nil {
		t.Fatal(err)
	}
	// rewrite the branch
	sh(t, clone, "fetch", "-q", "origin")
	sh(t, clone, "checkout", "-q", "-b", "rw", "origin/main")
	sh(t, clone, "push", "-q", "-f", "origin", "rw:buildy")
	if _, err := Pull(ctx, project, r, "buildy", res.SHA, "x"); !errors.Is(err, ErrRewritten) {
		t.Fatalf("pull of a rewritten branch: %v", err)
	}
	if _, err := Pull(ctx, project, r, "nope", res.SHA, "x"); !errors.Is(err, ErrNoBranch) {
		t.Fatalf("pull of a missing branch: %v", err)
	}
}

func TestCheckBranch(t *testing.T) {
	for _, b := range []string{"main", "feature/x", "release-1.2"} {
		if CheckBranch(b) != nil {
			t.Errorf("%q refused", b)
		}
	}
	for _, b := range []string{"", "-x", "a..b", "a/", "a.lock", "x y", "a//b", "a/.b"} {
		if CheckBranch(b) == nil {
			t.Errorf("%q accepted", b)
		}
	}
}

func TestCleanRemovesTheHeader(t *testing.T) {
	r := Remote{Header: "Authorization: Basic c2VjcmV0dG9rZW4="}
	err := r.clean(errors.New("fatal: header Authorization: Basic c2VjcmV0dG9rZW4= and c2VjcmV0dG9rZW4="))
	if strings.Contains(err.Error(), "c2VjcmV0dG9rZW4") {
		t.Fatal(err)
	}
}
