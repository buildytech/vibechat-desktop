package host

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/buildytech/vibechat-desktop/server/internal/codingagent"
	"github.com/buildytech/vibechat-desktop/server/internal/gitx"
	"github.com/buildytech/vibechat-desktop/server/internal/harness"
	"github.com/buildytech/vibechat-desktop/server/internal/store"
)

// The project's harness (ADR 0014): AGENTS.md, CLAUDE.md, .cursor rules and skills, the brief and the host notes, each
// at one level (repo: committed; private: in the project, gitignored by a host-managed block; system: kept here, never
// in the project). The Studio edits them in its Harness section; before every run the host maps them onto the chat's
// runtime (harness.Build): the Cursor SDK reads the project files itself and gets the host notes and the system files
// in front of the message; Pi gets the always rules, the host notes and the system files in its system prompt and the
// glob and description rules as skills. What the host generates for a run is written to .vibechat/harness in the work
// folder (excluded from git, refreshed every run).

func (h *Host) registerHarness() {
	h.router.Handle("GET /projects/:id/harness", h.harnessList)
	h.router.Handle("GET /projects/:id/harness/file", h.harnessRead)
	h.router.Handle("PUT /projects/:id/harness/file", h.harnessWrite)
	h.router.Handle("POST /projects/:id/harness/level", h.harnessMove)
	h.router.Handle("POST /projects/:id/harness/delete", h.harnessDelete)
	h.router.Handle("GET /projects/:id/harness/plan", h.harnessPlan)
}

// harnessAllowed is the Studio's hint of the paths a new file may take (harness.CleanPath decides).
var harnessAllowed = []string{"AGENTS.md", "CLAUDE.md", "<name>.md", ".cursor/rules/<name>.mdc", ".cursor/skills/<name>/SKILL.md", ".buildy/<name>.md"}

func (h *Host) notesKind(p store.Project) harness.NotesKind {
	return harness.NotesKind{PublicOrigin: h.publicOrigin(p), DevPreview: h.hasDevPreview(p)}
}

// notesSource is the host notes file of a project: the stored one, or the default for its preview kind.
func (h *Host) notesSource(p store.Project) (text string, isDefault bool) {
	if h.harness.Available() {
		if s, err := h.harness.ReadSystem(p.ID, harness.NotesPath); err == nil {
			return s, false
		}
	}
	return harness.DefaultNotes(h.notesKind(p)), true
}

// hostNotes is the rendered notes text the agent gets (no trailing blank line), for the default runtime in the project
// folder.
func (h *Host) hostNotes(p store.Project) string {
	rt := ""
	if h.opts.Agents != nil {
		rt = h.opts.Agents.Default()
	}
	return h.hostNotesFor(p, rt, p.Path)
}

// hostNotesFor is hostNotes for one runtime and work folder: {{network}} depends on both (network.go).
func (h *Host) hostNotesFor(p store.Project, runtime, dir string) string {
	src, _ := h.notesSource(p)
	return harness.RenderNotes(src, h.notesKind(p), harness.NotesVars{Toolchain: h.toolchainNote(p), SeedData: h.dataNoteFor(p),
		Network: h.networkNote(h.opts.Store.Network(p.ID), runtime, dir)})
}

