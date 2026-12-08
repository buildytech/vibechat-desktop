package host

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/buildytech/vibechat-desktop/server/internal/managed"
	"github.com/buildytech/vibechat-desktop/server/internal/managed/pgtest"
	"github.com/buildytech/vibechat-desktop/server/internal/store"
	"github.com/buildytech/vibechat-desktop/server/internal/templates"
)

func TestMain(m *testing.M) { os.Exit(pgtest.Main(m)) }

// envPreview records the environment each start got and answers a scripted status.
type envPreview struct {
	fakePreview
	mu     sync.Mutex
	starts [][]string
	status func(n int) PreviewStatus
}

func (p *envPreview) Ensure(_, _ string, tpl templates.Profile) (PreviewStatus, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.starts = append(p.starts, append([]string{}, tpl.Env...))
	return PreviewStatus{Status: "running", URL: "http://site.test/"}, nil
}

func (p *envPreview) Status(string) PreviewStatus {
	p.mu.Lock()
	n := len(p.starts)
	p.mu.Unlock()
	if p.status != nil {
		return p.status(n)
	}
	return PreviewStatus{Status: "running", Ready: true, URL: "http://site.test/"}
}

func (p *envPreview) lastEnv() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.starts) == 0 {
		return nil
	}
	return p.starts[len(p.starts)-1]
}

type managedEnvT struct {
	testEnv
	id, dir, admin string
	preview        *envPreview
	secrets        string
	logs           *bytes.Buffer
	logMu          *sync.Mutex
}

// starterDB is a starter-like SQLite file (WAL mode, rows still in the WAL): migrations, categories, posts, sessions.
func starterDB(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, s := range []string{
		`PRAGMA journal_mode=WAL`,
		`CREATE TABLE migrations (id integer primary key autoincrement, migration text, batch integer)`,
		`CREATE TABLE categories (id text primary key, name text, slug text unique, created_at text, updated_at text)`,
		`CREATE TABLE posts (id text primary key, title text, slug text unique, category_id text references categories(id), featured bigint default 0, published_at text)`,
		`CREATE TABLE sessions (id text primary key, payload text)`,
		`INSERT INTO migrations (migration, batch) VALUES ('0001_a', 1), ('0002_b', 1)`,
		`INSERT INTO categories VALUES ('01CAT', 'Go', 'go', '2026-12-04T00:00:00Z', '2026-12-04T00:00:00Z')`,
		`INSERT INTO posts VALUES ('01P1', 'One', 'one', '01CAT', 1, '2026-12-04T00:00:00Z')`,
		`INSERT INTO posts VALUES ('01P2', 'Two', 'two', NULL, 0, NULL)`,
		`INSERT INTO posts VALUES ('01P3', 'Three', 'three', '01CAT', 0, '2026-12-05T00:00:00Z')`,
		`INSERT INTO sessions VALUES ('s1', 'x')`,
	} {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
}

var starterPG = []string{
	`CREATE TABLE migrations (id bigserial primary key, migration text, batch bigint)`,
	`INSERT INTO migrations (migration, batch) VALUES ('0001_a', 1), ('0002_b', 1)`,
	`CREATE TABLE categories (id text primary key, name text, slug text unique, created_at text, updated_at text)`,
	`CREATE TABLE posts (id text primary key, title text, slug text unique, category_id text references categories(id), featured bigint default 0, published_at text)`,
	`CREATE TABLE sessions (id text primary key, payload text)`,
}

func pgExec(ctx context.Context, dsn string, stmts ...string) error {
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return err
	}
	defer conn.Close(context.Background())
	for _, s := range stmts {
		if _, err := conn.Exec(ctx, s); err != nil {
			return err
		}
	}
	return nil
}

