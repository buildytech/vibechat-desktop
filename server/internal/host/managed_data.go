package host

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/buildytech/vibechat-desktop/server/internal/buildstate"
	"github.com/buildytech/vibechat-desktop/server/internal/managed"
	"github.com/buildytech/vibechat-desktop/server/internal/store"
)

// Managed data (phase 7, ADR 0017): dumps of a managed project's database and images, kept in the project's
// .vibechat/pg-backups (out of git, hidden from the agent), the newest 5. Restore and reset take a dump of what
// they replace first, so both can be undone; reset empties the content and runs the starter's db:seed with the demo
// data on. These replace the SQLite preview-data reset for a managed project.

const (
	pgBackupsDir   = previewReportDir + "/pg-backups"
	pgBackupFile   = "dump.tar.gz"
	pgManifestFile = "manifest.json"
	pgBackupsKeep  = 5
	pgImportMax    = 1 << 30
	// siteMediaDir is where the Go starter keeps uploaded images (APP_DATA_DIR/media, storage/app by default).
	siteMediaDir = "storage/app/media"
)

var pgBackupIDRe = regexp.MustCompile(`^pg-[0-9]{8}-[0-9]{6}(-[0-9]+)?-[a-z-]{1,20}$`)

func (h *Host) registerManagedData() {
	h.router.Handle("GET /projects/:id/managed/backups", h.listPgBackups)
	h.router.Handle("POST /projects/:id/managed/backups", h.createPgBackup)
	h.router.Handle("POST /projects/:id/managed/backups/import", h.importPgBackup)
	h.router.Handle("GET /projects/:id/managed/backups/:backup/file", h.downloadPgBackup)
	h.router.Handle("POST /projects/:id/managed/backups/:backup/restore", h.restorePgBackup)
	h.router.Handle("POST /projects/:id/managed/reset", h.resetManagedData)
}

type pgBackup struct {
	ID       string               `json:"id"`
	Bytes    int64                `json:"bytes"`
	Manifest managed.DumpManifest `json:"-"`
}

func (b pgBackup) json() map[string]any {
	return map[string]any{"id": b.ID, "bytes": b.Bytes, "reason": b.Manifest.Reason, "createdAt": b.Manifest.CreatedAt,
		"rows": b.Manifest.Rows(), "tables": len(b.Manifest.Tables), "media": b.Manifest.Media, "migrations": b.Manifest.Migrations,
		"lastMigration": b.Manifest.LastMigration}
}