// projectHarnessFiles are the harness files in dir (the project folder or a chat's worktree): the defaults, every rule
// and skill, and the private files the host keeps.
func (h *Host) projectHarnessFiles(p store.Project, dir string) []harness.File {
	meta, _ := h.harness.Meta(p.ID)
	seen := map[string]bool{}
	var out []harness.File
	add := func(rel string) {
		rel = filepath.ToSlash(rel)
		if seen[rel] {
			return
		}
		clean, _, err := harness.CleanPath(rel)
		if err != nil || clean != rel {
			return
		}
		abs, ok := resolveInProject(dir, rel)
		if !ok {
			return
		}
		st, err := os.Lstat(abs)
		if err != nil || !st.Mode().IsRegular() || st.Size() > harness.MaxBytes {
			return
		}
		b, err := os.ReadFile(abs)
		if err != nil {
			return
		}
		seen[rel] = true
		lvl := harness.LevelRepo
		if meta.IsPrivate(rel) {
			lvl = harness.LevelPrivate
		}
		out = append(out, harness.File{Path: rel, Level: lvl, Content: string(b)})
	}
	for _, f := range harness.DefaultProjectFiles {
		add(f)
	}
	rules := filepath.Join(dir, ".cursor", "rules")
	_ = filepath.WalkDir(rules, func(full string, d fs.DirEntry, err error) error {
		if err != nil || d.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		if !d.IsDir() && strings.HasSuffix(d.Name(), ".mdc") {
			if rel, err := filepath.Rel(dir, full); err == nil {
				add(rel)
			}
		}
		return nil
	})
	if ents, err := os.ReadDir(filepath.Join(dir, ".cursor", "skills")); err == nil {
		for _, e := range ents {
			if e.IsDir() {
				add(".cursor/skills/" + e.Name() + "/SKILL.md")
			}
		}
	}
	for _, rel := range meta.Private {
		add(rel)
	}
	return out
}

// harnessFiles are every harness file: the project's (read in dir) and the system ones, the host notes included
// (rendered or not: notesRaw keeps the source for the Studio, the run gets the rendered text through Build's notes).
func (h *Host) harnessFiles(p store.Project, dir string) (files []harness.File, notesDefault bool) {
	files = h.projectHarnessFiles(p, dir)
	hasNotes := false
	if h.harness.Available() {
		sys, _ := h.harness.SystemFiles(p.ID)
		for _, f := range sys {
			if f.Path == harness.NotesPath {
				hasNotes = true
			}
		}
		files = append(files, sys...)
	}
	if !hasNotes {
		src, _ := h.notesSource(p)
		files = append(files, harness.File{Path: harness.NotesPath, Level: harness.LevelSystem, Content: src})
		notesDefault = true
	}
	return files, notesDefault
}

type harnessEntry struct {
	Path    string         `json:"path"`
	Level   harness.Level  `json:"level"`
	Kind    harness.Kind   `json:"kind"`
	Bytes   int            `json:"bytes"`
	Default bool           `json:"default,omitempty"`
	Rule    *harness.Rule  `json:"rule,omitempty"`
	Skill   *harness.Skill `json:"skill,omitempty"`
	Uses    []harness.Use  `json:"uses"`
	Content *string        `json:"content,omitempty"`
}

func entryOf(f harness.File, plans []harness.Plan, notesDefault bool) harnessEntry {
	e := harnessEntry{Path: f.Path, Level: f.Level, Kind: f.Kind(), Bytes: len(f.Content), Uses: []harness.Use{}}
	if f.Kind() == harness.KindNotes && f.Level == harness.LevelSystem && notesDefault {
		e.Default = true
	}
	switch f.Kind() {
	case harness.KindRule:
		r, _ := harness.ParseRule(f.Content)
		e.Rule = &r
	case harness.KindSkill:
		s, _ := harness.ParseSkill(f.Content)
		e.Skill = &s
	}
	for _, pl := range plans {
		if u, ok := pl.Uses[harness.Key(f.Level, f.Path)]; ok {
			e.Uses = append(e.Uses, u)
		}
	}
	return e
}

func (h *Host) harnessPlans(p store.Project, files []harness.File) []harness.Plan {
	var out []harness.Plan
	for _, rt := range harness.Runtimes {
		out = append(out, harness.Build(rt, files, h.hostNotesFor(p, rt, p.Path)))
	}
	return out
}

func levelsJSON(available bool) []harness.LevelInfo {
	out := append([]harness.LevelInfo(nil), harness.Levels...)
	if !available {
		for i := range out {
			if out[i].ID == harness.LevelSystem {
				out[i].Available = false
			}
		}
	}
	return out
}

