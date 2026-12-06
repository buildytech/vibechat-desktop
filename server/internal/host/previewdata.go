package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/buildytech/vibechat-desktop/server/internal/buildstate"
	"github.com/buildytech/vibechat-desktop/server/internal/store"
	"github.com/buildytech/vibechat-desktop/server/internal/templates"
)

// Preview data (ADR 0012). A starter keeps the data of its preview in a database next to the project, out of git
// (PocketBase's pb_data for the templ starter, SQLite in storage/app for the Rust starter and for a Go project with
// main.go at the root), and fills it from its seeds only when its tables
// are empty. So after the first run the seeds never run again: the agent that edits a seed sees nothing change, and
// ends by writing the demo content into templates. The host can reset the data: back it up, wipe it, restart the
// preview so the starter migrates and seeds again. Everything goes through os.Root on the project folder (a link
// planted in it never leads out), refused while an agent run or an import is active.

// dataBackupsKeep is how many backups stay under .vibechat/backups (the newest).
const dataBackupsKeep = 5

const (
	dataBackupsDir  = previewReportDir + "/backups"
	dataBackupFile  = "manifest.json"
	dataLastFile    = "last.json"
	dataMaxFiles    = 20000
	dataMaxBytes    = 512 << 20
	dataBackupReset = "reset"
	dataBackupSafe  = "before-restore"
)

// previewDataSpec says where a template's preview database is and where its seed data comes from.
type previewDataSpec struct {
	// Kind: pocketbase | sqlite.
	Kind string
	// Dir is a data folder (wiped as a whole, minus Skip); Files are single files (the SQLite file and its side files).
	Dir   string
	Files []string
	// Skip are names directly inside Dir that are neither backed up nor wiped (PocketBase's own backups).
	Skip []string
	// Seed says where the seed data lives and when it runs (shown to the person and to the agent).
	Seed string
}

// previewDataSpecFor answers the spec of a template's runner, nil for a template without a preview database (Vite
// projects, the empty one).
func previewDataSpecFor(tpl templates.Profile) *previewDataSpec {
	switch {
	case tpl.Runner == "go-templ" && tpl.ID == "go":
		// fastygo/laravel-starter (and the same layout): SQLite in storage/app, seeded on boot.
		return sqlitePreviewData("database/seeders (Go): the site runs `migrate --force` and `db:seed --force` before it serves, and a seed fills a table only while it is empty")
	case tpl.Runner == "go-templ":
		return &previewDataSpec{Kind: "pocketbase", Dir: ".vibechat/pb_data", Skip: []string{"backups"},
			Seed: "internal/seed (Go): `site dev` migrates and seeds a collection only while it is empty"}
	case tpl.Runner == "cargo":
		return sqlitePreviewData("database/seeders and the preset's seed() in src/presets (Rust): the site runs `migrate --force` and `db:seed --force` before it serves, and a seed fills a table only while it is empty")
	}
	return nil
}

// sqlitePreviewData is the SQLite files of a Laravel-style starter (Rust or Go), under storage/app.
func sqlitePreviewData(seed string) *previewDataSpec {
	return &previewDataSpec{Kind: "sqlite",
		Files: []string{"storage/app/database.sqlite", "storage/app/database.sqlite-wal", "storage/app/database.sqlite-shm", "storage/app/database.sqlite-journal"},
		Seed:  seed}
}

// dataBackup is manifest.json of a backup folder (.vibechat/backups/<id>/).
type dataBackup struct {
	ID        string   `json:"id"`
	CreatedAt string   `json:"createdAt"`
	Reason    string   `json:"reason"`
	Kind      string   `json:"kind"`
	Files     []string `json:"files"`
	Bytes     int64    `json:"bytes"`
}

// dataLast is last.json: the latest reset or restore, for the status and the agent's report.
type dataLast struct {
	Action       string `json:"action"`
	At           string `json:"at"`
	BackupID     string `json:"backupId,omitempty"`
	RestoredFrom string `json:"restoredFrom,omitempty"`
}

var dataIDRe = regexp.MustCompile(`^\d{8}-\d{6}-\d{3}$`)

func (b dataBackup) json() map[string]any {
	return map[string]any{"id": b.ID, "createdAt": b.CreatedAt, "reason": b.Reason, "files": len(b.Files), "bytes": b.Bytes}
}

