// Package gitsync pushes a project to a bound repository branch and pulls it back (ADR 0021).
//
// The project's own repository (its local history of agent turns) is never pushed as is. A push writes one commit
// whose tree is the project's current files (what .gitignore lets in) minus local-only files (Denied: env files,
// databases, uploads, keys, .vibechat), on top of the last commit this project pushed or pulled ("synced"). A pull
// applies the branch's changes since synced to the project's files, fast-forward only: when both sides changed, or
// the branch was rewritten, it stops and says so; nothing is ever forced.
//
// The token reaches git only as an HTTP header in the environment of that one git process (GIT_CONFIG_COUNT,
// http.<prefix>.extraHeader, scoped to the provider's URL prefix): never in argv, a remote URL, .git/config or a log.
package gitsync

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/buildytech/vibechat-desktop/server/internal/gitx"
)

// Remote is a repository and how to authenticate to it.
type Remote struct {
	URL    string // https clone URL, no credentials
	Prefix string // URL prefix the header is scoped to (https://github.com/)
	Header string // "Authorization: Basic …"; secret
}

// Author is who a pushed commit is written as.
type Author struct{ Name, Email string }

const netTimeout = 10 * time.Minute

// SyncedRef keeps the last synced commit reachable in the project's repository.
const SyncedRef = "refs/buildy/synced"

var (
	// ErrForeign: the branch has history this project never pushed or pulled.
	ErrForeign = errors.New("the branch already has commits that did not come from this project: bind an empty repository or a new branch name (Push creates it)")
	// ErrRemoteAhead: the branch moved since the last sync; pull first.
	ErrRemoteAhead = errors.New("the branch has new commits that are not in the project: Pull first, then Push")
	// ErrLocalChanges: a pull would overwrite changes not pushed yet.
	ErrLocalChanges = errors.New("both sides changed: the project has changes that are not pushed and the branch has new commits. Nothing was changed; Pull is fast-forward only and Push never overwrites the branch")
	// ErrRewritten: the branch no longer contains the last synced commit (force-pushed or reset).
	ErrRewritten = errors.New("the branch was rewritten (it no longer contains the last commit this project synced): nothing was changed")
	// ErrNoBranch: pull from a branch that does not exist yet.
	ErrNoBranch = errors.New("the branch does not exist in the repository yet: Push creates it")
)

var branchRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,99}$`)

// CheckBranch rejects names git or the shell could misread.
func CheckBranch(b string) error {
	if !branchRe.MatchString(b) || strings.Contains(b, "..") || strings.Contains(b, "//") || strings.HasSuffix(b, "/") ||
		strings.HasSuffix(b, ".lock") || strings.HasSuffix(b, ".") || strings.Contains(b, "/.") {
		return fmt.Errorf("%q is not a usable branch name", b)
	}
	return nil
}

func (r Remote) env() []string {
	return []string{"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http." + r.Prefix + ".extraHeader", "GIT_CONFIG_VALUE_0=" + r.Header,
		"GIT_HTTP_LOW_SPEED_LIMIT=1000", "GIT_HTTP_LOW_SPEED_TIME=60"}
}

// clean removes the header (and its base64 part) from a message, should git ever echo it.
func (r Remote) clean(err error) error {
	if err == nil || r.Header == "" {
		return err
	}
	msg := strings.ReplaceAll(err.Error(), r.Header, "[auth header]")
	if _, b64, ok := strings.Cut(r.Header, "Basic "); ok && b64 != "" {
		msg = strings.ReplaceAll(msg, b64, "[auth]")
	}
	return errors.New(msg)
}

// friendly turns git's network errors into what to do.
func (r Remote) friendly(err error) error {
	err = r.clean(err)
	if err == nil {
		return nil
	}
	m := err.Error()
	switch {
	case strings.Contains(m, "403") || strings.Contains(m, "Authentication failed") || strings.Contains(m, "could not read Username") || strings.Contains(m, "401"):
		return fmt.Errorf("the repository refused the account's token (no access, or the token lacks the write/contents right): %s", lastLine(m))
	case strings.Contains(m, "not found") || strings.Contains(m, "404"):
		return fmt.Errorf("the repository was not found (or the token cannot see it): %s", lastLine(m))
	case strings.Contains(m, "non-fast-forward") || strings.Contains(m, "fetch first") || strings.Contains(m, "[rejected]"):
		return ErrRemoteAhead
	}
	return err
}

func lastLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		s = s[i+1:]
	}
	if len(s) > 300 {
		s = s[:300]
	}
	return s
}

func git(ctx context.Context, dir string, env []string, stdin []byte, args ...string) (string, error) {
	out, err := gitx.RunWith(ctx, dir, env, stdin, 2*time.Minute, args...)
	return strings.TrimSpace(string(out)), err
}

// RemoteTip answers the branch's commit, or "" when the branch does not exist.
func RemoteTip(ctx context.Context, dir string, r Remote, branch string) (string, error) {
	out, err := gitx.RunWith(ctx, dir, r.env(), nil, 2*time.Minute, "ls-remote", "--heads", "--", r.URL, "refs/heads/"+branch)
	if err != nil {
		return "", r.friendly(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		sha, ref, ok := strings.Cut(line, "\t")
		if ok && ref == "refs/heads/"+branch {
			return sha, nil
		}
	}
	return "", nil
}

// Denied tells local-only files that are never pushed nor pulled: env files (except examples), databases, keys,
// uploads and logs of the starters, the host's own .vibechat folder and dependency or build folders.
func Denied(p string) bool {
	p = strings.TrimPrefix(path.Clean("/"+p), "/")
	segs := strings.Split(p, "/")
	base := strings.ToLower(segs[len(segs)-1])
	for _, s := range segs[:len(segs)-1] {
		switch strings.ToLower(s) {
		case ".vibechat", "node_modules", "target", "pb_data", ".cache", ".git", "__pycache__":
			return true
		}
	}
	switch base {
	case ".vibechat", "node_modules", "pb_data":
		return true
	}
	example := strings.HasSuffix(base, ".example") || strings.HasSuffix(base, ".sample") || strings.HasSuffix(base, ".dist") || strings.HasSuffix(base, ".template")
	if !example && (base == ".env" || strings.HasPrefix(base, ".env.") || strings.HasSuffix(base, ".env") || base == ".envrc") {
		return true
	}
	for _, ext := range []string{".db", ".sqlite", ".sqlite3", ".db-wal", ".db-shm", ".db-journal", ".sqlite-wal", ".sqlite-shm", ".sqlite3-wal", ".sqlite3-shm",
		".pem", ".key", ".p12", ".pfx", ".jks", ".keystore", ".log"} {
		if strings.HasSuffix(base, ext) {
			return true
		}
	}
	if strings.HasPrefix(base, "id_rsa") || strings.HasPrefix(base, "id_ed25519") || strings.HasPrefix(base, "id_ecdsa") || base == ".netrc" || base == ".npmrc" || base == ".pypirc" {
		return true
	}
	low := strings.ToLower(p)
	for _, pre := range []string{"storage/app/", "storage/uploads/", "storage/logs/", "storage/framework/", "storage/media/", "public/uploads/", "public/storage/", "uploads/", "data/uploads/"} {
		if strings.HasPrefix(low, pre) && base != ".gitkeep" && base != ".gitignore" {
			return true
		}
	}
	return false
}

// DefaultGitignore is written into a project that has no .gitignore when a repository is bound.
const DefaultGitignore = `# Written by BuildY when a repository was bound. Local-only files are never pushed (env files, databases,
# uploads, keys), whatever this file says.
.env
.env.*
!.env.example
*.env
*.db
*.sqlite
*.sqlite3
*.log
.vibechat/
node_modules/
target/
pb_data/
storage/app/
storage/logs/
storage/framework/
public/uploads/
`

// EnsureGitignore writes DefaultGitignore when the project has none (answers whether it did).
func EnsureGitignore(dir string) (bool, error) {
	p := filepath.Join(dir, ".gitignore")
	if _, err := os.Lstat(p); err == nil {
		return false, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	return true, os.WriteFile(p, []byte(DefaultGitignore), 0o644)
}

// Snapshot answers the tree of the project's current files as a push would write it, and the local-only paths it
// left out. The project's index and history are not touched (a temporary index).
func Snapshot(ctx context.Context, dir string) (tree string, excluded []string, err error) {
	return snapshot(ctx, dir, "HEAD", true)
}

// filteredTree is commit's tree without the local-only paths (what a push of it would carry).
func filteredTree(ctx context.Context, dir, commit string) (string, error) {
	t, _, err := snapshot(ctx, dir, commit, false)
	return t, err
}

func snapshot(ctx context.Context, dir, commit string, worktree bool) (tree string, excluded []string, err error) {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	idx := filepath.Join(dir, ".git", "buildy-snapshot-"+hex.EncodeToString(b)+".index")
	defer os.Remove(idx)
	env := []string{"GIT_INDEX_FILE=" + idx, "GIT_LITERAL_PATHSPECS=1"}
	if _, err := git(ctx, dir, nil, nil, "rev-parse", "-q", "--verify", commit+"^{commit}"); err == nil {
		if _, err := git(ctx, dir, env, nil, "read-tree", commit); err != nil {
			return "", nil, err
		}
	} else if !worktree {
		return "", nil, err
	}
	if worktree {
		if _, err := git(ctx, dir, env, nil, "add", "-A", "--", "."); err != nil {
			return "", nil, err
		}
	}
	out, err := gitx.RunWith(ctx, dir, env, nil, 2*time.Minute, "ls-files", "-z")
	if err != nil {
		return "", nil, err
	}
	var deny bytes.Buffer
	for _, f := range bytes.Split(out, []byte{0}) {
		if len(f) == 0 {
			continue
		}
		if Denied(string(f)) {
			excluded = append(excluded, string(f))
			deny.Write(f)
			deny.WriteByte(0)
		}
	}
	if deny.Len() > 0 {
		if _, err := git(ctx, dir, env, deny.Bytes(), "rm", "--cached", "-f", "-q", "--ignore-unmatch", "--pathspec-from-file=-", "--pathspec-file-nul"); err != nil {
			return "", nil, err
		}
	}
	tree, err = git(ctx, dir, env, nil, "write-tree")
	return tree, excluded, err
}

// PushResult is what a push did.
type PushResult struct {
	SHA      string   `json:"sha"`
	NoChange bool     `json:"noChange"`
	Excluded []string `json:"excluded"`
}

// Push writes the project's files as one commit on top of synced and pushes it to branch (never forced).
func Push(ctx context.Context, dir string, r Remote, branch, synced, msg string, a Author) (PushResult, error) {
	if err := CheckBranch(branch); err != nil {
		return PushResult{}, err
	}
	tip, err := RemoteTip(ctx, dir, r, branch)
	if err != nil {
		return PushResult{}, err
	}
	switch {
	case tip != "" && synced == "":
		return PushResult{}, ErrForeign
	case tip != "" && tip != synced:
		return PushResult{}, ErrRemoteAhead
	}
	tree, excluded, err := Snapshot(ctx, dir)
	if err != nil {
		return PushResult{}, err
	}
	res := PushResult{Excluded: excluded}
	if synced != "" && tip == synced {
		if st, err := filteredTree(ctx, dir, synced); err == nil && st == tree {
			res.SHA, res.NoChange = synced, true
			return res, nil
		}
	}
	if strings.TrimSpace(msg) == "" {
		msg = "Update from BuildY"
	}
	args := []string{"commit-tree", tree, "-F", "-"}
	if synced != "" {
		args = append(args, "-p", synced)
	}
	env := []string{"GIT_AUTHOR_NAME=" + a.Name, "GIT_AUTHOR_EMAIL=" + a.Email, "GIT_COMMITTER_NAME=" + a.Name, "GIT_COMMITTER_EMAIL=" + a.Email}
	sha, err := git(ctx, dir, env, []byte(msg+"\n"), args...)
	if err != nil {
		return res, err
	}
	if _, err := gitx.RunWith(ctx, dir, r.env(), nil, netTimeout, "push", "--porcelain", "--", r.URL, sha+":refs/heads/"+branch); err != nil {
		return res, r.friendly(err)
	}
	if _, err := git(ctx, dir, nil, nil, "update-ref", SyncedRef, sha); err != nil {
		return res, err
	}
	res.SHA = sha
	return res, nil
}

// PullResult is what a pull did.
type PullResult struct {
	SHA      string   `json:"sha"`
	UpToDate bool     `json:"upToDate"`
	Files    int      `json:"files"`
	Skipped  []string `json:"skipped"`
}

// Pull applies the branch's changes since synced to the project's files (fast-forward only) and commits them in the
// project's own history.
func Pull(ctx context.Context, dir string, r Remote, branch, synced, label string) (PullResult, error) {
	if err := CheckBranch(branch); err != nil {
		return PullResult{}, err
	}
	tip, err := RemoteTip(ctx, dir, r, branch)
	if err != nil {
		return PullResult{}, err
	}
	switch {
	case tip == "":
		return PullResult{}, ErrNoBranch
	case tip == synced:
		return PullResult{SHA: synced, UpToDate: true}, nil
	case synced == "":
		return PullResult{}, ErrForeign
	}
	if _, err := gitx.RunWith(ctx, dir, r.env(), nil, netTimeout, "fetch", "--no-tags", "--quiet", "--no-write-fetch-head", "--", r.URL, "+refs/heads/"+branch+":refs/buildy/fetched"); err != nil {
		return PullResult{}, r.friendly(err)
	}
	fetched, err := git(ctx, dir, nil, nil, "rev-parse", "--verify", "refs/buildy/fetched^{commit}")
	if err != nil {
		return PullResult{}, err
	}
	if _, err := git(ctx, dir, nil, nil, "merge-base", "--is-ancestor", synced, fetched); err != nil {
		return PullResult{}, ErrRewritten
	}
	local, _, err := Snapshot(ctx, dir)
	if err != nil {
		return PullResult{}, err
	}
	base, err := filteredTree(ctx, dir, synced)
	if err != nil {
		return PullResult{}, err
	}
	if local != base {
		return PullResult{}, ErrLocalChanges
	}
	raw, err := gitx.RunWith(ctx, dir, nil, nil, 2*time.Minute, "diff", "--no-ext-diff", "--raw", "-z", "--no-renames", "--no-abbrev", synced, fetched)
	if err != nil {
		return PullResult{}, err
	}
	allowed, skipped, err := pullable(raw)
	if err != nil {
		return PullResult{}, err
	}
	res := PullResult{SHA: fetched, Skipped: skipped, Files: len(allowed)}
	if len(allowed) > 0 {
		// diff has no --pathspec-from-file: the paths go on the command line, 500 at a time.
		patch, err := diffPaths(ctx, dir, synced, fetched, allowed)
		if err != nil {
			return res, err
		}
		if _, err := git(ctx, dir, nil, patch, "apply", "--whitespace=nowarn", "--binary", "-"); err != nil {
			return res, fmt.Errorf("the branch's changes could not be applied to the project files (nothing was changed): %v", err)
		}
		short := fetched
		if len(short) > 10 {
			short = short[:10]
		}
		if err := gitx.CommitAll(ctx, dir, "Pull "+short+" from "+label); err != nil {
			return res, err
		}
	}
	if _, err := git(ctx, dir, nil, nil, "update-ref", SyncedRef, fetched); err != nil {
		return res, err
	}
	return res, nil
}

func diffPaths(ctx context.Context, dir, from, to string, paths []string) ([]byte, error) {
	var all []byte
	for i := 0; i < len(paths); i += 500 {
		j := i + 500
		if j > len(paths) {
			j = len(paths)
		}
		args := append([]string{"diff", "--no-ext-diff", "--no-textconv", "--binary", "--full-index", "--no-renames", "--no-color", from, to, "--"}, paths[i:j]...)
		out, err := gitx.RunWith(ctx, dir, []string{"GIT_LITERAL_PATHSPECS=1"}, nil, 2*time.Minute, args...)
		if err != nil {
			return nil, err
		}
		all = append(all, out...)
	}
	return all, nil
}

// pullable reads `git diff --raw -z` and answers the paths a pull may write, and the local-only ones it skips.
// A symlink or a submodule in the branch stops the pull: neither is written into a project folder by the host.
func pullable(raw []byte) (allowed, skipped []string, err error) {
	parts := bytes.Split(raw, []byte{0})
	for i := 0; i+1 < len(parts); i += 2 {
		meta := string(parts[i])
		p := string(parts[i+1])
		if meta == "" {
			break
		}
		f := strings.Fields(strings.TrimPrefix(meta, ":"))
		if len(f) < 5 {
			return nil, nil, fmt.Errorf("unreadable diff line %q", meta)
		}
		if f[1] == "120000" || f[1] == "160000" {
			return nil, nil, fmt.Errorf("the branch adds a symbolic link or a submodule (%s): pull it with git by hand", p)
		}
		if Denied(p) {
			skipped = append(skipped, p)
			continue
		}
		allowed = append(allowed, p)
	}
	return allowed, skipped, nil
}

// Commit is the last synced commit as the UI shows it.
type Commit struct {
	SHA     string `json:"sha"`
	Subject string `json:"subject"`
	Author  string `json:"author"`
	Date    string `json:"date"`
}

// CommitInfo answers sha's subject, author and date.
func CommitInfo(ctx context.Context, dir, sha string) (Commit, error) {
	out, err := git(ctx, dir, nil, nil, "log", "-1", "--format=%H%x00%s%x00%an%x00%cI", sha)
	if err != nil {
		return Commit{}, err
	}
	f := strings.SplitN(out, "\x00", 4)
	if len(f) < 4 {
		return Commit{}, errors.New("unreadable commit")
	}
	return Commit{SHA: f[0], Subject: f[1], Author: f[2], Date: f[3]}, nil
}

// LocalChanged reports whether the project's files differ from the synced commit (true when nothing is synced).
func LocalChanged(ctx context.Context, dir, synced string) (bool, error) {
	if synced == "" {
		return true, nil
	}
	tree, _, err := Snapshot(ctx, dir)
	if err != nil {
		return false, err
	}
	base, err := filteredTree(ctx, dir, synced)
	if err != nil {
		return true, nil
	}
	return tree != base, nil
}