func newManagedEnv(t *testing.T) managedEnvT {
	t.Helper()
	admin := pgtest.Admin(t)
	fp := &envPreview{}
	e := newEnv(t, pinnedSeam(t), false)
	g := miniTemplate
	g.ID, g.Name, g.Runner, g.Tool, g.Dev = "go", "Go (root main)", "go-templ", "go", []string{"{self}", "go-dev"}
	e.host.opts.Templates = append(e.host.opts.Templates, g)
	e.host.opts.Preview = fp
	e.host.opts.LookPath = func(string) (string, error) { return "/usr/bin/tool", nil }
	var logs bytes.Buffer
	var mu sync.Mutex
	e.host.opts.Log = func(s string) { mu.Lock(); logs.WriteString(s + "\n"); mu.Unlock() }
	sec := filepath.Join(e.dir, "data-secrets", "managed")
	e.host.opts.Managed = &ManagedOptions{AdminURL: func() (string, error) { return admin, nil }, Secrets: managed.Secrets{Dir: sec}}
	e.host.managed.smokeWait = 3 * time.Second
	e.host.managed.migrate = func(ctx context.Context, _ store.Project, _ templates.Profile, dsn string) error {
		return pgExec(ctx, dsn, starterPG...)
	}
	id, dir := dataProject(t, e, "go")
	put(t, dir, "buildy.template.json", `{"name":"fastygo-laravel-starter"}`)
	put(t, dir, "internal/managed/managed.go", "package managed\n")
	starterDB(t, filepath.Join(dir, "storage", "app", "database.sqlite"))
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = managed.Drop(ctx, admin, id)
	})
	return managedEnvT{testEnv: e, id: id, dir: dir, admin: admin, preview: fp, secrets: sec, logs: &logs, logMu: &mu}
}

func fileSum(t *testing.T, path string) [32]byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return sha256.Sum256(b)
}

// sqliteSum is the SQLite database as a site would read it (main file plus WAL): its rows, not its bytes.
func sqliteRows(t *testing.T, path string) string {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var out []string
	for _, q := range []string{`select id||'|'||migration from migrations order by id`, `select id||'|'||name from categories order by id`,
		`select id||'|'||title||'|'||coalesce(category_id,'') from posts order by id`, `select id from sessions order by id`} {
		rows, err := db.Query(q)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var s string
			_ = rows.Scan(&s)
			out = append(out, s)
		}
		rows.Close()
	}
	return strings.Join(out, "\n")
}

func (m managedEnvT) waitState(t *testing.T, want ...string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		code, out := call(t, m.host, "GET", "/projects/"+m.id+"/managed", nil)
		if code != 200 {
			t.Fatalf("GET managed: %d %v", code, out)
		}
		if slices.Contains(want, out["state"].(string)) && !m.host.managedBusy(m.id) {
			return out
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("state never became %v", want)
	return nil
}

func (m managedEnvT) dbExists(t *testing.T) (bool, bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	db, role, err := managed.Exists(ctx, m.admin, m.id)
	if err != nil {
		t.Fatal(err)
	}
	return db, role
}

func (m managedEnvT) log() string {
	m.logMu.Lock()
	defer m.logMu.Unlock()
	return m.logs.String()
}

// noSecret fails when the project's password or URL is anywhere a user, git or the agent could read it.
func (m managedEnvT) noSecret(t *testing.T, dsn string, answers ...string) {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	pass, _ := u.User.Password()
	if len(pass) < 16 {
		t.Fatalf("weak or missing password in the project URL")
	}
	needles := []string{pass, dsn}
	check := func(where, s string) {
		for _, n := range needles {
			if strings.Contains(s, n) {
				t.Errorf("the project's database secret is in %s", where)
			}
		}
	}
	for i, a := range answers {
		check("answer "+string(rune('0'+i)), a)
	}
	check("the host log", m.log())
	if exists(m.dir, ".git") {
		hist, err := exec.Command("git", "-C", m.dir, "log", "--all", "-p", "--no-color").CombinedOutput()
		if err != nil {
			t.Fatalf("git log: %v", err)
		}
		check("git history", string(hist))
		if st, _ := exec.Command("git", "-C", m.dir, "status", "--porcelain", "--ignored").CombinedOutput(); strings.Contains(string(st), "secrets") {
			t.Errorf("a secrets file is in the project tree: %s", st)
		}
	}
	for _, root := range []string{m.dir, filepath.Join(m.dir, "..", "..", "data")} {
		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			b, _ := os.ReadFile(p)
			check(p, string(b))
			return nil
		})
	}
}