func (h *Host) harnessList(w http.ResponseWriter, _ *http.Request, prm Params) {
	p, ok := h.project(w, prm["id"])
	if !ok {
		return
	}
	files, notesDefault := h.harnessFiles(p, p.Path)
	plans := h.harnessPlans(p, files)
	entries := make([]harnessEntry, 0, len(files))
	for _, f := range files {
		entries = append(entries, entryOf(f, plans, notesDefault))
	}
	WriteJSON(w, http.StatusOK, map[string]any{"levels": levelsJSON(h.harness.Available()), "runtimes": harness.Runtimes, "files": entries, "allowed": harnessAllowed})
}

// harnessTarget checks a path and a level from a request.
func (h *Host) harnessTarget(w http.ResponseWriter, rawPath, rawLevel string) (string, harness.Kind, harness.Level, bool) {
	clean, kind, err := harness.CleanPath(rawPath)
	if err != nil {
		WriteError(w, http.StatusBadRequest, "This path cannot be a harness file: use AGENTS.md, CLAUDE.md, a .md file at the root, .cursor/rules/<name>.mdc, .cursor/skills/<name>/SKILL.md or .buildy/<name>.md")
		return "", "", "", false
	}
	lvl, ok := harness.ParseLevel(rawLevel)
	if !ok {
		WriteError(w, http.StatusBadRequest, "Unknown level")
		return "", "", "", false
	}
	if lvl == harness.LevelSystem && !h.harness.Available() {
		WriteError(w, http.StatusNotImplemented, harness.ErrNoStore.Error())
		return "", "", "", false
	}
	if !harness.AllowedAt(kind, lvl) {
		WriteError(w, http.StatusBadRequest, "The host notes are a system-level file")
		return "", "", "", false
	}
	return clean, kind, lvl, true
}

// readHarness answers a file's content at a level.
func (h *Host) readHarness(p store.Project, rel string, lvl harness.Level) (string, bool, error) {
	if lvl == harness.LevelSystem {
		s, err := h.harness.ReadSystem(p.ID, rel)
		if errors.Is(err, fs.ErrNotExist) && rel == harness.NotesPath {
			src, _ := h.notesSource(p)
			return src, true, nil
		}
		return s, false, err
	}
	meta, _ := h.harness.Meta(p.ID)
	if meta.IsPrivate(rel) != (lvl == harness.LevelPrivate) {
		return "", false, fs.ErrNotExist
	}
	abs, ok := resolveInProject(p.Path, rel)
	if !ok {
		return "", false, fs.ErrNotExist
	}
	st, err := os.Lstat(abs)
	if err != nil {
		return "", false, err
	}
	if !st.Mode().IsRegular() || st.Size() > harness.MaxBytes {
		return "", false, fs.ErrNotExist
	}
	b, err := os.ReadFile(abs)
	return string(b), false, err
}

func (h *Host) entryFor(p store.Project, rel string, lvl harness.Level) harnessEntry {
	files, notesDefault := h.harnessFiles(p, p.Path)
	plans := h.harnessPlans(p, files)
	for _, f := range files {
		if f.Path == rel && f.Level == lvl {
			return entryOf(f, plans, notesDefault)
		}
	}
	return harnessEntry{Path: rel, Level: lvl, Kind: harness.KindOf(rel), Uses: []harness.Use{}}
}

func (h *Host) harnessRead(w http.ResponseWriter, r *http.Request, prm Params) {
	p, ok := h.project(w, prm["id"])
	if !ok {
		return
	}
	rel, _, lvl, ok := h.harnessTarget(w, r.URL.Query().Get("path"), r.URL.Query().Get("level"))
	if !ok {
		return
	}
	content, _, err := h.readHarness(p, rel, lvl)
	if err != nil {
		WriteError(w, http.StatusNotFound, "No such harness file")
		return
	}
	e := h.entryFor(p, rel, lvl)
	e.Content = &content
	WriteJSON(w, http.StatusOK, e)
}

