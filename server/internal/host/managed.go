package host

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/buildytech/vibechat-desktop/server/internal/buildstate"
	"github.com/buildytech/vibechat-desktop/server/internal/managed"
	"github.com/buildytech/vibechat-desktop/server/internal/store"
	"github.com/buildytech/vibechat-desktop/server/internal/templates"
)

// BuildY managed mode (ADR 0017), phase 1: a project on the Go Laravel starter can move from its SQLite file to its
// own PostgreSQL database on this server's cluster (database and role p_<id>), which turns on the starter's
// read-only contract API under /api/v1. The host drives the switch: it stops the preview, backs the SQLite file up
// (.vibechat/backups/managed-<stamp>/ with a manifest of row counts), provisions the database, runs the starter's
// `migrate --force` on it, copies every row but the sessions, checks the counts against the manifest and only then
// stores the project's URL in its secrets folder, marks the project managed and starts the preview with
// DB_CONNECTION, DATABASE_URL, BUILDY_MANAGED and BUILDY_LOCALE in the process environment. Any failure before that
// (or a server stopped halfway) drops the database and leaves the project on SQLite, untouched: the switch never
// writes the SQLite file. Rollback restores the backup and drops the database. No URL is ever in the project
// folder, git, the store, a Studio answer or a log.

// ManagedOptions turn managed mode on (vibechat-server with a cluster admin URL configured).
type ManagedOptions struct {
	// AdminURL answers the cluster admin URL ("" when it is not configured).
	AdminURL func() (string, error)
	// Secrets keeps the projects' own URLs.
	Secrets managed.Secrets
}

const (
	managedAddon = "internal/managed/managed.go"
	// The Rust starter (phase 8): its PostgreSQL driver is behind Cargo features, so a managed preview, build and
	// console command pass managedCargoFeatures (a build without them cannot open the database URL).
	managedRustAddon     = "crates/managed/src/lib.rs"
	managedCargoFeatures = "laravel-rust/database-postgres,fasty-admin/postgres"
	managedRustBin       = "target/debug/site"
	managedSQLite        = "storage/app/database.sqlite"
	managedBackupFile    = "database.sqlite"
	managedManifest      = "manifest.json"
	managedBin           = previewReportDir + "/bin/site"
	managedSmokeWait     = 5 * time.Minute
)

var (
	managedLocaleRe = regexp.MustCompile(`^[a-z]{2,3}(-[A-Za-z0-9]{2,8})*$`)
	managedBackupRe = regexp.MustCompile(`^managed-\d{8}-\d{6}-\d{3}$`)
)

// managedState is the host's in-memory side: the running switches and the cluster check cache.
type managedState struct {
	mu        sync.Mutex
	running   map[string]context.CancelFunc
	checkedAt time.Time
	check     managed.Info
	checkErr  error
	// Tests: hook runs before each step (an error fails the switch there); migrate replaces the starter's migrate;
	// smokeWait bounds the wait for the preview after the cut over.
	hook      func(projectID, step string) error
	migrate   func(ctx context.Context, p store.Project, tpl templates.Profile, dsn string) error
	smokeWait time.Duration
	// siteCmd replaces the site's console commands (tests).
	siteCmd func(ctx context.Context, p store.Project, args ...string) ([]byte, error)
	// tokenMu serializes issuing the Studio's site token (managed_content.go); siteClient answers the site's API
	// (tests replace it).
	tokenMu    sync.Mutex
	siteClient *http.Client
}

func (h *Host) registerManaged() {
	h.router.Handle("GET /projects/:id/managed", h.getManaged)
	h.router.Handle("POST /projects/:id/managed/switch", h.switchManaged)
	h.router.Handle("POST /projects/:id/managed/rollback", h.rollbackManaged)
	h.registerManagedTokens()
	h.registerManagedContent()
	h.registerManagedData()
	if h.opts.Managed != nil {
		go func() {
			h.recoverManaged()
			h.reviveAllManaged()
		}()
	}
}