func pgBackups(root *os.Root) []pgBackup {
	entries, err := fs.ReadDir(root.FS(), pgBackupsDir)
	if err != nil {
		return nil
	}
	var out []pgBackup
	for _, e := range entries {
		if !e.IsDir() || !pgBackupIDRe.MatchString(e.Name()) {
			continue
		}
		dir := pgBackupsDir + "/" + e.Name()
		raw, err := root.ReadFile(dir + "/" + pgManifestFile)
		if err != nil {
			continue
		}
		var m managed.DumpManifest
		if json.Unmarshal(raw, &m) != nil {
			continue
		}
		st, err := root.Stat(dir + "/" + pgBackupFile)
		if err != nil {
			continue
		}
		out = append(out, pgBackup{ID: e.Name(), Bytes: st.Size(), Manifest: m})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	return out
}

func prunePgBackups(root *os.Root) {
	list := pgBackups(root)
	for i := pgBackupsKeep; i < len(list); i++ {
		_ = root.RemoveAll(pgBackupsDir + "/" + list[i].ID)
	}
}

// newPgBackupDir makes an empty backup folder named by time and reason.
func newPgBackupDir(root *os.Root, reason string) (string, error) {
	if err := root.MkdirAll(pgBackupsDir, 0o700); err != nil {
		return "", err
	}
	stamp := time.Now().UTC().Format("20060102-150405")
	for i := 0; i < 100; i++ {
		id := "pg-" + stamp + "-" + reason
		if i > 0 {
			id = fmt.Sprintf("pg-%s-%d-%s", stamp, i, reason)
		}
		if err := root.Mkdir(pgBackupsDir+"/"+id, 0o700); err == nil {
			return id, nil
		} else if !errors.Is(err, fs.ErrExist) {
			return "", err
		}
	}
	return "", errors.New("could not name a backup")
}

// mediaRoot opens the site's image folder (made when create is set); nil without one.
func mediaRoot(root *os.Root, create bool) *os.Root {
	if create {
		_ = root.MkdirAll(siteMediaDir, 0o755)
	}
	r, err := root.OpenRoot(siteMediaDir)
	if err != nil {
		return nil
	}
	return r
}

// dumpManaged writes a new backup of the project's database and images.
func (h *Host) dumpManaged(ctx context.Context, p store.Project, root *os.Root, reason string) (pgBackup, error) {
	dsn, err := h.opts.Managed.Secrets.Get(p.ID)
	if err != nil || dsn == "" {
		return pgBackup{}, errors.New("the project's database URL is missing on this server")
	}
	id, err := newPgBackupDir(root, reason)
	if err != nil {
		return pgBackup{}, err
	}
	dir := pgBackupsDir + "/" + id
	fail := func(err error) (pgBackup, error) {
		_ = root.RemoveAll(dir)
		return pgBackup{}, err
	}
	f, err := root.OpenFile(dir+"/"+pgBackupFile, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return fail(err)
	}
	media := mediaRoot(root, false)
	if media != nil {
		defer media.Close()
	}
	m, derr := managed.Dump(ctx, dsn, media, reason, f)
	cerr := f.Close()
	if derr != nil {
		return fail(derr)
	}
	if cerr != nil {
		return fail(cerr)
	}
	raw, _ := json.MarshalIndent(m, "", " ")
	if err := root.WriteFile(dir+"/"+pgManifestFile, raw, 0o600); err != nil {
		return fail(err)
	}
	st, _ := root.Stat(dir + "/" + pgBackupFile)
	b := pgBackup{ID: id, Manifest: m}
	if st != nil {
		b.Bytes = st.Size()
	}
	_ = excludeFromGit(p.Path, "/"+previewReportDir+"/")
	return b, nil
}

// managedDataProject answers the project, its root and a held fs lock for a data action; on false the answer is written.
func (h *Host) managedDataProject(w http.ResponseWriter, prm Params, change bool) (store.Project, *os.Root, func(), bool) {
	p, ok := h.managedProjectOn(w, prm)
	if !ok {
		return p, nil, nil, false
	}
	if change {
		if h.agentWorking(p.ID) {
			WriteError(w, http.StatusConflict, "The agent is working in this project. Try again when it has finished.")
			return p, nil, nil, false
		}
		if h.managedBusy(p.ID) {
			WriteError(w, http.StatusConflict, "Managed mode is changing for this project. Try again when it has finished.")
			return p, nil, nil, false
		}
	}
	mu := h.fsLock(p.ID)
	if !mu.TryLock() {
		WriteError(w, http.StatusConflict, "Another change to this project is running. Try again in a moment.")
		return p, nil, nil, false
	}
	root, err := os.OpenRoot(p.Path)
	if err != nil {
		mu.Unlock()
		WriteError(w, http.StatusInternalServerError, "Could not open the project")
		return p, nil, nil, false
	}
	return p, root, func() { root.Close(); mu.Unlock() }, true
}

func (h *Host) listPgBackups(w http.ResponseWriter, _ *http.Request, prm Params) {
	_, root, done, ok := h.managedDataProject(w, prm, false)
	if !ok {
		return
	}
	defer done()
	list := []any{}
	for _, b := range pgBackups(root) {
		list = append(list, b.json())
	}
	WriteJSON(w, http.StatusOK, map[string]any{"keep": pgBackupsKeep, "backups": list})
}

func (h *Host) createPgBackup(w http.ResponseWriter, r *http.Request, prm Params) {
	p, root, done, ok := h.managedDataProject(w, prm, false)
	if !ok {
		return
	}
	defer done()
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Minute)
	defer cancel()
	b, err := h.dumpManaged(ctx, p, root, "manual")
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "The dump failed: "+redactManaged(err.Error()))
		return
	}
	prunePgBackups(root)
	WriteJSON(w, http.StatusCreated, b.json())
}

func (h *Host) findPgBackup(w http.ResponseWriter, root *os.Root, id string) (pgBackup, bool) {
	if !pgBackupIDRe.MatchString(id) {
		WriteError(w, http.StatusBadRequest, "Invalid backup id")
		return pgBackup{}, false
	}
	for _, b := range pgBackups(root) {
		if b.ID == id {
			return b, true
		}
	}
	WriteError(w, http.StatusNotFound, "There is no such backup")
	return pgBackup{}, false
}

func (h *Host) downloadPgBackup(w http.ResponseWriter, _ *http.Request, prm Params) {
	p, root, done, ok := h.managedDataProject(w, prm, false)
	if !ok {
		return
	}
	defer done()
	b, ok := h.findPgBackup(w, root, prm["backup"])
	if !ok {
		return
	}
	f, err := root.Open(pgBackupsDir + "/" + b.ID + "/" + pgBackupFile)
	if err != nil {
		WriteError(w, http.StatusNotFound, "There is no such backup")
		return
	}
	defer f.Close()
	name := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return '-'
	}, p.Name)
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s-%s.tar.gz"`, name, b.ID))
	w.Header().Set("Content-Length", fmt.Sprint(b.Bytes))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = io.Copy(w, f)
}

