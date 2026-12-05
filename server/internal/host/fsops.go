package host

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/buildytech/vibechat-desktop/server/internal/gitx"
	"github.com/buildytech/vibechat-desktop/server/internal/sandbox"
	"github.com/buildytech/vibechat-desktop/server/internal/store"
)

// The Studio editor's structural file operations (docs/adr/0008 in buildytech/studio, ADR 0008 here): create a file
// or folder, rename or move, copy, delete. Every path is workspace-relative; the project root is the only place they
// can reach. What is refused, always: an absolute path, "..", an empty or "." segment, a backslash or control
// character, anything inside or equal to .git, .cursor or .vibechat (by its name and by where it resolves to, so a
// symlink cannot reach them; answered 403), anything that resolves outside the project through a symlink, the project root itself. A target is never
// overwritten. Symlinks are never moved or copied (the editor's tree does not show them either); deleting one removes
// only the link. While an agent run is active in the project they answer 409 (a rename or delete under a worktree
// would only come back as a merge conflict). Each change is committed as "Studio edits", so it can be undone from
// the project history.
const (
	fsPathMax    = 1024
	fsSegmentMax = 255
)

// A copy is bounded like an archive is, only smaller: a folder with its installed packages should be a reinstall.
// (Variables so a test can lower them.)
var (
	copyMaxFiles       = 20000
	copyMaxBytes int64 = 256 << 20
)

// fsProtected are the names the structural operations never touch (create, rename, move, copy, delete), at any depth
// (compared without case): the repository, the owner's .cursor rules and hooks, and the host's own runtime files.
// Editing a file inside .cursor with PUT /file stays allowed (that is files.go, not this list); reading is unchanged.
var fsProtected = []string{".git", ".cursor", ".vibechat"}

// fsNestedAllowed are protected names whose folder may sit inside a folder that is deleted or moved as a whole: the
// owner's .cursor goes with its parent. A nested .git or .vibechat is host internals and keeps the parent refused.
var fsNestedAllowed = []string{".cursor"}

func protectedMessage(name string) string {
	return fmt.Sprintf("The %s folder is protected and cannot be changed here", name)
}

type fsError struct {
	status int
	msg    string
}

func (e *fsError) Error() string { return e.msg }

func fsErr(status int, format string, a ...any) *fsError {
	return &fsError{status: status, msg: fmt.Sprintf(format, a...)}
}

func (h *Host) registerFileOps() {
	h.router.Handle("POST /projects/:id/fs/create", h.fsCreate)
	h.router.Handle("POST /projects/:id/fs/rename", h.fsRename)
	h.router.Handle("POST /projects/:id/fs/copy", h.fsCopy)
	h.router.Handle("POST /projects/:id/fs/delete", h.fsDelete)
}