func redactManaged(s string) string {
	return redact(s)
}

func (h *Host) adminURL() (string, error) {
	if h.opts.Managed == nil || h.opts.Managed.AdminURL == nil {
		return "", errors.New("managed mode is not configured on this server")
	}
	v, err := h.opts.Managed.AdminURL()
	if err != nil {
		return "", err
	}
	if v == "" {
		return "", errors.New("no PostgreSQL cluster is configured on this server (vibechat-server set-postgres-admin)")
	}
	return v, nil
}

// cluster checks the cluster (cached for 30 s).
func (h *Host) cluster(ctx context.Context) (managed.Info, error) {
	ms := &h.managed
	ms.mu.Lock()
	if time.Since(ms.checkedAt) < 30*time.Second {
		info, err := ms.check, ms.checkErr
		ms.mu.Unlock()
		return info, err
	}
	ms.mu.Unlock()
	admin, err := h.adminURL()
	var info managed.Info
	if err == nil {
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		info, err = managed.Check(cctx, admin)
		cancel()
	}
	ms.mu.Lock()
	ms.checkedAt, ms.check, ms.checkErr = time.Now(), info, err
	ms.mu.Unlock()
	return info, err
}

// managedRecord is the project's managed-mode record.
func (h *Host) managedRecord(projectID string) store.Managed { return h.opts.Store.Managed(projectID) }

// managedOn reports whether the project's site runs on its PostgreSQL database.
func (h *Host) managedOn(projectID string) bool {
	return h.opts.Managed != nil && h.managedRecord(projectID).State == store.ManagedOn
}

func (h *Host) managedBusy(projectID string) bool {
	h.managed.mu.Lock()
	defer h.managed.mu.Unlock()
	_, ok := h.managed.running[projectID]
	return ok
}

// rustManaged reports whether tpl runs the project with cargo (the Rust starter's managed mode needs Cargo features).
func rustManaged(tpl templates.Profile) bool { return tpl.Runner == "cargo" }

// starterSupported checks the project's code by its adapter, not by its name (a site built on a starter keeps the
// starter's managed-mode add-on under any name): the Go templ runner with the Laravel Go add-on
// (internal/managed, fastygo/laravel-starter and sites made from it) or the cargo runner with the Laravel Rust add-on
// (crates/managed, fastyrusty/starter and sites made from it).
func starterSupported(p store.Project, tpl templates.Profile) error {
	addon, repo := managedAddon, "fastygo/laravel-starter"
	switch {
	case tpl.ID == "go" && tpl.Runner == "go-templ":
	case rustManaged(tpl):
		addon, repo = managedRustAddon, "fastyrusty/starter"
	default:
		return errors.New("managed mode supports sites on the Laravel starters (fastygo/laravel-starter, fastyrusty/starter) only")
	}
	if _, err := os.Stat(filepath.Join(p.Path, filepath.FromSlash(addon))); err != nil {
		return errors.New("the project has no managed-mode add-on (" + addon + "): update it from " + repo)
	}
	return nil
}

// managedToolEnv is managedEnv plus what the project's runner needs on its database and for its mode (ADR 0024): the
// Cargo features of the Rust starter's PostgreSQL driver and of a headless build, or the Go build tags (cargo-dev and
// go-dev pass them to the build), and the site's mode settings (APP_PRESET, ADMIN_ENABLED).
func managedToolEnv(sb siteBuild, dsn, locale string) []string {
	return append(managedEnv(dsn, locale), sb.runnerEnv(true)...)
}

type managedCheck struct {
	ID      string `json:"id"`
	OK      bool   `json:"ok"`
	Message string `json:"message,omitempty"`
}