// importPgBackup keeps an uploaded dump (checked: a dump of this kind, within the limits) as a backup to restore.
func (h *Host) importPgBackup(w http.ResponseWriter, r *http.Request, prm Params) {
	p, root, done, ok := h.managedDataProject(w, prm, false)
	if !ok {
		return
	}
	defer done()
	raw, err := io.ReadAll(io.LimitReader(r.Body, pgImportMax+1))
	if err != nil {
		WriteError(w, http.StatusBadRequest, "Could not read the upload")
		return
	}
	if len(raw) > pgImportMax {
		WriteError(w, http.StatusRequestEntityTooLarge, "The dump is larger than 1 GB")
		return
	}
	m, _, _, err := managed.ReadDump(bytes.NewReader(raw))
	if err != nil {
		WriteError(w, http.StatusUnprocessableEntity, "Not a dump of a managed site: "+err.Error())
		return
	}
	id, err := newPgBackupDir(root, "import")
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "Could not keep the dump")
		return
	}
	dir := pgBackupsDir + "/" + id
	m.Reason = "import"
	man, _ := json.MarshalIndent(m, "", " ")
	if err := root.WriteFile(dir+"/"+pgBackupFile, raw, 0o600); err != nil || root.WriteFile(dir+"/"+pgManifestFile, man, 0o600) != nil {
		_ = root.RemoveAll(dir)
		WriteError(w, http.StatusInternalServerError, "Could not keep the dump")
		return
	}
	_ = excludeFromGit(p.Path, "/"+previewReportDir+"/")
	prunePgBackups(root)
	WriteJSON(w, http.StatusCreated, pgBackup{ID: id, Bytes: int64(len(raw)), Manifest: m}.json())
}

// restorePgBackup: the preview stops, what is there now is dumped ("before-restore"), the chosen dump replaces it,
// the preview starts again.
func (h *Host) restorePgBackup(w http.ResponseWriter, r *http.Request, prm Params) {
	p, root, done, ok := h.managedDataProject(w, prm, true)
	if !ok {
		return
	}
	defer done()
	from, ok := h.findPgBackup(w, root, prm["backup"])
	if !ok {
		return
	}
	h.managedDataChange(w, r, p, root, "restore", func(ctx context.Context, dsn string) (map[string]any, error) {
		f, err := root.Open(pgBackupsDir + "/" + from.ID + "/" + pgBackupFile)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		media := mediaRoot(root, true)
		if media != nil {
			defer media.Close()
		}
		m, err := managed.Restore(ctx, dsn, f, media)
		if err != nil {
			return nil, err
		}
		return map[string]any{"restoredFrom": from.ID, "rows": m.Rows()}, nil
	})
}

// resetManagedData: dumped ("reset"), the content emptied (the schema version, the site's tokens and admins stay),
// the starter's db:seed fills the demo data again, the preview starts again.
func (h *Host) resetManagedData(w http.ResponseWriter, r *http.Request, prm Params) {
	p, root, done, ok := h.managedDataProject(w, prm, true)
	if !ok {
		return
	}
	defer done()
	h.managedDataChange(w, r, p, root, "reset", func(ctx context.Context, dsn string) (map[string]any, error) {
		removed, err := managed.Wipe(ctx, dsn)
		if err != nil {
			return nil, err
		}
		if _, err := h.siteCommandEnv(ctx, p, []string{"SEED_DEMO=true"}, false, "db:seed", "--force"); err != nil {
			return map[string]any{"removed": removed}, fmt.Errorf("the content was emptied but db:seed failed (restore the reset backup to undo): %v", err)
		}
		return map[string]any{"removed": removed}, nil
	})
}

// managedDataChange runs a restore or a reset between a safety dump and a preview restart.
func (h *Host) managedDataChange(w http.ResponseWriter, r *http.Request, p store.Project, root *os.Root, action string,
	change func(ctx context.Context, dsn string) (map[string]any, error)) {
	tpl, ok := h.template(p.TemplateID)
	if !ok {
		WriteError(w, http.StatusConflict, "The project's template is not part of this build")
		return
	}
	dsn, err := h.opts.Managed.Secrets.Get(p.ID)
	if err != nil || dsn == "" {
		WriteError(w, http.StatusConflict, "The project's database URL is missing on this server")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Minute)
	defer cancel()
	reason := "before-restore"
	if action == "reset" {
		reason = "reset"
	}
	safety, err := h.dumpManaged(ctx, p, root, reason)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "Nothing was changed: the dump before the "+action+" failed: "+redactManaged(err.Error()))
		return
	}
	if h.opts.Preview != nil {
		h.opts.Preview.Stop(p.ID)
	}
	out, cerr := change(ctx, dsn)
	prunePgBackups(root)
	if out == nil {
		out = map[string]any{}
	}
	out["ok"], out["action"], out["backup"] = cerr == nil, action, safety.json()
	if h.opts.Preview != nil {
		st, rerr := h.restartPreview(p, tpl)
		out["restarted"] = rerr == nil
		if rerr != nil {
			out["restartError"] = redact(rerr.Error())
		} else {
			out["status"], out["previewUrl"] = st.Status, st.URL
		}
	}
	if cerr != nil {
		buildstate.Note(p.Path, "managed data "+action+" failed: "+redactManaged(cerr.Error())+"; backup "+safety.ID)
		WriteError(w, http.StatusInternalServerError, "The "+action+" failed: "+redactManaged(cerr.Error())+". Backup "+safety.ID+" holds what was there.")
		return
	}
	buildstate.Note(p.Path, "managed data "+action+"; backup "+safety.ID)
	WriteJSON(w, http.StatusOK, out)
}