// ownedFile reports whether rel (slash form, from a manifest) is data of spec: a listed file, or inside Dir.
func (s *previewDataSpec) ownedFile(rel string) bool {
	if rel == "" || path.Clean(rel) != rel || strings.HasPrefix(rel, "/") || strings.Contains(rel, `\`) || rel == ".." || strings.HasPrefix(rel, "../") {
		return false
	}
	for _, f := range s.Files {
		if f == rel {
			return true
		}
	}
	if s.Dir != "" && strings.HasPrefix(rel, s.Dir+"/") {
		for _, skip := range s.Skip {
			if strings.HasPrefix(rel, s.Dir+"/"+skip+"/") || rel == s.Dir+"/"+skip {
				return false
			}
		}
		return true
	}
	return false
}

// collect lists the regular files of the data (links and special files are not data) and their total size.
func (s *previewDataSpec) collect(root *os.Root) (files []string, size int64, err error) {
	add := func(rel string, info fs.FileInfo) error {
		if len(files) >= dataMaxFiles || size+info.Size() > dataMaxBytes {
			return fmt.Errorf("the preview data is too large to back up (over %d files or %d MiB)", dataMaxFiles, dataMaxBytes>>20)
		}
		files = append(files, rel)
		size += info.Size()
		return nil
	}
	for _, f := range s.Files {
		if info, e := root.Lstat(f); e == nil && info.Mode().IsRegular() {
			if err := add(f, info); err != nil {
				return nil, 0, err
			}
		}
	}
	if s.Dir != "" {
		if info, e := root.Lstat(s.Dir); e == nil && info.IsDir() {
			err = fs.WalkDir(root.FS(), s.Dir, func(p string, d fs.DirEntry, werr error) error {
				if werr != nil {
					return nil
				}
				if d.IsDir() && path.Dir(p) == s.Dir && contains(s.Skip, d.Name()) {
					return fs.SkipDir
				}
				if !d.Type().IsRegular() {
					return nil
				}
				info, ierr := d.Info()
				if ierr != nil {
					return nil
				}
				return add(p, info)
			})
			if err != nil {
				return nil, 0, err
			}
		}
	}
	sort.Strings(files)
	return files, size, nil
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

func copyInto(root *os.Root, from, to string) error {
	src, err := root.Open(from)
	if err != nil {
		return err
	}
	defer src.Close()
	if err := root.MkdirAll(path.Dir(to), 0o700); err != nil {
		return err
	}
	dst, err := root.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, cerr := io.Copy(dst, src)
	return errors.Join(cerr, dst.Close())
}

// makeBackup copies the data into .vibechat/backups/<id>/data/<path>; nil when there is no data to back up. The manifest
// is written last: a folder without one is an unfinished backup and is never offered, never restored.
func (s *previewDataSpec) makeBackup(root *os.Root, reason string, now time.Time) (*dataBackup, error) {
	files, size, err := s.collect(root)
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, nil
	}
	if err := root.MkdirAll(dataBackupsDir, 0o700); err != nil {
		return nil, err
	}
	var id string
	for i := 0; ; i++ {
		id = now.Add(time.Duration(i) * time.Millisecond).UTC().Format("20060102-150405.000")
		id = strings.Replace(id, ".", "-", 1)
		if err := root.Mkdir(dataBackupsDir+"/"+id, 0o700); err == nil {
			break
		} else if !errors.Is(err, fs.ErrExist) || i > 50 {
			return nil, err
		}
	}
	dir := dataBackupsDir + "/" + id
	fail := func(err error) (*dataBackup, error) {
		_ = root.RemoveAll(dir)
		return nil, err
	}
	for _, f := range files {
		if err := copyInto(root, f, dir+"/data/"+f); err != nil {
			return fail(fmt.Errorf("could not back up %s: %v", f, err))
		}
	}
	b := &dataBackup{ID: id, CreatedAt: now.UTC().Format(time.RFC3339), Reason: reason, Kind: s.Kind, Files: files, Bytes: size}
	raw, _ := json.MarshalIndent(b, "", "  ")
	if err := root.WriteFile(dir+"/"+dataBackupFile, append(raw, '\n'), 0o600); err != nil {
		return fail(err)
	}
	return b, nil
}

// backups lists the finished backups, newest first.
func (s *previewDataSpec) backups(root *os.Root) []dataBackup {
	entries, err := fs.ReadDir(root.FS(), dataBackupsDir)
	if err != nil {
		return nil
	}
	var out []dataBackup
	for _, e := range entries {
		if !e.IsDir() || !dataIDRe.MatchString(e.Name()) {
			continue
		}
		raw, err := root.ReadFile(dataBackupsDir + "/" + e.Name() + "/" + dataBackupFile)
		if err != nil || len(raw) > 4<<20 {
			continue
		}
		var b dataBackup
		if json.Unmarshal(raw, &b) != nil || b.ID != e.Name() {
			continue
		}
		out = append(out, b)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	return out
}

// prune keeps the newest `keep` backups and removes the older ones and any unfinished folder.
func (s *previewDataSpec) prune(root *os.Root, keep int) {
	entries, err := fs.ReadDir(root.FS(), dataBackupsDir)
	if err != nil {
		return
	}
	done := map[string]bool{}
	for i, b := range s.backups(root) {
		done[b.ID] = i < keep
	}
	for _, e := range entries {
		if !e.IsDir() || !dataIDRe.MatchString(e.Name()) {
			continue
		}
		if keepIt, finished := done[e.Name()]; finished && keepIt {
			continue
		}
		_ = root.RemoveAll(dataBackupsDir + "/" + e.Name())
	}
}

// wipe removes the data: the files, and everything in the data folder except what Skip names. It answers how many
// files were removed.
func (s *previewDataSpec) wipe(root *os.Root) (int, error) {
	files, _, err := s.collect(root)
	if err != nil {
		// Too big to back up is still wipeable; the caller refuses before it gets here.
		files = nil
	}
	n := len(files)
	for _, f := range s.Files {
		if err := root.Remove(f); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return n, err
		}
	}
	if s.Dir == "" {
		return n, nil
	}
	info, err := root.Lstat(s.Dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return n, nil
	case err != nil:
		return n, err
	case !info.IsDir():
		return n, root.Remove(s.Dir) // a link or a file where the folder should be
	}
	entries, err := fs.ReadDir(root.FS(), s.Dir)
	if err != nil {
		return n, err
	}
	for _, e := range entries {
		if contains(s.Skip, e.Name()) {
			continue
		}
		if err := root.RemoveAll(s.Dir + "/" + e.Name()); err != nil {
			return n, err
		}
	}
	return n, nil
}

// verify checks a backup before anything is removed: every file the manifest lists is data of the template and is
// there as a regular file, so a restore cannot stop halfway on a missing one.
func (s *previewDataSpec) verify(root *os.Root, b dataBackup) error {
	for _, f := range b.Files {
		if !s.ownedFile(f) {
			return fmt.Errorf("the backup %s lists %q, which is not preview data", b.ID, f)
		}
		info, err := root.Lstat(dataBackupsDir + "/" + b.ID + "/data/" + f)
		if err != nil || !info.Mode().IsRegular() {
			return fmt.Errorf("the backup %s is incomplete: %s is missing", b.ID, f)
		}
	}
	return nil
}

// restore copies a backup's files back to their places. A manifest that names a path outside the data is refused.
func (s *previewDataSpec) restore(root *os.Root, b dataBackup) error {
	for _, f := range b.Files {
		if !s.ownedFile(f) {
			return fmt.Errorf("the backup %s lists %q, which is not preview data", b.ID, f)
		}
	}
	for _, f := range b.Files {
		if err := copyInto(root, dataBackupsDir+"/"+b.ID+"/data/"+f, f); err != nil {
			return fmt.Errorf("could not restore %s: %v", f, err)
		}
	}
	return nil
}

func readLast(root *os.Root) *dataLast {
	raw, err := root.ReadFile(dataBackupsDir + "/" + dataLastFile)
	if err != nil || len(raw) > 64<<10 {
		return nil
	}
	var l dataLast
	if json.Unmarshal(raw, &l) != nil || l.Action == "" {
		return nil
	}
	return &l
}

func (h *Host) registerPreviewData() {
	h.router.Handle("GET /projects/:id/preview-data", h.previewData)
	h.router.Handle("POST /projects/:id/preview-data/reset", h.previewDataReset)
	h.router.Handle("POST /projects/:id/preview-data/restore", h.previewDataRestore)
}

// dataSpec is the project's preview data spec, nil when its template has no database or no preview.
func (h *Host) dataSpec(p store.Project) *previewDataSpec {
	tpl, ok := h.template(p.TemplateID)
	if !ok || h.opts.Preview == nil || len(tpl.Dev) == 0 {
		return nil
	}
	// A managed project's data is its PostgreSQL database: the SQLite reset does not apply (ADR 0017).
	if h.opts.Managed != nil && (h.managedRecord(p.ID).State != store.ManagedOff && h.managedRecord(p.ID).State != store.ManagedFailed || h.managedBusy(p.ID)) {
		return nil
	}
	return previewDataSpecFor(tpl)
}

// dataSummary is the `data` object of GET /projects/:id/status: enough for the Studio to show the action; nil for a
// project without a preview database.
func (h *Host) dataSummary(p store.Project) map[string]any {
	spec := h.dataSpec(p)
	if spec == nil {
		return nil
	}
	out := map[string]any{"supported": true, "kind": spec.Kind}
	if root, err := os.OpenRoot(p.Path); err == nil {
		defer root.Close()
		out["backups"] = len(spec.backups(root))
		if l := readLast(root); l != nil {
			out["last"] = l
		}
	}
	return out
}

// previewData answers whether the project has a preview database, where its seed data comes from and which backups exist.
func (h *Host) previewData(w http.ResponseWriter, _ *http.Request, prm Params) {
	p, ok := h.project(w, prm["id"])
	if !ok {
		return
	}
	spec := h.dataSpec(p)
	if spec == nil {
		WriteJSON(w, http.StatusOK, map[string]any{"supported": false})
		return
	}
	out := map[string]any{"supported": true, "kind": spec.Kind, "seed": spec.Seed, "keep": dataBackupsKeep, "backups": []any{}}
	root, err := os.OpenRoot(p.Path)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "Could not open the project")
		return
	}
	defer root.Close()
	files, size, cerr := spec.collect(root)
	out["hasData"] = len(files) > 0
	out["bytes"] = size
	if cerr != nil {
		out["tooLarge"] = true
	}
	list := []any{}
	for _, b := range spec.backups(root) {
		list = append(list, b.json())
	}
	out["backups"] = list
	if l := readLast(root); l != nil {
		out["last"] = l
	}
	WriteJSON(w, http.StatusOK, out)
}

func (h *Host) previewDataReset(w http.ResponseWriter, r *http.Request, prm Params) {
	h.previewDataAction(w, r, prm, "reset")
}

func (h *Host) previewDataRestore(w http.ResponseWriter, r *http.Request, prm Params) {
	h.previewDataAction(w, r, prm, "restore")
}

// previewDataAction is reset and restore: the preview is stopped, the current data is backed up (a restore backs up
// what it replaces too, so it can be undone), the data is wiped, a restore copies the chosen backup back, and the
// preview starts again: the starter migrates and seeds on its start, and the build state shows the new start.
func (h *Host) previewDataAction(w http.ResponseWriter, r *http.Request, prm Params, action string) {
	p, ok := h.project(w, prm["id"])
	if !ok {
		return
	}
	var body struct {
		BackupID string `json:"backupId"`
	}
	if err := readJSON(r, 4<<10, &body); err != nil {
		WriteError(w, http.StatusBadRequest, "Invalid request")
		return
	}
	tpl, ok := h.template(p.TemplateID)
	spec := h.dataSpec(p)
	if !ok || spec == nil {
		WriteError(w, http.StatusConflict, "This project has no preview database to reset")
		return
	}
	if h.noPreview(w, tpl.Tool) {
		return
	}
	if h.agentWorking(p.ID) {
		WriteError(w, http.StatusConflict, "The agent is working in this project. Try again when it has finished.")
		return
	}
	if h.progressFor(p.ID) != nil {
		WriteError(w, http.StatusConflict, "The project is being imported. Try again when it has finished.")
		return
	}
	mu := h.fsLock(p.ID)
	if !mu.TryLock() {
		WriteError(w, http.StatusConflict, "Another change to this project is running. Try again in a moment.")
		return
	}
	defer mu.Unlock()
	root, err := os.OpenRoot(p.Path)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "Could not open the project")
		return
	}
	defer root.Close()

	var from *dataBackup
	if action == "restore" {
		list := spec.backups(root)
		switch {
		case body.BackupID == "" && len(list) > 0:
			from = &list[0]
		case body.BackupID != "":
			for i := range list {
				if list[i].ID == body.BackupID {
					from = &list[i]
				}
			}
		}
		if from == nil {
			WriteError(w, http.StatusNotFound, "There is no such backup of the preview data")
			return
		}
		if err := spec.verify(root, *from); err != nil {
			WriteError(w, http.StatusConflict, err.Error()+". Nothing was changed.")
			return
		}
	}
	// The toolchain and dependencies are ready before anything is removed, so the restart is quick and cannot fail on them.
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
	defer cancel()
	if err := h.waitSetup(ctx, p); err != nil {
		WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if _, _, err := spec.collect(root); err != nil {
		WriteError(w, http.StatusRequestEntityTooLarge, err.Error()+". Nothing was changed.")
		return
	}

	h.opts.Preview.Stop(p.ID)
	now := time.Now()
	reason := dataBackupReset
	if action == "restore" {
		reason = dataBackupSafe
	}
	backup, steps := spec.makeBackup(root, reason, now)
	if steps != nil {
		// Nothing was removed: the preview comes back as it was.
		_, _ = h.restartPreview(p, tpl)
		WriteError(w, http.StatusInternalServerError, "Nothing was changed: "+redact(steps.Error()))
		return
	}
	removed, werr := spec.wipe(root)
	if werr == nil && from != nil {
		werr = spec.restore(root, *from)
	}
	last := dataLast{Action: action, At: now.UTC().Format(time.RFC3339)}
	if backup != nil {
		last.BackupID = backup.ID
	}
	note := "preview data reset: the data was wiped, the site migrates and seeds on its start"
	if action == "restore" {
		last.RestoredFrom = from.ID
		note = "preview data restored from backup " + from.ID
	}
	if backup != nil {
		note += "; backup " + backup.ID
	}
	if werr == nil {
		if raw, err := json.Marshal(last); err == nil {
			_ = root.MkdirAll(dataBackupsDir, 0o700)
			_ = root.WriteFile(dataBackupsDir+"/"+dataLastFile, raw, 0o600)
		}
		buildstate.Note(p.Path, note)
	} else {
		buildstate.Note(p.Path, "preview data "+action+" failed: "+werr.Error())
	}
	spec.prune(root, dataBackupsKeep)

	st, rerr := h.restartPreview(p, tpl)
	if werr != nil {
		h.opts.Log("preview data: " + werr.Error())
		WriteError(w, http.StatusInternalServerError, "The preview data could not be changed completely ("+action+"): "+redact(werr.Error())+". A backup is kept; the preview was restarted.")
		return
	}
	out := map[string]any{"ok": true, "action": action, "removed": removed, "restarted": rerr == nil, "publicOrigin": tpl.PublicOrigin}
	if backup != nil {
		out["backup"] = backup.json()
	} else {
		out["backup"] = nil
	}
	if from != nil {
		out["restoredFrom"] = from.ID
	}
	if rerr != nil {
		out["restartError"] = redact(rerr.Error())
	} else {
		out["status"], out["previewUrl"] = st.Status, st.URL
		if b := h.opts.Preview.Status(p.ID).Build; b != nil {
			out["build"] = buildJSON(b, tpl.PublicOrigin)
		}
	}
	WriteJSON(w, http.StatusOK, out)
}

// restartPreview starts the preview again the way POST /projects/:id/ensure does.
func (h *Host) restartPreview(p store.Project, tpl templates.Profile) (PreviewStatus, error) {
	if err := excludeFromGit(p.Path, "/"+previewReportDir+"/"); err != nil {
		h.opts.Log("preview: " + err.Error())
	}
	tpl, err := h.managedProfile(p, tpl)
	if err != nil {
		return PreviewStatus{}, err
	}
	return h.opts.Preview.Ensure(p.ID, p.Path, tpl)
}

// dataNoteFor is the note for p, "" when its template has no preview database: the agent cannot see or reset
// that database, so it must change the seed source of this layout, and the person resets the data from the Studio.
func (h *Host) dataNoteFor(p store.Project) string {
	spec := h.dataSpec(p)
	if spec == nil {
		return ""
	}
	return "[VibeChat host note] The preview has its own database (gitignored, outside your work folder) that the starter fills from its seeds " +
		"only while a table is empty, so a changed seed does not change a site that already ran. You cannot see or reset it. " +
		"Put demo content in the seed source (" + spec.Seed + "), " +
		"never hardcode it in templates or code to make the preview look right. After you change seeds, tell the person to use the database icon in the Studio's Preview " +
		"(\"Reset preview data\": it backs the data up, wipes it and restarts the preview so the seeds run again).\n\n"
}