// harnessBusy refuses a project-level change while the agent works in the project or an import runs (a commit then
// would sweep half-done work), and takes the project's file lock.
func (h *Host) harnessBusy(w http.ResponseWriter, p store.Project) (unlock func(), ok bool) {
	if h.agentWorking(p.ID) {
		WriteError(w, http.StatusConflict, "The agent is working in this project. Try again when it has finished.")
		return nil, false
	}
	if h.progressFor(p.ID) != nil {
		WriteError(w, http.StatusConflict, "The project is being imported. Try again when it has finished.")
		return nil, false
	}
	mu := h.fsLock(p.ID)
	mu.Lock()
	return mu.Unlock, true
}

// writeProjectHarness writes a project file (making its folders).
func writeProjectHarness(p store.Project, rel, content string) error {
	abs, ok := resolveInProject(p.Path, rel)
	if !ok {
		return errors.New("invalid path")
	}
	if st, err := os.Lstat(abs); err == nil && !st.Mode().IsRegular() {
		return errors.New("not a regular file")
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return err
	}
	return os.WriteFile(abs, []byte(content), 0o644)
}

// syncPrivate brings the host-managed .gitignore block in line with the private list and takes newly private files out
// of the index (the file stays on disk).
func (h *Host) syncPrivate(ctx context.Context, p store.Project) error {
	meta, err := h.harness.Meta(p.ID)
	if err != nil {
		return err
	}
	gi := filepath.Join(p.Path, ".gitignore")
	if st, err := os.Lstat(gi); err == nil && !st.Mode().IsRegular() {
		return errors.New(".gitignore is not a regular file")
	}
	old, _ := os.ReadFile(gi)
	next := harness.IgnoreBlock(string(old), meta.Private)
	if next != string(old) {
		if next == "" {
			_ = os.Remove(gi)
		} else if err := os.WriteFile(gi, []byte(next), 0o644); err != nil {
			return err
		}
	}
	for _, rel := range meta.Private {
		if _, err := gitx.Run(ctx, p.Path, "ls-files", "--error-unmatch", "--", rel); err == nil {
			if _, err := gitx.Run(ctx, p.Path, "rm", "-q", "--cached", "--", rel); err != nil {
				return err
			}
		}
	}
	return nil
}

// commitHarness records a project-level harness change; it answers the new commit's short hash ("" = nothing to commit).
func (h *Host) commitHarness(ctx context.Context, p store.Project, msg string) (string, error) {
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	before, _ := gitx.Run(cctx, p.Path, "rev-parse", "HEAD")
	if err := gitx.CommitAll(cctx, p.Path, msg); err != nil {
		return "", err
	}
	after, _ := gitx.Run(cctx, p.Path, "rev-parse", "--short", "HEAD")
	full, _ := gitx.Run(cctx, p.Path, "rev-parse", "HEAD")
	if full == before {
		return "", nil
	}
	return after, nil
}

func validBrief(kind harness.Kind, content string) bool {
	if kind != harness.KindBrief {
		return true
	}
	var v map[string]any
	return json.Unmarshal([]byte(content), &v) == nil && v != nil
}

