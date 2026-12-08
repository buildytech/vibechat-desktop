package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/buildytech/mcp/macros"
	"github.com/buildytech/vibechat-desktop/server/internal/gitx"
	"github.com/buildytech/vibechat-desktop/server/internal/store"
)

// Site variables (ADR 0022): [[NAME]] macros in a project's files and, for a managed site, in its records; values in
// macros.json at the project root (plain data: the starter never reads it). The registry groups the uses by name;
// Apply writes the values into the text (escaped for the file type), saves records through the site's own API (the
// same path as the editor and an MCP agent: each save is a revision), records what it inserted where (so a changed
// value can be written again) and commits files and macros.json in one commit. Production Publish refuses while a
// macro remains.

const (
	varsBodyMax = 1 << 20
	// varsEntriesMax bounds the records read from a site (100 per page).
	varsEntriesMax = 5000
	// dbPlacePrefix marks a record field in places: db:<entry id>/<field>.
	dbPlacePrefix = "db:"
)

// varsSkipDirs are folders of a project that hold no site text (tools, builds, local data).
var varsSkipDirs = append(append([]string{}, macros.DefaultSkipDirs...), ".vibechat", "storage", "pb_data", "uploads", "coverage", ".cache")

func varsWalk() macros.WalkOptions {
	return macros.WalkOptions{SkipDirs: varsSkipDirs, Exclude: []string{macros.FileName, "*.min.js", "*.lock", "*-lock.json"}}
}

func (h *Host) registerVariables() {
	h.router.Handle("GET /projects/:id/variables", h.getVariables)
	h.router.Handle("PUT /projects/:id/variables", h.putVariables)
	h.router.Handle("POST /projects/:id/variables/apply", h.applyVariables)
}

// dbField is one text field of a site record.
type dbField struct {
	id, kind, slug, title, field string
	text                         string
	version                      float64
}

func (f dbField) place() string { return dbPlacePrefix + f.id + "/" + f.field }

// varsManaged reports whether the project's records are part of the registry.
func (h *Host) varsManaged(p store.Project) bool {
	return h.opts.Managed != nil && h.managedOn(p.ID) && !h.managedBusy(p.ID)
}

// siteJSON calls the site's API and decodes a 2xx JSON answer.
func (h *Host) siteJSON(ctx context.Context, p store.Project, method, path string, body any, out any) error {
	var raw []byte
	ctype := ""
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		raw, ctype = b, "application/json"
	}
	source := ""
	if method != http.MethodGet {
		source = "studio"
	}
	res, err := h.siteCall(ctx, p, method, path, raw, ctype, source)
	if err != nil {
		return err
	}
	if res.status < 200 || res.status > 299 {
		var problem struct {
			Message string `json:"message"`
			Error   string `json:"error"`
		}
		_ = json.Unmarshal(res.body, &problem)
		msg := problem.Message
		if msg == "" {
			msg = problem.Error
		}
		if msg == "" {
			msg = fmt.Sprintf("the site answered %d", res.status)
		}
		return errors.New(msg)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(res.body, out)
}

// readSiteFields reads every record of a managed site (drafts too: the Studio token may read them) and answers its
// text fields: title, excerpt, content and string metadata.
func (h *Host) readSiteFields(ctx context.Context, p store.Project) ([]dbField, error) {
	var out []dbField
	for page := 1; page*100 <= varsEntriesMax+100; page++ {
		var list struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
			Total   int `json:"total"`
			PerPage int `json:"per_page"`
		}
		if err := h.siteJSON(ctx, p, http.MethodGet, "/api/v1/entries?per_page=100&page="+strconv.Itoa(page), nil, &list); err != nil {
			return nil, err
		}
		for _, row := range list.Data {
			if !entryIDRe.MatchString(row.ID) {
				continue
			}
			var e map[string]any
			if err := h.siteJSON(ctx, p, http.MethodGet, "/api/v1/entries/"+row.ID, nil, &e); err != nil {
				return nil, err
			}
			out = append(out, entryTextFields(row.ID, e)...)
		}
		per := list.PerPage
		if per <= 0 {
			per = 100
		}
		if len(list.Data) == 0 || page*per >= list.Total {
			break
		}
	}
	return out, nil
}