// cleanEntryPath checks a workspace-relative path as typed and answers it in slash form without a trailing slash.
func cleanEntryPath(rel string) (string, *fsError) {
	rel = strings.TrimSpace(rel)
	if rel == "" {
		return "", fsErr(http.StatusBadRequest, "Enter a path")
	}
	if len(rel) > fsPathMax || !utf8.ValidString(rel) {
		return "", fsErr(http.StatusBadRequest, "Invalid path")
	}
	if strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, `\`) || filepath.VolumeName(rel) != "" || (len(rel) > 1 && rel[1] == ':') {
		return "", fsErr(http.StatusBadRequest, "The path must be relative to the project")
	}
	rel = strings.TrimSuffix(rel, "/")
	for _, part := range strings.Split(rel, "/") {
		switch {
		case part == "..":
			return "", fsErr(http.StatusBadRequest, "The path cannot contain ..")
		case part == "" || part == "." || len(part) > fsSegmentMax || strings.ContainsAny(part, `\`) || hasControl(part):
			return "", fsErr(http.StatusBadRequest, "Invalid path")
		case isProtectedName(part):
			return "", fsErr(http.StatusForbidden, "%s", protectedMessage(part))
		}
	}
	return rel, nil
}

func hasControl(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

// nestedProtected looks inside a folder that is about to be deleted or moved as a whole and refuses it when a
// protected folder that may not travel (.git, .vibechat) sits inside at any depth. Symlinks are not followed.
func nestedProtected(dir string) *fsError {
	var found string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if p == dir || !isProtectedName(d.Name()) || nameIn(d.Name(), fsNestedAllowed) {
			return nil
		}
		found = d.Name()
		return fs.SkipAll
	})
	if err != nil {
		return fsErr(http.StatusInternalServerError, "The file operation failed")
	}
	if found != "" {
		return fsErr(http.StatusForbidden, "This folder contains a protected %s folder and cannot be changed here", found)
	}
	return nil
}

func nameIn(name string, list []string) bool {
	for _, p := range list {
		if strings.EqualFold(name, p) {
			return true
		}
	}
	return false
}

func isProtectedName(name string) bool {
	for _, p := range fsProtected {
		if strings.EqualFold(name, p) {
			return true
		}
	}
	return false
}

// resolveEntry maps a checked relative path to the real absolute path inside the project: the folders above the entry
// are resolved through symlinks (the nearest existing one, so a new folder works), the entry itself is not (an
// operation acts on a link, never on what it points to). It refuses a path that ends outside the project, at the
// project root, or under a protected folder once resolved.
func resolveEntry(root, clean string) (string, *fsError) {
	rootReal, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", fsErr(http.StatusInternalServerError, "The project folder is not readable")
	}
	parent := filepath.Join(rootReal, filepath.FromSlash(path.Dir(clean)))
	if path.Dir(clean) == "." {
		parent = rootReal
	}
	real, rest := parent, ""
	for {
		if r, err := filepath.EvalSymlinks(real); err == nil {
			real = r
			break
		}
		next := filepath.Dir(real)
		if next == real {
			return "", fsErr(http.StatusBadRequest, "Invalid path")
		}
		rest = filepath.Join(filepath.Base(real), rest)
		real = next
	}
	abs := filepath.Join(real, rest, path.Base(clean))
	if !sandbox.Inside(rootReal, abs) || abs == rootReal {
		return "", fsErr(http.StatusBadRequest, "Invalid path")
	}
	rel, err := filepath.Rel(rootReal, abs)
	if err != nil {
		return "", fsErr(http.StatusBadRequest, "Invalid path")
	}
	for _, part := range strings.Split(filepath.ToSlash(rel), "/") {
		if isProtectedName(part) {
			return "", fsErr(http.StatusForbidden, "%s", protectedMessage(part))
		}
	}
	return abs, nil
}

func (h *Host) resolveRel(p store.Project, rel string) (abs, clean string, e *fsError) {
	clean, e = cleanEntryPath(rel)
	if e != nil {
		return "", "", e
	}
	abs, e = resolveEntry(p.Path, clean)
	return abs, clean, e
}

// fsLock is the project's one-operation-at-a-time lock.
func (h *Host) fsLock(projectID string) *sync.Mutex {
	mu, _ := h.fsMu.LoadOrStore(projectID, &sync.Mutex{})
	return mu.(*sync.Mutex)
}

// agentWorking reports an active agent run in the project.
func (h *Host) agentWorking(projectID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, r := range h.runs {
		if r.projectID == projectID {
			return true
		}
	}
	return false
}

// beginFileOp is the common start of an operation: the project, the body, no agent run, one operation at a time per
// project. unlock must be called when it answers ok.
func (h *Host) beginFileOp(w http.ResponseWriter, r *http.Request, prm Params, body any) (p store.Project, unlock func(), ok bool) {
	p, ok = h.project(w, prm["id"])
	if !ok {
		return p, nil, false
	}
	if err := readJSON(r, fileMaxBytes+64<<10, body); err != nil {
		if errors.Is(err, errTooLarge) {
			WriteError(w, http.StatusRequestEntityTooLarge, "The request is too large")
		} else {
			WriteError(w, http.StatusBadRequest, "Invalid request")
		}
		return p, nil, false
	}
	if h.agentWorking(p.ID) {
		WriteError(w, http.StatusConflict, "The agent is working in this project. Try again when it has finished.")
		return p, nil, false
	}
	if h.progressFor(p.ID) != nil {
		WriteError(w, http.StatusConflict, "The project is being imported. Try again when it has finished.")
		return p, nil, false
	}
	mu := h.fsLock(p.ID)
	mu.Lock()
	return p, mu.Unlock, true
}

// finishFileOp records the change in the project's history (best effort: the files are already changed).
func (h *Host) finishFileOp(ctx context.Context, p store.Project) {
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	if err := gitx.CommitAll(cctx, p.Path, "Studio edits"); err != nil {
		h.opts.Log("file operation: could not record the change in git: " + err.Error())
	}
}

func fsFail(w http.ResponseWriter, e *fsError) { WriteError(w, e.status, e.msg) }

// mapPathError turns an os error of an operation into the answer the editor can show.
func mapPathError(err error) *fsError {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return fsErr(http.StatusNotFound, "Not found")
	case errors.Is(err, fs.ErrExist):
		return fsErr(http.StatusConflict, "This path already exists")
	case errors.Is(err, syscall.ENOTDIR):
		return fsErr(http.StatusConflict, "A part of the path is a file, not a folder")
	}
	return fsErr(http.StatusInternalServerError, "The file operation failed")
}

// lstatMissing reports that nothing (not even a link) is at abs.
func lstatMissing(abs string) (fs.FileInfo, bool) {
	st, err := os.Lstat(abs)
	return st, err != nil
}

func (h *Host) fsCreate(w http.ResponseWriter, r *http.Request, prm Params) {
	var body struct {
		Path    string `json:"path"`
		Type    string `json:"type"`
		Content string `json:"content"`
	}
	p, unlock, ok := h.beginFileOp(w, r, prm, &body)
	if !ok {
		return
	}
	defer unlock()
	if body.Type != "file" && body.Type != "dir" {
		WriteError(w, http.StatusBadRequest, `type must be "file" or "dir"`)
		return
	}
	if body.Type == "dir" && body.Content != "" {
		WriteError(w, http.StatusBadRequest, "A folder has no content")
		return
	}
	if len(body.Content) > fileMaxBytes {
		WriteError(w, http.StatusRequestEntityTooLarge, "File is too large for the editor")
		return
	}
	abs, clean, e := h.resolveRel(p, body.Path)
	if e != nil {
		fsFail(w, e)
		return
	}
	if _, gone := lstatMissing(abs); !gone {
		WriteError(w, http.StatusConflict, "This path already exists")
		return
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		fsFail(w, mapPathError(err))
		return
	}
	if body.Type == "dir" {
		if err := os.Mkdir(abs, 0o755); err != nil {
			fsFail(w, mapPathError(err))
			return
		}
	} else {
		f, err := os.OpenFile(abs, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			fsFail(w, mapPathError(err))
			return
		}
		_, werr := f.WriteString(body.Content)
		if cerr := f.Close(); werr == nil {
			werr = cerr
		}
		if werr != nil {
			_ = os.Remove(abs)
			fsFail(w, mapPathError(werr))
			return
		}
	}
	h.finishFileOp(r.Context(), p)
	WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "path": clean, "type": body.Type})
}

// twoPaths resolves the source (which must exist and not be a link) and the target (which must not exist) of a
// rename or copy.
func (h *Host) twoPaths(p store.Project, from, to string) (srcAbs, dstAbs, srcClean, dstClean string, info fs.FileInfo, e *fsError) {
	srcAbs, srcClean, e = h.resolveRel(p, from)
	if e != nil {
		return
	}
	dstAbs, dstClean, e = h.resolveRel(p, to)
	if e != nil {
		return
	}
	st, gone := lstatMissing(srcAbs)
	if gone {
		e = fsErr(http.StatusNotFound, "Not found")
		return
	}
	info = st
	if st.Mode()&os.ModeSymlink != 0 {
		e = fsErr(http.StatusBadRequest, "Symbolic links cannot be moved or copied here")
		return
	}
	if !st.IsDir() && !st.Mode().IsRegular() {
		e = fsErr(http.StatusBadRequest, "Only files and folders can be moved or copied here")
		return
	}
	if srcClean == dstClean {
		e = fsErr(http.StatusConflict, "This path already exists")
		return
	}
	if strings.HasPrefix(dstClean, srcClean+"/") || dstAbs == srcAbs || sandbox.Inside(srcAbs, dstAbs) {
		e = fsErr(http.StatusBadRequest, "A folder cannot be moved or copied into itself")
		return
	}
	if _, gone := lstatMissing(dstAbs); !gone {
		e = fsErr(http.StatusConflict, "This path already exists")
	}
	return
}

func entryType(info fs.FileInfo) string {
	if info.IsDir() {
		return "dir"
	}
	return "file"
}

func (h *Host) fsRename(w http.ResponseWriter, r *http.Request, prm Params) {
	var body struct {
		From string `json:"from"`
		To   string `json:"to"`
	}
	p, unlock, ok := h.beginFileOp(w, r, prm, &body)
	if !ok {
		return
	}
	defer unlock()
	srcAbs, dstAbs, from, to, info, e := h.twoPaths(p, body.From, body.To)
	if e != nil {
		fsFail(w, e)
		return
	}
	if info.IsDir() {
		if e := nestedProtected(srcAbs); e != nil {
			fsFail(w, e)
			return
		}
	}
	if err := os.MkdirAll(filepath.Dir(dstAbs), 0o755); err != nil {
		fsFail(w, mapPathError(err))
		return
	}
	if err := os.Rename(srcAbs, dstAbs); err != nil {
		fsFail(w, mapPathError(err))
		return
	}
	h.finishFileOp(r.Context(), p)
	WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "from": from, "path": to, "type": entryType(info)})
}

func (h *Host) fsCopy(w http.ResponseWriter, r *http.Request, prm Params) {
	var body struct {
		From string `json:"from"`
		To   string `json:"to"`
	}
	p, unlock, ok := h.beginFileOp(w, r, prm, &body)
	if !ok {
		return
	}
	defer unlock()
	srcAbs, dstAbs, from, to, info, e := h.twoPaths(p, body.From, body.To)
	if e != nil {
		fsFail(w, e)
		return
	}
	parent := filepath.Dir(dstAbs)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		fsFail(w, mapPathError(err))
		return
	}
	// Copy beside the target under a hidden name, then move it into place: a failed or oversized copy leaves nothing.
	tmp, err := os.MkdirTemp(parent, ".vc-copy-")
	if err != nil {
		fsFail(w, mapPathError(err))
		return
	}
	defer os.RemoveAll(tmp)
	staged := filepath.Join(tmp, "entry")
	st := &copyState{}
	if err := copyEntry(srcAbs, staged, info, st); err != nil {
		var fe *fsError
		if errors.As(err, &fe) {
			fsFail(w, fe)
		} else {
			fsFail(w, mapPathError(err))
		}
		return
	}
	if err := os.Rename(staged, dstAbs); err != nil {
		fsFail(w, mapPathError(err))
		return
	}
	h.finishFileOp(r.Context(), p)
	WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "from": from, "path": to, "type": entryType(info), "files": st.files, "skipped": st.skipped})
}

type copyState struct {
	files   int
	bytes   int64
	skipped int
}

func (c *copyState) addFile(n int64) *fsError {
	c.files++
	c.bytes += n
	if c.files > copyMaxFiles || c.bytes > copyMaxBytes {
		return fsErr(http.StatusRequestEntityTooLarge, "Too much to copy here (over %d files or %d MiB)", copyMaxFiles, copyMaxBytes>>20)
	}
	return nil
}

// copyEntry copies a file or a folder tree from src to dst. Symlinks, special files and protected folders inside a
// folder are left out and counted.
func copyEntry(src, dst string, info fs.FileInfo, c *copyState) error {
	if info.IsDir() {
		if err := os.Mkdir(dst, 0o755); err != nil {
			return err
		}
		entries, err := os.ReadDir(src)
		if err != nil {
			return err
		}
		for _, ent := range entries {
			ei, err := ent.Info()
			if err != nil {
				return err
			}
			switch {
			case ei.Mode()&os.ModeSymlink != 0, !ei.IsDir() && !ei.Mode().IsRegular(), isProtectedName(ent.Name()):
				c.skipped++
				continue
			}
			if err := copyEntry(filepath.Join(src, ent.Name()), filepath.Join(dst, ent.Name()), ei, c); err != nil {
				return err
			}
		}
		return nil
	}
	if e := c.addFile(info.Size()); e != nil {
		return e
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600|info.Mode().Perm())
	if err != nil {
		return err
	}
	// The size was checked from the directory entry; read no more than the limit allows if the file grew meanwhile.
	if _, err := io.Copy(out, io.LimitReader(in, copyMaxBytes+1)); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func (h *Host) fsDelete(w http.ResponseWriter, r *http.Request, prm Params) {
	var body struct {
		Path      string `json:"path"`
		Recursive bool   `json:"recursive"`
	}
	p, unlock, ok := h.beginFileOp(w, r, prm, &body)
	if !ok {
		return
	}
	defer unlock()
	abs, clean, e := h.resolveRel(p, body.Path)
	if e != nil {
		fsFail(w, e)
		return
	}
	info, gone := lstatMissing(abs)
	if gone {
		WriteError(w, http.StatusNotFound, "Not found")
		return
	}
	isDir := info.IsDir() // a symlink to a folder is a link here: Lstat does not follow it
	if isDir {
		if e := nestedProtected(abs); e != nil {
			fsFail(w, e)
			return
		}
	}
	if isDir && !body.Recursive {
		entries, err := os.ReadDir(abs)
		if err != nil {
			fsFail(w, mapPathError(err))
			return
		}
		if len(entries) > 0 {
			WriteError(w, http.StatusConflict, "The folder is not empty")
			return
		}
	}
	// What was only saved so far is recorded first: the delete can then be undone from the history.
	h.finishFileOp(r.Context(), p)
	var err error
	if isDir {
		err = os.RemoveAll(abs)
	} else {
		err = os.Remove(abs)
	}
	if err != nil {
		fsFail(w, mapPathError(err))
		return
	}
	h.finishFileOp(r.Context(), p)
	WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "path": clean, "type": entryType(info)})
}