func (h *Host) harnessWrite(w http.ResponseWriter, r *http.Request, prm Params) {
	p, ok := h.project(w, prm["id"])
	if !ok {
		return
	}
	var body struct {
		Path    string `json:"path"`
		Level   string `json:"level"`
		Content string `json:"content"`
	}
	if err := readJSON(r, harness.MaxBytes+64<<10, &body); err != nil {
		if errors.Is(err, errTooLarge) {
			WriteError(w, http.StatusRequestEntityTooLarge, "The file is too large")
		} else {
			WriteError(w, http.StatusBadRequest, "Invalid request")
		}
		return
	}
	rel, kind, lvl, ok := h.harnessTarget(w, body.Path, body.Level)
	if !ok {
		return
	}
	if len(body.Content) > harness.MaxBytes {
		WriteError(w, http.StatusRequestEntityTooLarge, "The file is too large")
		return
	}
	if !validBrief(kind, body.Content) {
		WriteError(w, http.StatusUnprocessableEntity, "The brief must be a JSON object")
		return
	}
	if lvl == harness.LevelSystem {
		if err := h.harness.WriteSystem(p.ID, rel, body.Content); err != nil {
			WriteError(w, http.StatusInternalServerError, "Could not save the file")
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "file": h.entryFor(p, rel, lvl)})
		return
	}
	meta, _ := h.harness.Meta(p.ID)
	if lvl == harness.LevelRepo && meta.IsPrivate(rel) {
		WriteError(w, http.StatusConflict, "This file is private; change its level first")
		return
	}
	if lvl == harness.LevelPrivate && !meta.IsPrivate(rel) {
		if abs, ok := resolveInProject(p.Path, rel); ok {
			if _, err := os.Lstat(abs); err == nil {
				WriteError(w, http.StatusConflict, "This file is in the repository; change its level first")
				return
			}
		}
	}
	if lvl == harness.LevelPrivate && !h.harness.Available() {
		WriteError(w, http.StatusNotImplemented, harness.ErrNoStore.Error())
		return
	}
	unlock, ok := h.harnessBusy(w, p)
	if !ok {
		return
	}
	defer unlock()
	ctx := r.Context()
	if _, err := h.commitHarness(ctx, p, "Studio edits"); err != nil {
		h.opts.Log("harness: could not record earlier edits: " + err.Error())
	}
	if err := writeProjectHarness(p, rel, body.Content); err != nil {
		WriteError(w, http.StatusInternalServerError, "Could not save the file")
		return
	}
	msg := "Harness: " + rel
	if lvl == harness.LevelPrivate {
		if err := h.harness.SetPrivate(p.ID, rel, true); err != nil {
			WriteError(w, http.StatusInternalServerError, "Could not keep the file private")
			return
		}
		if err := h.syncPrivate(ctx, p); err != nil {
			WriteError(w, http.StatusInternalServerError, "Could not update .gitignore: "+err.Error())
			return
		}
		msg = "Harness: keep " + rel + " private"
	}
	commit, err := h.commitHarness(ctx, p, msg)
	if err != nil {
		h.opts.Log("harness: commit: " + err.Error())
	}
	out := map[string]any{"ok": true, "file": h.entryFor(p, rel, lvl)}
	if commit != "" {
		out["commit"] = commit
	}
	WriteJSON(w, http.StatusOK, out)
}

// removeProjectHarness deletes a project file and the folders it leaves empty up to (not including) the project root.
func removeProjectHarness(p store.Project, rel string) error {
	abs, ok := resolveInProject(p.Path, rel)
	if !ok {
		return errors.New("invalid path")
	}
	if err := os.Remove(abs); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	stop := map[string]bool{".": true, ".cursor": true, ".cursor/rules": true, ".cursor/skills": true, ".buildy": true}
	for dir := path.Dir(rel); !stop[dir]; dir = path.Dir(dir) {
		if err := os.Remove(filepath.Join(p.Path, filepath.FromSlash(dir))); err != nil {
			break // not empty
		}
	}
	return nil
}