func entryTextFields(id string, e map[string]any) []dbField {
	kind, _ := e["kind"].(string)
	slug, _ := e["slug"].(string)
	title, _ := e["title"].(string)
	ver, _ := e["version"].(float64)
	mk := func(field, text string) dbField {
		return dbField{id: id, kind: kind, slug: slug, title: title, field: field, text: text, version: ver}
	}
	var out []dbField
	for _, f := range []string{"title", "excerpt", "content"} {
		if s, ok := e[f].(string); ok {
			out = append(out, mk(f, s))
		}
	}
	if md, ok := e["metadata"].(map[string]any); ok {
		keys := make([]string, 0, len(md))
		for k := range md {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if v, ok := md[k].(map[string]any); ok {
				if s, ok := v["value"].(string); ok {
					out = append(out, mk("metadata."+k, s))
				}
			}
		}
	}
	return out
}

// varsState is what the registry is built from.
type varsState struct {
	doc       macros.Doc
	exists    bool
	files     []macros.File
	db        []dbField
	dbRead    bool
	dbErr     string
	managed   bool
	siteAlive bool
}

func (h *Host) varsFile(p store.Project) string { return filepath.Join(p.Path, macros.FileName) }

// loadVars scans the project; with db it also reads the records of a managed site whose preview runs.
func (h *Host) loadVars(ctx context.Context, p store.Project, db bool) (varsState, error) {
	var st varsState
	if _, err := os.Lstat(h.varsFile(p)); err == nil {
		st.exists = true
	}
	doc, err := macros.LoadDoc(h.varsFile(p))
	if err != nil {
		return st, fmt.Errorf("%s: %v", macros.FileName, err)
	}
	st.doc = doc
	files, err := macros.ScanTree([]string{p.Path}, varsWalk())
	if err != nil {
		return st, err
	}
	for i := range files {
		files[i].Rel = filepath.ToSlash(files[i].Rel)
	}
	st.files = files
	st.managed = h.varsManaged(p)
	if st.managed {
		_, _, terr := h.siteTarget(p)
		st.siteAlive = terr == nil
		if db && st.siteAlive {
			fields, err := h.readSiteFields(ctx, p)
			if err != nil {
				st.dbErr = redactManaged(err.Error())
			} else {
				st.db, st.dbRead = fields, true
			}
		} else if db {
			st.dbErr = errSiteDown.Error()
		}
	}
	return st, nil
}

func (st varsState) places() []macros.Place {
	var out []macros.Place
	for _, f := range st.files {
		for _, o := range f.Occurrences {
			out = append(out, macros.Place{Where: f.Rel, Occ: o})
		}
	}
	for _, f := range st.db {
		if !strings.Contains(f.text, "[[") {
			continue
		}
		for _, o := range macros.Scan(f.text) {
			o.Kind = macros.CtxText
			out = append(out, macros.Place{Where: f.place(), Occ: o})
		}
	}
	return out
}

func (h *Host) varsAnswer(st varsState) map[string]any {
	vars := macros.Registry(st.places(), st.doc)
	remaining := 0
	for _, v := range vars {
		remaining += v.Count
	}
	entries := map[string]any{}
	for _, f := range st.db {
		if _, ok := entries[f.id]; !ok {
			entries[f.id] = map[string]any{"kind": f.kind, "slug": f.slug, "title": f.title}
		}
	}
	out := map[string]any{
		"file": macros.FileName, "exists": st.exists, "managed": st.managed, "siteRunning": st.siteAlive,
		"types": macros.Types, "groups": macros.Groups, "variables": vars, "remaining": remaining, "entries": entries,
	}
	if st.dbErr != "" {
		out["dbError"] = st.dbErr
	}
	return out
}

func (h *Host) getVariables(w http.ResponseWriter, r *http.Request, prm Params) {
	p, ok := h.project(w, prm["id"])
	if !ok {
		return
	}
	st, err := h.loadVars(r.Context(), p, true)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	WriteJSON(w, http.StatusOK, h.varsAnswer(st))
}