func (h *Host) managedAnswer(ctx context.Context, p store.Project) map[string]any {
	rec := h.managedRecord(p.ID)
	if h.managedBusy(p.ID) && rec.State != store.ManagedSwitching {
		rec.State = store.ManagedSwitching
	}
	out := map[string]any{"available": false, "state": rec.State, "defaults": map[string]any{"locale": "en"}, "apiPath": "/api/v1"}
	if h.opts.Managed == nil {
		out["checks"] = []managedCheck{{ID: "cluster", Message: "Managed mode needs vibechat-server with a PostgreSQL cluster"}}
		return out
	}
	checks := []managedCheck{}
	info, cerr := h.cluster(ctx)
	if cerr != nil {
		checks = append(checks, managedCheck{ID: "cluster", Message: redactManaged(cerr.Error())})
	} else {
		checks = append(checks, managedCheck{ID: "cluster", OK: true, Message: "PostgreSQL " + info.Version})
		out["available"] = true
		out["cluster"] = map[string]any{"version": info.Version}
	}
	tpl, ok := h.template(p.TemplateID)
	if !ok {
		checks = append(checks, managedCheck{ID: "starter", Message: "the project's template is not part of this build"})
	} else if err := starterSupported(p, tpl); err != nil {
		checks = append(checks, managedCheck{ID: "starter", Message: err.Error()})
	} else {
		checks = append(checks, managedCheck{ID: "starter", OK: true})
		if _, err := h.siteBuildFor(p, tpl); err != nil {
			checks = append(checks, managedCheck{ID: "mode", Message: err.Error()})
		}
	}
	for k, v := range siteModeAnswer(h.opts.Store.SiteMode(p.ID)) {
		out[k] = v
	}
	if rec.State != store.ManagedOn {
		if info, err := os.Lstat(filepath.Join(p.Path, filepath.FromSlash(managedSQLite))); err != nil || !info.Mode().IsRegular() {
			checks = append(checks, managedCheck{ID: "data", Message: "the project has no SQLite database yet: start the preview once"})
		} else {
			checks = append(checks, managedCheck{ID: "data", OK: true})
		}
	}
	idle := managedCheck{ID: "idle", OK: true}
	switch {
	case h.agentWorking(p.ID):
		idle = managedCheck{ID: "idle", Message: "the agent is working in this project"}
	case h.progressFor(p.ID) != nil:
		idle = managedCheck{ID: "idle", Message: "the project is being imported"}
	}
	checks = append(checks, idle)
	ready := true
	for _, c := range checks {
		ready = ready && c.OK
	}
	out["checks"] = checks
	out["canSwitch"] = ready && (rec.State == store.ManagedOff || rec.State == store.ManagedFailed)
	out["canRollback"] = rec.State == store.ManagedOn && rec.BackupID != "" && !h.agentWorking(p.ID)
	for k, v := range map[string]string{"locale": rec.Locale, "step": rec.Step, "error": rec.Error, "database": rec.Database,
		"backupId": rec.BackupID, "startedAt": rec.StartedAt, "switchedAt": rec.SwitchedAt} {
		if v != "" {
			out[k] = v
		}
	}
	if len(rec.Tables) > 0 {
		out["tables"], out["rows"] = rec.Tables, rec.Rows
	}
	if rec.State == store.ManagedOn && h.opts.Preview != nil {
		if st := h.opts.Preview.Status(p.ID); st.URL != "" {
			out["origin"] = st.URL
		}
	}
	return out
}

func (h *Host) getManaged(w http.ResponseWriter, r *http.Request, prm Params) {
	p, ok := h.project(w, prm["id"])
	if !ok {
		return
	}
	WriteJSON(w, http.StatusOK, h.managedAnswer(r.Context(), p))
}