func (h *Host) harnessMove(w http.ResponseWriter, r *http.Request, prm Params) {
	p, ok := h.project(w, prm["id"])
	if !ok {
		return
	}
	var body struct {
		Path string `json:"path"`
		From string `json:"from"`
		To   string `json:"to"`
	}
	if err := readJSON(r, 16<<10, &body); err != nil {
		WriteError(w, http.StatusBadRequest, "Invalid request")
		return
	}
	rel, _, from, ok := h.harnessTarget(w, body.Path, body.From)
	if !ok {
		return
	}
	_, _, to, ok := h.harnessTarget(w, body.Path, body.To)
	if !ok {
		return
	}
	if from == to {
		WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "file": h.entryFor(p, rel, to)})
		return
	}
	if !h.harness.Available() {
		WriteError(w, http.StatusNotImplemented, harness.ErrNoStore.Error())
		return
	}
	content, isDefault, err := h.readHarness(p, rel, from)
	if err != nil || isDefault {
		WriteError(w, http.StatusNotFound, "No such harness file")
		return
	}
	if to == harness.LevelSystem {
		if _, err := h.harness.ReadSystem(p.ID, rel); err == nil {
			WriteError(w, http.StatusConflict, "A system-level file with this path exists already")
			return
		}
	}
	if from == harness.LevelSystem {
		if abs, ok := resolveInProject(p.Path, rel); ok {
			if _, err := os.Lstat(abs); err == nil {
				WriteError(w, http.StatusConflict, "The project has a file with this path already")
				return
			}
		}
	}
	unlock, ok := h.harnessBusy(w, p)
	if !ok {
		return
	}
	defer unlock()
	ctx := r.Context()
	if _, err := h.commitHarness(ctx, p, "Studio edits"); err != nil {
		h.opts.Log("harness: could not record earlier edits: " + err.Error())
	}
	fail := func(msg string) { WriteError(w, http.StatusInternalServerError, msg) }
	switch {
	case to == harness.LevelSystem: // out of the project
		if err := h.harness.WriteSystem(p.ID, rel, content); err != nil {
			fail("Could not store the file")
			return
		}
		if err := removeProjectHarness(p, rel); err != nil {
			fail("Could not remove the file from the project")
			return
		}
		_ = h.harness.SetPrivate(p.ID, rel, false)
	case from == harness.LevelSystem: // into the project
		if err := writeProjectHarness(p, rel, content); err != nil {
			fail("Could not write the file")
			return
		}
		if err := h.harness.SetPrivate(p.ID, rel, to == harness.LevelPrivate); err != nil {
			fail("Could not update the level")
			return
		}
		_ = h.harness.DeleteSystem(p.ID, rel)
	default: // repo <-> private: the same file, in or out of git
		if err := h.harness.SetPrivate(p.ID, rel, to == harness.LevelPrivate); err != nil {
			fail("Could not update the level")
			return
		}
	}
	if err := h.syncPrivate(ctx, p); err != nil {
		fail("Could not update .gitignore: " + err.Error())
		return
	}
	commit, err := h.commitHarness(ctx, p, "Harness: "+rel+" "+string(from)+" -> "+string(to))
	if err != nil {
		h.opts.Log("harness: commit: " + err.Error())
	}
	out := map[string]any{"ok": true, "file": h.entryFor(p, rel, to)}
	if commit != "" {
		out["commit"] = commit
	}
	WriteJSON(w, http.StatusOK, out)
}