func TestManagedSwitchCopiesEveryRowAndRollsBack(t *testing.T) {
	m := newManagedEnv(t)
	sqlitePath := filepath.Join(m.dir, "storage", "app", "database.sqlite")
	before := sqliteRows(t, sqlitePath)

	code, out := call(t, m.host, "GET", "/projects/"+m.id+"/managed", nil)
	if code != 200 || out["available"] != true || out["canSwitch"] != true || out["state"] != "off" || out["apiPath"] != "/api/v1" {
		t.Fatalf("GET managed before: %d %v", code, out)
	}
	if code, out := call(t, m.host, "POST", "/projects/"+m.id+"/managed/switch", map[string]any{"locale": "not a tag"}); code != 400 {
		t.Fatalf("bad locale: %d %v", code, out)
	}
	code, out = call(t, m.host, "POST", "/projects/"+m.id+"/managed/switch", map[string]any{"locale": "ru"})
	if code != 202 {
		t.Fatalf("switch: %d %v", code, out)
	}
	on := m.waitState(t, "on", "failed")
	if on["state"] != "on" || on["step"] != "done" || on["locale"] != "ru" || on["canRollback"] != true {
		t.Fatalf("after the switch: %v\nlog:\n%s", on, m.log())
	}
	name, _ := managed.Name(m.id)
	if on["database"] != name || on["rows"].(float64) != 4 {
		t.Fatalf("database %v rows %v", on["database"], on["rows"])
	}

	// The counts the host reports are the manifest's, and PostgreSQL holds the same rows.
	bid := on["backupId"].(string)
	raw, err := os.ReadFile(filepath.Join(m.dir, ".vibechat", "backups", bid, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var man struct {
		SQLite managed.Manifest `json:"sqlite"`
	}
	if err := json.Unmarshal(raw, &man); err != nil {
		t.Fatal(err)
	}
	dsn, err := m.host.opts.Managed.Secrets.Get(m.id)
	if err != nil || dsn == "" {
		t.Fatalf("the project's URL was not stored: %v", err)
	}
	conn, err := pgx.Connect(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int64{}
	for _, tc := range man.SQLite.Copied() {
		var n int64
		if err := conn.QueryRow(context.Background(), "select count(*) from "+pgx.Identifier{tc.Name}.Sanitize()).Scan(&n); err != nil {
			t.Fatal(err)
		}
		got[tc.Name] = n
		if n != tc.Rows {
			t.Errorf("%s: %d rows on PostgreSQL, %d in the manifest", tc.Name, n, tc.Rows)
		}
	}
	var sessions int64
	_ = conn.QueryRow(context.Background(), "select count(*) from sessions").Scan(&sessions)
	conn.Close(context.Background())
	if got["posts"] != 3 || got["categories"] != 1 || sessions != 0 {
		t.Fatalf("PostgreSQL rows %v, sessions %d", got, sessions)
	}
	tables := on["tables"].([]any)
	if len(tables) != len(man.SQLite.Copied()) {
		t.Fatalf("answer tables %v, manifest %v", tables, man.SQLite.Copied())
	}

	// The preview restarted on PostgreSQL, with the URL in its environment only.
	env := m.preview.lastEnv()
	for _, want := range []string{"DB_CONNECTION=postgres", "DATABASE_URL=" + dsn, "BUILDY_MANAGED=1", "BUILDY_LOCALE=ru", "SEED_DEMO=false"} {
		if !slices.Contains(env, want) {
			t.Errorf("the preview env misses %q", strings.SplitN(want, "=", 2)[0])
		}
	}
	// The SQLite reset no longer applies; the SQLite file was never written.
	if p, _ := m.host.opts.Store.Project(m.id); m.host.dataSpec(p) != nil {
		t.Fatal("preview-data still offers the SQLite reset on a managed project")
	}
	if sqliteRows(t, sqlitePath) != before {
		t.Fatal("the switch changed the SQLite database")
	}
	_, getRaw := call(t, m.host, "GET", "/projects/"+m.id+"/managed", nil)
	ans, _ := json.Marshal(getRaw)
	m.noSecret(t, dsn, string(ans))

	// Rollback: the backup comes back, the database and role are gone, the URL is forgotten.
	if err := pgExec(context.Background(), dsn, `INSERT INTO posts (id, title, slug) VALUES ('01P9', 'Only on PG', 'pg')`); err != nil {
		t.Fatal(err)
	}
	code, out = call(t, m.host, "POST", "/projects/"+m.id+"/managed/rollback", map[string]any{})
	if code != 200 || out["state"] != "off" || out["restoredFrom"] != bid {
		t.Fatalf("rollback: %d %v", code, out)
	}
	if db, role := m.dbExists(t); db || role {
		t.Fatalf("after rollback: database %v role %v", db, role)
	}
	if v, _ := m.host.opts.Managed.Secrets.Get(m.id); v != "" {
		t.Fatal("the URL survived the rollback")
	}
	if sqliteRows(t, sqlitePath) != before {
		t.Fatal("the rollback did not restore the SQLite database")
	}
	if env := m.preview.lastEnv(); slices.ContainsFunc(env, func(s string) bool { return strings.HasPrefix(s, "DATABASE_URL=") }) {
		t.Fatal("the preview restarted with the database URL after the rollback")
	}
	off := m.waitState(t, "off")
	if off["canSwitch"] != true {
		t.Fatalf("after rollback: %v", off)
	}
	m.noSecret(t, dsn)
}

func TestManagedSwitchFailureAtAnyStepLeavesSQLite(t *testing.T) {
	for _, step := range []string{"backup", "provision", "migrate", "copy", "verify", "cutover"} {
		t.Run(step, func(t *testing.T) {
			m := newManagedEnv(t)
			sqlitePath := filepath.Join(m.dir, "storage", "app", "database.sqlite")
			sum := fileSum(t, sqlitePath)
			before := sqliteRows(t, sqlitePath)
			m.host.managed.hook = func(_, s string) error {
				if s == step {
					return errors.New("injected failure")
				}
				return nil
			}
			if code, out := call(t, m.host, "POST", "/projects/"+m.id+"/managed/switch", map[string]any{}); code != 202 {
				t.Fatalf("switch: %d %v", code, out)
			}
			out := m.waitState(t, "failed", "on")
			if out["state"] != "failed" || out["step"] != step || !strings.Contains(out["error"].(string), "stayed on SQLite") || out["canSwitch"] != true {
				t.Fatalf("after failing at %s: %v", step, out)
			}
			if fileSum(t, sqlitePath) != sum || sqliteRows(t, sqlitePath) != before {
				t.Fatal("the failed switch changed the SQLite file")
			}
			if db, role := m.dbExists(t); db || role {
				t.Fatalf("the failed switch left database %v role %v", db, role)
			}
			if v, _ := m.host.opts.Managed.Secrets.Get(m.id); v != "" {
				t.Fatal("the failed switch left the URL")
			}
			entries, _ := os.ReadDir(filepath.Join(m.dir, ".vibechat", "backups"))
			for _, e := range entries {
				if strings.HasPrefix(e.Name(), "managed-") {
					t.Fatalf("the failed switch left its backup %s", e.Name())
				}
			}
			if env := m.preview.lastEnv(); slices.ContainsFunc(env, func(s string) bool { return strings.HasPrefix(s, "DATABASE_URL=") }) {
				t.Fatal("the preview got the database URL")
			}
		})
	}
}

func TestManagedSmokeFailureRollsBack(t *testing.T) {
	m := newManagedEnv(t)
	sqlitePath := filepath.Join(m.dir, "storage", "app", "database.sqlite")
	before := sqliteRows(t, sqlitePath)
	// The site never comes up on PostgreSQL.
	m.preview.status = func(int) PreviewStatus { return PreviewStatus{Status: "exited", Error: "panic: boom"} }
	if code, out := call(t, m.host, "POST", "/projects/"+m.id+"/managed/switch", map[string]any{}); code != 202 {
		t.Fatalf("switch: %d %v", code, out)
	}
	out := m.waitState(t, "failed", "on")
	if out["state"] != "failed" || out["step"] != "smoke" || !strings.Contains(out["error"].(string), "back on SQLite") {
		t.Fatalf("after a failed smoke: %v", out)
	}
	if db, role := m.dbExists(t); db || role {
		t.Fatalf("database %v role %v", db, role)
	}
	if sqliteRows(t, sqlitePath) != before {
		t.Fatal("SQLite not restored")
	}
	if env := m.preview.lastEnv(); slices.ContainsFunc(env, func(s string) bool { return strings.HasPrefix(s, "DATABASE_URL=") }) {
		t.Fatal("the last preview start still had the database URL")
	}
}

func TestManagedInterruptedSwitchIsUndoneAtStart(t *testing.T) {
	m := newManagedEnv(t)
	sqlitePath := filepath.Join(m.dir, "storage", "app", "database.sqlite")
	sum := fileSum(t, sqlitePath)
	// A server stopped during the copy: the database exists, the record says switching.
	ctx := context.Background()
	if _, err := managed.Provision(ctx, m.admin, m.id); err != nil {
		t.Fatal(err)
	}
	bid := "managed-20261206-120000-000"
	put(t, m.dir, ".vibechat/backups/"+bid+"/database.sqlite", "partial")
	if err := m.host.opts.Store.PutManaged(m.id, store.Managed{State: store.ManagedSwitching, Step: "copy", BackupID: bid, Locale: "en"}); err != nil {
		t.Fatal(err)
	}
	m.host.recoverManaged()
	rec := m.host.managedRecord(m.id)
	if rec.State != store.ManagedFailed || !strings.Contains(rec.Error, "interrupted") {
		t.Fatalf("after recovery: %+v", rec)
	}
	if db, role := m.dbExists(t); db || role {
		t.Fatalf("database %v role %v", db, role)
	}
	if exists(m.dir, ".vibechat/backups/"+bid) {
		t.Fatal("the interrupted switch's backup is still there")
	}
	if fileSum(t, sqlitePath) != sum {
		t.Fatal("SQLite changed")
	}
}

func TestManagedRefusesWhatItCannotSwitch(t *testing.T) {
	m := newManagedEnv(t)
	// Another name on the same code is still switchable (the adapter and the add-on decide)...
	put(t, m.dir, "buildy.template.json", `{"name":"something-else"}`)
	code, out := call(t, m.host, "GET", "/projects/"+m.id+"/managed", nil)
	if code != 200 || out["canSwitch"] != true {
		t.Fatalf("renamed site: %d %v", code, out)
	}
	// ...code without the managed-mode add-on is not.
	if err := os.Remove(filepath.Join(m.dir, filepath.FromSlash(managedAddon))); err != nil {
		t.Fatal(err)
	}
	code, out = call(t, m.host, "GET", "/projects/"+m.id+"/managed", nil)
	if code != 200 || out["canSwitch"] != false {
		t.Fatalf("no add-on: %d %v", code, out)
	}
	if code, out := call(t, m.host, "POST", "/projects/"+m.id+"/managed/switch", map[string]any{}); code != 409 || !strings.Contains(out["error"].(string), "add-on") {
		t.Fatalf("switch of another starter: %d %v", code, out)
	}
	if code, _ := call(t, m.host, "POST", "/projects/"+m.id+"/managed/rollback", map[string]any{}); code != 409 {
		t.Fatalf("rollback of an unmanaged project: %d", code)
	}
	// No cluster on this host (the desktop app): hidden.
	m.host.opts.Managed = nil
	code, out = call(t, m.host, "GET", "/projects/"+m.id+"/managed", nil)
	if code != 200 || out["available"] != false {
		t.Fatalf("without a cluster: %d %v", code, out)
	}
	if code, _ := call(t, m.host, "POST", "/projects/"+m.id+"/managed/switch", map[string]any{}); code != 501 {
		t.Fatalf("switch without a cluster: %d", code)
	}
}

func TestManagedDeleteDropsTheDatabase(t *testing.T) {
	m := newManagedEnv(t)
	if code, out := call(t, m.host, "POST", "/projects/"+m.id+"/managed/switch", map[string]any{}); code != 202 {
		t.Fatalf("switch: %d %v", code, out)
	}
	if out := m.waitState(t, "on", "failed"); out["state"] != "on" {
		t.Fatalf("switch: %v\n%s", out, m.log())
	}
	if code, out := call(t, m.host, "POST", "/projects/"+m.id+"/delete", map[string]any{"confirmName": "site-go"}); code >= 300 {
		t.Fatalf("delete: %d %v", code, out)
	}
	if db, role := m.dbExists(t); db || role {
		t.Fatalf("after delete: database %v role %v", db, role)
	}
	if v, _ := (managed.Secrets{Dir: m.secrets}).Get(m.id); v != "" {
		t.Fatal("the URL survived the delete")
	}
	if rec := m.host.opts.Store.Managed(m.id); rec.State != store.ManagedOff {
		t.Fatalf("store record %+v", rec)
	}
}

func TestRedactManagedHidesURLPasswords(t *testing.T) {
	got := redactManaged("dial postgres://p_abc:S3cretPassw0rdXYZ@127.0.0.1:5432/p_abc failed")
	if strings.Contains(got, "S3cretPassw0rdXYZ") || !strings.Contains(got, "postgres://p_abc:[redacted]@127.0.0.1") {
		t.Fatalf("%q", got)
	}
}

func TestRedactHidesURLPasswordsInPreviewErrors(t *testing.T) {
	got := redact(`failed to connect to postgres://p_abc:short-pw@127.0.0.1:5432/p_abc: refused`)
	if strings.Contains(got, "short-pw") {
		t.Fatalf("%q", got)
	}
}