// switchManaged starts the switch (202); GET /projects/:id/managed follows it.
func (h *Host) switchManaged(w http.ResponseWriter, r *http.Request, prm Params) {
	p, ok := h.project(w, prm["id"])
	if !ok {
		return
	}
	var body struct {
		Locale string `json:"locale"`
	}
	if err := readJSON(r, 4<<10, &body); err != nil {
		WriteError(w, http.StatusBadRequest, "Invalid request")
		return
	}
	locale := strings.TrimSpace(body.Locale)
	if locale == "" {
		locale = "en"
	}
	if !managedLocaleRe.MatchString(locale) {
		WriteError(w, http.StatusBadRequest, "The locale must be a BCP 47 tag such as en, ru or en-US")
		return
	}
	if h.opts.Managed == nil {
		WriteError(w, http.StatusNotImplemented, "Managed mode needs vibechat-server with a PostgreSQL cluster")
		return
	}
	ans := h.managedAnswer(r.Context(), p)
	if ans["canSwitch"] != true {
		msg := "The project cannot switch now"
		if rec := h.managedRecord(p.ID); rec.State == store.ManagedOn || rec.State == store.ManagedSwitching || h.managedBusy(p.ID) {
			msg = "The project is already managed or switching"
		} else {
			for _, c := range ans["checks"].([]managedCheck) {
				if !c.OK {
					msg += ": " + c.Message
					break
				}
			}
		}
		WriteError(w, http.StatusConflict, msg)
		return
	}
	tpl, _ := h.template(p.TemplateID)
	h.managed.mu.Lock()
	if h.managed.running == nil {
		h.managed.running = map[string]context.CancelFunc{}
	}
	if _, busy := h.managed.running[p.ID]; busy {
		h.managed.mu.Unlock()
		WriteError(w, http.StatusConflict, "The project is already switching")
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	h.managed.running[p.ID] = cancel
	h.managed.mu.Unlock()
	rec := store.Managed{State: store.ManagedSwitching, Locale: locale, Step: "backup", StartedAt: store.Now()}
	if err := h.opts.Store.PutManaged(p.ID, rec); err != nil {
		h.managedDone(p.ID)
		cancel()
		WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	go func() {
		defer cancel()
		defer h.managedDone(p.ID)
		h.runSwitch(ctx, p, tpl, rec)
	}()
	WriteJSON(w, http.StatusAccepted, map[string]any{"state": store.ManagedSwitching, "locale": locale})
}

func (h *Host) managedDone(projectID string) {
	h.managed.mu.Lock()
	delete(h.managed.running, projectID)
	h.managed.mu.Unlock()
}

func (h *Host) managedStep(ctx context.Context, p store.Project, rec *store.Managed, step string) error {
	rec.Step = step
	if err := h.opts.Store.PutManaged(p.ID, *rec); err != nil {
		return err
	}
	if hook := h.managed.hook; hook != nil {
		if err := hook(p.ID, step); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// runSwitch is the switch; every failure before the cut over leaves the project on SQLite.
func (h *Host) runSwitch(ctx context.Context, p store.Project, tpl templates.Profile, rec store.Managed) {
	admin, err := h.adminURL()
	name, _ := managed.Name(p.ID)
	var backupDir string
	fail := func(err error) {
		msg := redactManaged(err.Error())
		h.opts.Log("project " + p.ID + ": managed switch failed at " + rec.Step + ": " + msg)
		if admin != "" {
			dctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			if derr := managed.Drop(dctx, admin, p.ID); derr != nil {
				h.opts.Log("project " + p.ID + ": could not drop " + name + ": " + redactManaged(derr.Error()))
			}
			cancel()
		}
		if backupDir != "" {
			_ = os.RemoveAll(backupDir)
		}
		_ = h.opts.Store.PutManaged(p.ID, store.Managed{State: store.ManagedFailed, Locale: rec.Locale, Step: rec.Step,
			Error: msg + ". The project stayed on SQLite; nothing was changed."})
		buildstate.Note(p.Path, "managed mode: the switch failed ("+rec.Step+"); the project stays on SQLite")
		if h.opts.Preview != nil {
			if _, err := h.restartPreview(p, tpl); err != nil {
				h.opts.Log("project " + p.ID + ": preview after a failed switch: " + redactManaged(err.Error()))
			}
		}
	}
	if err != nil {
		fail(err)
		return
	}
	if h.opts.Preview != nil {
		h.opts.Preview.Stop(p.ID)
	}
	// 1. Backup.
	if err := h.managedStep(ctx, p, &rec, "backup"); err != nil {
		fail(err)
		return
	}
	id := "managed-" + strings.Replace(time.Now().UTC().Format("20060102-150405.000"), ".", "-", 1)
	backupDir = filepath.Join(p.Path, previewReportDir, "backups", id)
	if err := excludeFromGit(p.Path, "/"+previewReportDir+"/"); err != nil {
		h.opts.Log("managed: " + err.Error())
	}
	backupFile := filepath.Join(backupDir, managedBackupFile)
	man, err := managed.Backup(ctx, filepath.Join(p.Path, filepath.FromSlash(managedSQLite)), backupFile)
	if err != nil {
		fail(err)
		return
	}
	man.Source = managedSQLite
	raw, _ := json.MarshalIndent(map[string]any{"id": id, "reason": "managed-switch", "projectId": p.ID, "database": name, "sqlite": man}, "", "  ")
	if err := os.WriteFile(filepath.Join(backupDir, managedManifest), append(raw, '\n'), 0o600); err != nil {
		fail(err)
		return
	}
	rec.BackupID = id
	for _, t := range man.Copied() {
		rec.Tables = append(rec.Tables, store.ManagedTable{Name: t.Name, Rows: t.Rows})
	}
	rec.Rows = man.Rows()
	// 2. Provision (an earlier attempt's leftovers go first).
	if err := h.managedStep(ctx, p, &rec, "provision"); err != nil {
		fail(err)
		return
	}
	if err := managed.Drop(ctx, admin, p.ID); err != nil {
		fail(err)
		return
	}
	dsn, err := managed.Provision(ctx, admin, p.ID)
	if err != nil {
		fail(err)
		return
	}
	rec.Database = name
	scrub := func(err error) error { return errors.New(strings.ReplaceAll(err.Error(), dsn, "[database url]")) }
	// 3. The starter's migrations on the empty database.
	if err := h.managedStep(ctx, p, &rec, "migrate"); err != nil {
		fail(err)
		return
	}
	migrate := h.managed.migrate
	if migrate == nil {
		migrate = h.migrateManaged
	}
	if err := migrate(ctx, p, tpl, dsn); err != nil {
		fail(scrub(err))
		return
	}
	// 4. Rows.
	if err := h.managedStep(ctx, p, &rec, "copy"); err != nil {
		fail(err)
		return
	}
	if err := managed.Copy(ctx, backupFile, dsn, man, nil); err != nil {
		fail(scrub(err))
		return
	}
	// 5. Verify.
	if err := h.managedStep(ctx, p, &rec, "verify"); err != nil {
		fail(err)
		return
	}
	bad, err := managed.Verify(ctx, backupFile, dsn, man)
	if err != nil {
		fail(scrub(err))
		return
	}
	if len(bad) > 0 {
		var parts []string
		for _, b := range bad {
			parts = append(parts, fmt.Sprintf("%s: %d rows on PostgreSQL, %d in the backup", b.Table, b.Got, b.Want))
		}
		fail(errors.New("the copy does not match the backup (" + strings.Join(parts, "; ") + ")"))
		return
	}
	// 6. Cut over: the URL goes to the secrets folder, the project is managed, the preview starts on PostgreSQL.
	if err := h.managedStep(ctx, p, &rec, "cutover"); err != nil {
		fail(err)
		return
	}
	if err := h.opts.Managed.Secrets.Put(p.ID, dsn); err != nil {
		fail(err)
		return
	}
	rec.State, rec.SwitchedAt, rec.Error = store.ManagedOn, store.Now(), ""
	if err := h.opts.Store.PutManaged(p.ID, rec); err != nil {
		_ = h.opts.Managed.Secrets.Forget(p.ID)
		fail(err)
		return
	}
	h.opts.Log(fmt.Sprintf("project %s: managed mode on (%s, %d tables, %d rows, backup %s)", p.ID, name, len(rec.Tables), rec.Rows, id))
	buildstate.Note(p.Path, "managed mode: the site now runs on its PostgreSQL database "+name+"; backup "+id)
	if h.opts.Preview == nil {
		return
	}
	if _, err := h.restartPreview(p, tpl); err != nil {
		h.rollbackAfterSmoke(p, tpl, rec, "the preview did not start on PostgreSQL: "+err.Error())
		return
	}
	if err := h.waitPreviewReady(ctx, p.ID); err != nil {
		h.rollbackAfterSmoke(p, tpl, rec, err.Error())
		return
	}
	rec.Step = "done"
	_ = h.opts.Store.PutManaged(p.ID, rec)
}

// waitPreviewReady waits for the site's /healthz through the preview (the dev loop reports ready).
func (h *Host) waitPreviewReady(ctx context.Context, projectID string) error {
	wait := h.managed.smokeWait
	if wait <= 0 {
		wait = managedSmokeWait
	}
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		st := h.opts.Preview.Status(projectID)
		if st.Ready {
			return nil
		}
		if st.Status == "exited" || st.Status == "error" || (st.Build != nil && st.Build.State == "failed") {
			msg := "the site did not start on PostgreSQL"
			if st.Error != "" {
				msg += ": " + lastLines(st.Error, 5)
			}
			return errors.New(msg)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return errors.New("the site did not answer /healthz on PostgreSQL in time")
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// rollbackAfterSmoke undoes a cut over whose site did not come up.
func (h *Host) rollbackAfterSmoke(p store.Project, tpl templates.Profile, rec store.Managed, why string) {
	h.opts.Log("project " + p.ID + ": managed smoke failed, rolling back: " + redactManaged(why))
	if err := h.doRollback(p, tpl, rec); err != nil {
		h.opts.Log("project " + p.ID + ": rollback: " + redactManaged(err.Error()))
	}
	_ = h.opts.Store.PutManaged(p.ID, store.Managed{State: store.ManagedFailed, Locale: rec.Locale, Step: "smoke",
		Error: redactManaged(why) + ". The switch was undone: the project is back on SQLite."})
	if h.opts.Preview != nil {
		if _, err := h.restartPreview(p, tpl); err != nil {
			h.opts.Log("project " + p.ID + ": preview after the rollback: " + redactManaged(err.Error()))
		}
	}
}

// managedEnv is the site's environment on its database.
func managedEnv(dsn, locale string) []string {
	if locale == "" {
		locale = "en"
	}
	return []string{"DB_CONNECTION=postgres", "DATABASE_URL=" + dsn, "BUILDY_MANAGED=1", "BUILDY_LOCALE=" + locale, "SEED_DEMO=false"}
}

// migrateManaged runs the starter's `site migrate --force` on the new database, in the tools jail, with the URL in
// its environment only. The binary is the one the preview built (it made the SQLite schema); built when missing.
func (h *Host) migrateManaged(ctx context.Context, p store.Project, tpl templates.Profile, dsn string) error {
	var out bytes.Buffer
	quiet := func(string) {}
	bin, err := h.siteBin(ctx, p)
	if err != nil {
		return err
	}
	sb, err := h.siteBuildFor(p, tpl)
	if err != nil {
		return err
	}
	spec := toolSpec(tpl)
	spec.Env = append(spec.Env, managedToolEnv(sb, dsn, "")...)
	mctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	if err := runProjectTool(mctx, p.Path, []string{bin, "migrate", "--force"}, spec, quiet, &out); err != nil {
		return fmt.Errorf("site migrate --force: %v\n%s", err, lastLines(out.String(), 20))
	}
	return nil
}

// managedProfile is tpl with the project's database in the preview environment when it is managed, and the build
// flags and site settings of its mode (ADR 0024: headless, admin panel off). A headless project that cannot build
// headless is refused here, before the preview builds anything.
func (h *Host) managedProfile(p store.Project, tpl templates.Profile) (templates.Profile, error) {
	sb, err := h.siteBuildFor(p, tpl)
	if err != nil {
		return tpl, err
	}
	if !h.managedOn(p.ID) {
		if env := sb.runnerEnv(false); len(env) > 0 {
			tpl.Env = append(append([]string{}, tpl.Env...), env...)
		}
		tpl.Build = withModeBuild(tpl, sb, false)
		return tpl, nil
	}
	dsn, err := h.opts.Managed.Secrets.Get(p.ID)
	if err != nil || dsn == "" {
		return tpl, errors.New("the project is managed but its database URL is missing on this server: roll back or switch again")
	}
	rec := h.managedRecord(p.ID)
	tpl.Env = append(append([]string{}, tpl.Env...), managedToolEnv(sb, dsn, rec.Locale)...)
	tpl.Build = withModeBuild(tpl, sb, true)
	return tpl, nil
}

// withModeBuild is the template's build argv with the mode's flags (Cargo features, Go tags).
func withModeBuild(tpl templates.Profile, sb siteBuild, managed bool) []string {
	if len(tpl.Build) == 0 {
		return tpl.Build
	}
	if rustManaged(tpl) {
		return append(append([]string{}, tpl.Build...), sb.cargoArgs(managed)...)
	}
	if extra := sb.goArgs(); len(extra) > 0 && len(tpl.Build) > 1 && tpl.Build[0] == "go" && tpl.Build[1] == "build" {
		return append(append([]string{"go", "build"}, extra...), tpl.Build[2:]...)
	}
	return tpl.Build
}

func (h *Host) rollbackManaged(w http.ResponseWriter, r *http.Request, prm Params) {
	p, ok := h.project(w, prm["id"])
	if !ok {
		return
	}
	if h.opts.Managed == nil {
		WriteError(w, http.StatusNotImplemented, "Managed mode needs vibechat-server with a PostgreSQL cluster")
		return
	}
	rec := h.managedRecord(p.ID)
	if rec.State != store.ManagedOn || h.managedBusy(p.ID) {
		WriteError(w, http.StatusConflict, "The project is not managed")
		return
	}
	if h.agentWorking(p.ID) {
		WriteError(w, http.StatusConflict, "The agent is working in this project. Try again when it has finished.")
		return
	}
	tpl, ok := h.template(p.TemplateID)
	if !ok {
		WriteError(w, http.StatusConflict, "The project's template is not part of this build")
		return
	}
	h.managed.mu.Lock()
	if h.managed.running == nil {
		h.managed.running = map[string]context.CancelFunc{}
	}
	h.managed.running[p.ID] = func() {}
	h.managed.mu.Unlock()
	defer h.managedDone(p.ID)
	if err := h.doRollback(p, tpl, rec); err != nil {
		WriteError(w, http.StatusInternalServerError, "Rollback failed: "+redactManaged(err.Error()))
		return
	}
	if err := h.opts.Store.PutManaged(p.ID, store.Managed{State: store.ManagedOff}); err != nil {
		WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	h.opts.Log("project " + p.ID + ": managed mode rolled back to SQLite (backup " + rec.BackupID + ")")
	out := map[string]any{"state": store.ManagedOff, "restoredFrom": rec.BackupID}
	if h.opts.Preview != nil {
		st, err := h.restartPreview(p, tpl)
		if err != nil {
			out["restartError"] = redactManaged(err.Error())
		} else {
			out["status"], out["previewUrl"] = st.Status, st.URL
		}
	}
	WriteJSON(w, http.StatusOK, out)
}

// doRollback stops the preview, puts the pre-switch SQLite backup back, forgets the URL and drops the database. The
// caller sets the state and restarts the preview.
func (h *Host) doRollback(p store.Project, tpl templates.Profile, rec store.Managed) error {
	if !managedBackupRe.MatchString(rec.BackupID) {
		return errors.New("the switch has no backup to restore")
	}
	src := filepath.Join(p.Path, previewReportDir, "backups", rec.BackupID, managedBackupFile)
	if info, err := os.Lstat(src); err != nil || !info.Mode().IsRegular() {
		return errors.New("the pre-switch backup " + rec.BackupID + " is missing")
	}
	if h.opts.Preview != nil {
		h.opts.Preview.Stop(p.ID)
	}
	// The record says SQLite first: a preview started from now on never gets the URL.
	off := rec
	off.State, off.Step = store.ManagedSwitching, "rollback"
	if err := h.opts.Store.PutManaged(p.ID, off); err != nil {
		return err
	}
	root, err := os.OpenRoot(p.Path)
	if err != nil {
		return err
	}
	defer root.Close()
	for _, side := range []string{"-wal", "-shm", "-journal"} {
		if err := root.Remove(managedSQLite + side); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	tmp := managedSQLite + ".restore"
	if err := copyInto(root, previewReportDir+"/backups/"+rec.BackupID+"/"+managedBackupFile, tmp); err != nil {
		return err
	}
	if err := root.Rename(tmp, managedSQLite); err != nil {
		return err
	}
	_ = h.opts.Managed.Secrets.Forget(p.ID)
	admin, err := h.adminURL()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := managed.Drop(ctx, admin, p.ID); err != nil {
		return err
	}
	buildstate.Note(p.Path, "managed mode: rolled back to SQLite from backup "+rec.BackupID)
	_ = tpl
	return nil
}

// recoverManaged undoes the switches a stopped server left halfway (state switching at start): the database is
// dropped and the project stays on SQLite, whose file the switch never wrote. An interrupted rollback finishes.
func (h *Host) recoverManaged() {
	for id, rec := range h.opts.Store.ManagedAll() {
		if rec.State != store.ManagedSwitching {
			continue
		}
		p, err := h.opts.Store.Project(id)
		if err != nil {
			continue
		}
		if rec.Step == "rollback" {
			tpl, _ := h.template(p.TemplateID)
			if err := h.doRollback(p, tpl, rec); err != nil {
				h.opts.Log("project " + id + ": finishing an interrupted rollback: " + redactManaged(err.Error()))
				continue
			}
			_ = h.opts.Store.PutManaged(id, store.Managed{State: store.ManagedOff})
			continue
		}
		if admin, err := h.adminURL(); err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			if err := managed.Drop(ctx, admin, id); err != nil {
				h.opts.Log("project " + id + ": dropping an interrupted switch's database: " + redactManaged(err.Error()))
			}
			cancel()
		}
		_ = h.opts.Managed.Secrets.Forget(id)
		if managedBackupRe.MatchString(rec.BackupID) {
			_ = os.RemoveAll(filepath.Join(p.Path, previewReportDir, "backups", rec.BackupID))
		}
		_ = h.opts.Store.PutManaged(id, store.Managed{State: store.ManagedFailed, Locale: rec.Locale, Step: rec.Step,
			Error: "The switch was interrupted (the server stopped at " + rec.Step + "). The project stayed on SQLite; nothing was changed."})
		h.opts.Log("project " + id + ": an interrupted managed switch was undone")
	}
}

// dropManagedProject removes a deleted project's database and URL (best effort).
func (h *Host) dropManagedProject(projectID string) {
	if h.opts.Managed == nil || h.managedRecord(projectID).State == store.ManagedOff {
		return
	}
	_ = h.opts.Managed.Secrets.Forget(projectID)
	if admin, err := h.adminURL(); err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if err := managed.Drop(ctx, admin, projectID); err != nil {
			h.opts.Log("project " + projectID + ": dropping its database: " + redactManaged(err.Error()))
		}
	}
}