func (h *Host) harnessDelete(w http.ResponseWriter, r *http.Request, prm Params) {
	p, ok := h.project(w, prm["id"])
	if !ok {
		return
	}
	var body struct {
		Path  string `json:"path"`
		Level string `json:"level"`
	}
	if err := readJSON(r, 16<<10, &body); err != nil {
		WriteError(w, http.StatusBadRequest, "Invalid request")
		return
	}
	rel, _, lvl, ok := h.harnessTarget(w, body.Path, body.Level)
	if !ok {
		return
	}
	if lvl == harness.LevelSystem {
		if err := h.harness.DeleteSystem(p.ID, rel); err != nil {
			WriteError(w, http.StatusInternalServerError, "Could not delete the file")
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}
	if _, _, err := h.readHarness(p, rel, lvl); err != nil {
		WriteError(w, http.StatusNotFound, "No such harness file")
		return
	}
	unlock, ok := h.harnessBusy(w, p)
	if !ok {
		return
	}
	defer unlock()
	ctx := r.Context()
	if _, err := h.commitHarness(ctx, p, "Studio edits"); err != nil {
		h.opts.Log("harness: could not record earlier edits: " + err.Error())
	}
	if err := removeProjectHarness(p, rel); err != nil {
		WriteError(w, http.StatusInternalServerError, "Could not delete the file")
		return
	}
	if lvl == harness.LevelPrivate {
		_ = h.harness.SetPrivate(p.ID, rel, false)
		if err := h.syncPrivate(ctx, p); err != nil {
			WriteError(w, http.StatusInternalServerError, "Could not update .gitignore: "+err.Error())
			return
		}
	}
	commit, _ := h.commitHarness(ctx, p, "Harness: delete "+rel)
	out := map[string]any{"ok": true}
	if commit != "" {
		out["commit"] = commit
	}
	WriteJSON(w, http.StatusOK, out)
}

func (h *Host) harnessPlan(w http.ResponseWriter, r *http.Request, prm Params) {
	p, ok := h.project(w, prm["id"])
	if !ok {
		return
	}
	rt := r.URL.Query().Get("runtime")
	if rt == "" {
		rt = harness.RuntimeCursor
	}
	known := false
	for _, k := range harness.Runtimes {
		known = known || k == rt
	}
	if !known {
		WriteError(w, http.StatusBadRequest, "Unknown runtime")
		return
	}
	files, _ := h.harnessFiles(p, p.Path)
	pl := harness.Build(rt, files, h.hostNotesFor(p, rt, p.Path))
	gen := make([]map[string]any, 0, len(pl.Files))
	for _, g := range pl.Files {
		gen = append(gen, map[string]any{"path": g.Path, "bytes": len(g.Content)})
	}
	WriteJSON(w, http.StatusOK, map[string]any{"runtime": pl.Runtime, "prefix": pl.Prefix, "systemAppend": pl.SystemAppend,
		"skillDirs": pl.SkillDirs, "skills": pl.Skills, "files": gen})
}

// prepareHarness readies the work folder for a run and answers the prompt the runtime gets: private files copied in
// (a worktree has no gitignored files), the generated files of the plan written under .vibechat/harness, and the
// message with the prefix (Cursor) or the system prompt addition and skill folders (Pi).
func (h *Host) prepareHarness(p store.Project, dir, runtime, text string) (codingagent.Prompt, error) {
	if filepath.Clean(dir) != filepath.Clean(p.Path) {
		meta, _ := h.harness.Meta(p.ID)
		for _, rel := range meta.Private {
			content, _, err := h.readHarness(p, rel, harness.LevelPrivate)
			if err != nil {
				continue
			}
			if err := writeIn(dir, rel, content); err != nil {
				h.opts.Log("harness: private file " + rel + ": " + err.Error())
			}
		}
	}
	files, _ := h.harnessFiles(p, dir)
	pl := harness.Build(runtime, files, h.hostNotesFor(p, runtime, dir))
	if err := writeGenerated(dir, pl.Files); err != nil {
		return codingagent.Prompt{}, err
	}
	_ = excludeFromGit(p.Path, "/"+previewReportDir+"/")
	prompt := codingagent.Prompt{Text: pl.Prefix + text}
	if runtime == harness.RuntimePi {
		prompt.SystemAppend = pl.SystemAppend
		for _, d := range pl.SkillDirs {
			prompt.SkillPaths = append(prompt.SkillPaths, filepath.Join(dir, filepath.FromSlash(d)))
		}
	}
	return prompt, nil
}

// writeIn writes rel under dir through os.Root (the agent owns dir and may have planted links).
func writeIn(dir, rel, content string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	if d := path.Dir(rel); d != "." {
		if err := root.MkdirAll(filepath.FromSlash(d), 0o755); err != nil {
			return err
		}
	}
	_ = root.Remove(filepath.FromSlash(rel))
	return root.WriteFile(filepath.FromSlash(rel), []byte(content), 0o644)
}

// writeGenerated replaces .vibechat/harness in dir with the plan's files.
func writeGenerated(dir string, files []harness.Generated) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	if st, err := root.Lstat(previewReportDir); err == nil && !st.IsDir() {
		if err := root.Remove(previewReportDir); err != nil {
			return err
		}
	}
	if err := root.RemoveAll(filepath.FromSlash(harness.GenDir)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	for _, g := range files {
		if !strings.HasPrefix(g.Path, harness.GenDir+"/") {
			continue
		}
		if err := root.MkdirAll(filepath.FromSlash(path.Dir(g.Path)), 0o755); err != nil {
			return err
		}
		if err := root.WriteFile(filepath.FromSlash(g.Path), []byte(g.Content), 0o444); err != nil {
			return err
		}
	}
	return nil
}