// beginVarsOp guards a change: no agent run, no import, one file operation at a time.
func (h *Host) beginVarsOp(w http.ResponseWriter, r *http.Request, prm Params, body any) (store.Project, func(), bool) {
	p, ok := h.project(w, prm["id"])
	if !ok {
		return p, nil, false
	}
	if err := readJSON(r, varsBodyMax, body); err != nil {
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

type varInput struct {
	Value  *string `json:"value"`
	Source *string `json:"source"`
	Type   *string `json:"type"`
	Group  *string `json:"group"`
}

var varNameOK = func(name string) bool {
	occ := macros.Scan("[[" + name + "]]")
	return len(occ) == 1 && !occ[0].Escaped && occ[0].Name == name && len(name) <= 120
}

func sameCounts(a, b map[string]int) bool {
	if len(a) != len(b) {
		return false
	}
	for k, n := range a {
		if b[k] != n {
			return false
		}
	}
	return true
}

func (h *Host) putVariables(w http.ResponseWriter, r *http.Request, prm Params) {
	var body struct {
		Values map[string]varInput `json:"values"`
	}
	p, unlock, ok := h.beginVarsOp(w, r, prm, &body)
	if !ok {
		return
	}
	defer unlock()
	st, err := h.loadVars(r.Context(), p, false)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	reg := map[string]macros.Var{}
	for _, v := range macros.Registry(st.places(), st.doc) {
		reg[v.Name] = v
	}
	doc := st.doc
	names := make([]string, 0, len(body.Values))
	for n := range body.Values {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		in := body.Values[name]
		if !varNameOK(name) {
			WriteError(w, http.StatusBadRequest, "Invalid variable name: "+name)
			return
		}
		e := doc.Macros[name]
		if in.Type != nil {
			if *in.Type != "" && !contains(macros.Types, *in.Type) {
				WriteError(w, http.StatusBadRequest, name+": unknown type")
				return
			}
			e.Type = *in.Type
		}
		if in.Group != nil {
			if *in.Group != "" && !contains(macros.Groups, *in.Group) {
				WriteError(w, http.StatusBadRequest, name+": unknown group")
				return
			}
			e.Group = *in.Group
		}
		if in.Source != nil {
			s := strings.TrimSpace(*in.Source)
			if len(s) > 500 || strings.ContainsAny(s, "\r\n") {
				WriteError(w, http.StatusBadRequest, name+": the source is one line of at most 500 characters")
				return
			}
			e.Source = s
		}
		if in.Value != nil {
			typ := e.Type
			if typ == "" {
				typ = reg[name].Type
				if typ == "" {
					typ = macros.InferType(name, nil)
				}
			}
			v := *in.Value
			if typ != macros.TypeMultiline {
				v = strings.TrimSpace(v)
			} else {
				v = strings.TrimRight(strings.ReplaceAll(v, "\r\n", "\n"), " \n")
			}
			if err := macros.Validate(typ, v); err != nil {
				WriteError(w, http.StatusBadRequest, name+": "+err.Error())
				return
			}
			e.Value, e.HasValue = v, v != ""
		}
		if doc.Macros == nil {
			doc.Macros = macros.Values{}
		}
		doc.Macros[name] = e
	}
	if err := h.writeVarsDoc(p, doc); err != nil {
		WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if _, err := commitPaths(r.Context(), p.Path, "Site variables: save "+macros.FileName, []string{macros.FileName}); err != nil {
		h.opts.Log("variables " + p.ID + ": could not commit " + macros.FileName + ": " + err.Error())
	}
	st, err = h.loadVars(r.Context(), p, true)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	WriteJSON(w, http.StatusOK, h.varsAnswer(st))
}

func (h *Host) writeVarsDoc(p store.Project, doc macros.Doc) error {
	raw, err := doc.Marshal()
	if err != nil {
		return err
	}
	path := h.varsFile(p)
	if fi, err := os.Lstat(path); err == nil && !fi.Mode().IsRegular() {
		return errors.New(macros.FileName + " is not a regular file")
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// commitPaths commits exactly paths (relative to dir) when one of them changed; it answers the new commit's sha.
func commitPaths(ctx context.Context, dir, msg string, paths []string) (string, error) {
	if len(paths) == 0 {
		return "", nil
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	args := append([]string{"add", "--"}, paths...)
	if _, err := gitx.Run(cctx, dir, args...); err != nil {
		return "", err
	}
	st, err := gitx.Run(cctx, dir, append([]string{"status", "--porcelain", "--"}, paths...)...)
	if err != nil || st == "" {
		return "", err
	}
	if _, err := gitx.Run(cctx, dir, append([]string{"commit", "-q", "-m", msg, "--"}, paths...)...); err != nil {
		return "", err
	}
	return gitx.Run(cctx, dir, "rev-parse", "HEAD")
}

type varConflict struct {
	Name   string `json:"name"`
	Place  string `json:"place"`
	Reason string `json:"reason"`
}

type applyResult struct {
	Commit    string        `json:"commit,omitempty"`
	Files     []string      `json:"files"`
	Records   []string      `json:"records"`
	Filled    int           `json:"filled"`
	Reapplied int           `json:"reapplied"`
	Conflicts []varConflict `json:"conflicts"`
	Error     string        `json:"error,omitempty"`
}

func (h *Host) applyVariables(w http.ResponseWriter, r *http.Request, prm Params) {
	var body struct {
		Names []string `json:"names"`
	}
	p, unlock, ok := h.beginVarsOp(w, r, prm, &body)
	if !ok {
		return
	}
	defer unlock()
	ctx := r.Context()
	st, err := h.loadVars(ctx, p, true)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if st.managed && !st.dbRead {
		WriteError(w, http.StatusConflict, "The site's records cannot be read ("+st.dbErr+"). Start the preview, then apply again: files and records are changed together.")
		return
	}
	res, status, err := h.doApply(ctx, p, st, body.Names)
	if err != nil && status != http.StatusBadGateway {
		WriteError(w, status, err.Error())
		return
	}
	if err != nil {
		res.Error = redactManaged(err.Error())
	}
	st2, lerr := h.loadVars(ctx, p, true)
	if lerr != nil {
		WriteError(w, http.StatusInternalServerError, lerr.Error())
		return
	}
	out := h.varsAnswer(st2)
	out["apply"] = res
	if res.Error != "" {
		out["error"] = "Some records were not saved: " + res.Error
		WriteJSON(w, http.StatusBadGateway, out)
		return
	}
	WriteJSON(w, http.StatusOK, out)
}

// doApply fills and re-applies; status is the HTTP status of a failure (502: the site failed part-way, the rest is
// committed and recorded).
func (h *Host) doApply(ctx context.Context, p store.Project, st varsState, only []string) (applyResult, int, error) {
	res := applyResult{Files: []string{}, Records: []string{}, Conflicts: []varConflict{}}
	doc := st.doc
	if doc.Applied == nil {
		doc.Applied = map[string]macros.Applied{}
	}
	want := func(name string) bool { return len(only) == 0 || contains(only, name) }
	reg := map[string]macros.Var{}
	for _, v := range macros.Registry(st.places(), doc) {
		reg[v.Name] = v
	}
	values := map[string]string{}
	for name, e := range doc.Macros {
		if !want(name) || !e.HasValue || e.Value == "" {
			continue
		}
		typ := reg[name].Type
		if err := macros.Validate(typ, e.Value); err != nil {
			return res, http.StatusBadRequest, fmt.Errorf("%s: %v", name, err)
		}
		values[name] = e.Value
	}
	// Re-apply: names whose recorded value differs from the current one.
	type reapply struct{ name, old, repl string }
	var re []reapply
	for name, a := range doc.Applied {
		if v, ok := values[name]; ok && want(name) && a.Value != v && a.Value != "" {
			re = append(re, reapply{name, a.Value, v})
		}
	}
	sort.Slice(re, func(i, j int) bool { return re[i].name < re[j].name })
	now := time.Now().UTC().Format(time.RFC3339)
	inserted := map[string]map[string]int{} // name -> place -> count
	addCount := func(name, place string, n int) {
		if inserted[name] == nil {
			inserted[name] = map[string]int{}
		}
		inserted[name][place] += n
	}
	movedPlaces := map[string]map[string]bool{} // name -> places re-applied

	// Files: fill, then re-apply, all in memory first.
	newText := map[string]string{}
	textOf := func(rel string) (string, bool) {
		if t, ok := newText[rel]; ok {
			return t, true
		}
		abs := filepath.Join(p.Path, filepath.FromSlash(rel))
		fi, err := os.Lstat(abs)
		if err != nil || !fi.Mode().IsRegular() {
			return "", false
		}
		b, err := os.ReadFile(abs)
		if err != nil {
			return "", false
		}
		return string(b), true
	}
	for _, f := range st.files {
		text, ok := textOf(f.Rel)
		if !ok {
			continue
		}
		r, err := macros.Fill(text, macros.Options{Values: values, NoDefaults: true, Escape: macros.EscaperFor(f.Rel)})
		if err != nil {
			return res, http.StatusBadRequest, err
		}
		for _, o := range r.Filled {
			addCount(o.Name, f.Rel, 1)
			res.Filled++
		}
		if r.Changed {
			newText[f.Rel] = r.Out
		}
	}
	// DB fields: fill.
	type fieldKey struct{ id, field string }
	newField := map[fieldKey]string{}
	fieldByKey := map[fieldKey]dbField{}
	for _, f := range st.db {
		fieldByKey[fieldKey{f.id, f.field}] = f
		if !strings.Contains(f.text, "[[") {
			continue
		}
		r, err := macros.Fill(f.text, macros.Options{Values: values, NoDefaults: true})
		if err != nil {
			return res, http.StatusBadRequest, err
		}
		for _, o := range r.Filled {
			addCount(o.Name, f.place(), 1)
			res.Filled++
		}
		if r.Changed {
			newField[fieldKey{f.id, f.field}] = r.Out
		}
	}
	// Re-apply in recorded places.
	for _, x := range re {
		for place, n := range doc.Applied[x.name].Places {
			if rest, ok := strings.CutPrefix(place, dbPlacePrefix); ok {
				id, field, _ := strings.Cut(rest, "/")
				k := fieldKey{id, field}
				cur, okf := newField[k]
				if !okf {
					f, found := fieldByKey[k]
					if !found {
						res.Conflicts = append(res.Conflicts, varConflict{x.name, place, "the record or field is gone"})
						continue
					}
					cur = f.text
				}
				out, ok := macros.Reapply(cur, x.old, x.repl, n)
				if !ok {
					res.Conflicts = append(res.Conflicts, varConflict{x.name, place, "the text changed since the value was applied: edit it by hand"})
					continue
				}
				newField[k] = out
			} else {
				cur, okt := textOf(place)
				if !okt {
					res.Conflicts = append(res.Conflicts, varConflict{x.name, place, "the file is gone"})
					continue
				}
				esc := macros.EscaperFor(place)
				old, repl := x.old, x.repl
				if esc != nil {
					old, repl = esc(old), esc(repl)
				}
				out, ok := macros.Reapply(cur, old, repl, n)
				if !ok {
					res.Conflicts = append(res.Conflicts, varConflict{x.name, place, "the text changed since the value was applied: edit it by hand"})
					continue
				}
				newText[place] = out
			}
			if movedPlaces[x.name] == nil {
				movedPlaces[x.name] = map[string]bool{}
			}
			movedPlaces[x.name][place] = true
			res.Reapplied += n
		}
	}

	// Records first (the site may refuse one); only saved records count as applied.
	var siteErr error
	savedRecord := map[string]bool{}
	byEntry := map[string]map[string]any{}
	var ids []string
	for k, text := range newField {
		patch, ok := byEntry[k.id]
		if !ok {
			patch = map[string]any{}
			if v := fieldByKey[k].version; v > 0 {
				patch["version"] = int64(v)
			}
			byEntry[k.id] = patch
			ids = append(ids, k.id)
		}
		if key, ok := strings.CutPrefix(k.field, "metadata."); ok {
			md, _ := patch["metadata"].(map[string]any)
			if md == nil {
				md = map[string]any{}
				patch["metadata"] = md
			}
			md[key] = map[string]any{"value": text}
		} else {
			patch[k.field] = text
		}
	}
	sort.Strings(ids)
	for _, id := range ids {
		if err := h.siteJSON(ctx, p, http.MethodPut, "/api/v1/entries/"+id, byEntry[id], nil); err != nil {
			siteErr = fmt.Errorf("record %s: %v", id, err)
			break
		}
		savedRecord[id] = true
		res.Records = append(res.Records, id)
	}
	recordOK := func(place string) bool {
		rest, ok := strings.CutPrefix(place, dbPlacePrefix)
		if !ok {
			return true
		}
		id, _, _ := strings.Cut(rest, "/")
		return savedRecord[id] || !touched(byEntry, id)
	}

	// Files.
	var paths []string
	for rel := range newText {
		paths = append(paths, rel)
	}
	sort.Strings(paths)
	for _, rel := range paths {
		abs := filepath.Join(p.Path, filepath.FromSlash(rel))
		fi, err := os.Lstat(abs)
		if err != nil || !fi.Mode().IsRegular() {
			continue
		}
		if err := os.WriteFile(abs, []byte(newText[rel]), fi.Mode().Perm()); err != nil {
			return res, http.StatusInternalServerError, err
		}
		res.Files = append(res.Files, rel)
	}

	// The record of what stands where.
	var appliedNames []string
	for name, value := range values {
		old, had := doc.Applied[name]
		places := map[string]int{}
		if had && old.Value == value {
			for k, n := range old.Places {
				places[k] = n
			}
		} else if had {
			for k, n := range old.Places {
				if movedPlaces[name][k] && recordOK(k) {
					places[k] = n
				}
			}
		}
		for k, n := range inserted[name] {
			if recordOK(k) {
				places[k] += n
			}
		}
		if had && old.Value == value && sameCounts(places, old.Places) {
			continue
		}
		if len(places) == 0 {
			if had {
				delete(doc.Applied, name)
				appliedNames = append(appliedNames, name)
			}
			continue
		}
		doc.Applied[name] = macros.Applied{Value: value, At: now, Places: places}
		appliedNames = append(appliedNames, name)
	}
	sort.Strings(appliedNames)
	if len(res.Files) == 0 && len(res.Records) == 0 && len(appliedNames) == 0 {
		return res, 0, siteErr
	}
	if err := h.writeVarsDoc(p, doc); err != nil {
		return res, http.StatusInternalServerError, err
	}
	msg := fmt.Sprintf("Site variables: apply %s (%d files, %d records)", strings.Join(limitNames(appliedNames, 8), ", "), len(res.Files), len(res.Records))
	sha, err := commitPaths(ctx, p.Path, msg, append(append([]string{}, res.Files...), macros.FileName))
	if err != nil {
		h.opts.Log("variables " + p.ID + ": could not commit: " + err.Error())
	}
	res.Commit = sha
	if siteErr != nil {
		return res, http.StatusBadGateway, siteErr
	}
	return res, 0, nil
}

func touched(byEntry map[string]map[string]any, id string) bool { _, ok := byEntry[id]; return ok }

func limitNames(names []string, n int) []string {
	if len(names) <= n {
		return names
	}
	return append(append([]string{}, names[:n]...), fmt.Sprintf("and %d more", len(names)-n))
}

// macrosLeft lists the macro names left in the project's files and, with db, in a managed site's records (the
// publish gate). A managed site whose records cannot be read is an error: the gate does not guess.
func (h *Host) macrosLeft(ctx context.Context, p store.Project, db bool) ([]string, error) {
	st, err := h.loadVars(ctx, p, db)
	if err != nil {
		return nil, err
	}
	if db && st.managed && !st.dbRead {
		return nil, errors.New(st.dbErr)
	}
	seen := map[string]bool{}
	var names []string
	for _, pl := range st.places() {
		if pl.Occ.Escaped || seen[pl.Occ.Name] {
			continue
		}
		seen[pl.Occ.Name] = true
		names = append(names, pl.Occ.Name)
	}
	sort.Strings(names)
	return names, nil
}

// macrosGate answers why Publish must wait for the site variables, or "".
func macrosGate(names []string) string {
	if len(names) == 0 {
		return ""
	}
	return fmt.Sprintf("Fill the site variables first (Project settings > Site variables, then Apply): %d left: %s.",
		len(names), strings.Join(limitNames(names, 12), ", "))
}
