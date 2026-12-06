package host

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/buildytech/vibechat-desktop/server/internal/store"
)

func pgScalar(t *testing.T, dsn, q string) string {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	var s string
	if err := conn.QueryRow(context.Background(), q).Scan(&s); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return s
}

// Phase 7: dump, download, import, restore and reset of a managed project's data through the host's routes.
func TestManagedDataDumpRestoreReset(t *testing.T) {
	m := newManagedEnv(t)
	var mu sync.Mutex
	var seeds [][]string
	m.host.managed.siteCmd = func(ctx context.Context, _ store.Project, args ...string) ([]byte, error) {
		mu.Lock()
		seeds = append(seeds, args)
		mu.Unlock()
		if args[0] == "db:seed" {
			dsn, _ := m.host.opts.Managed.Secrets.Get(m.id)
			return []byte("seeded"), pgExec(ctx, dsn, `INSERT INTO categories (id, name, slug) VALUES ('demo', 'Demo', 'demo')`)
		}
		return nil, context.Canceled
	}
	base := "/projects/" + m.id + "/managed"
	if code, _ := call(t, m.host, "GET", base+"/backups", nil); code != 409 {
		t.Fatalf("backups of an unmanaged project: %d", code)
	}
	if code, out := call(t, m.host, "POST", base+"/switch", map[string]any{}); code != 202 {
		t.Fatalf("switch: %d %v", code, out)
	}
	if out := m.waitState(t, "on", "failed"); out["state"] != "on" {
		t.Fatalf("switch: %v\n%s", out, m.log())
	}
	dsn, err := m.host.opts.Managed.Secrets.Get(m.id)
	if err != nil {
		t.Fatal(err)
	}
	put(t, m.dir, siteMediaDir+"/01abcdefghij.png", "\x89PNG")
	before := pgScalar(t, dsn, `SELECT COUNT(*)::text FROM posts`)

	code, b := call(t, m.host, "POST", base+"/backups", map[string]any{})
	if code != 201 || b["reason"] != "manual" || b["media"] != float64(1) {
		t.Fatalf("dump: %d %v", code, b)
	}
	id := b["id"].(string)
	if st, err := os.Stat(filepath.Join(m.dir, pgBackupsDir, id, pgBackupFile)); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("dump file: %v %v", st, err)
	}

	// Download, then import the same file: a second backup.
	rec := httptest.NewRecorder()
	m.host.ServeHTTP(rec, httptest.NewRequest("GET", "/runtime/v1"+base+"/backups/"+id+"/file", nil))
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "application/gzip" || !strings.Contains(rec.Header().Get("Content-Disposition"), id) {
		t.Fatalf("download: %d %v", rec.Code, rec.Header())
	}
	file := rec.Body.Bytes()
	rec = httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/runtime/v1"+base+"/backups/import", strings.NewReader(string(file)))
	req.Header.Set("Content-Type", "application/gzip")
	m.host.ServeHTTP(rec, req)
	if rec.Code != 201 || !strings.Contains(rec.Body.String(), `"reason":"import"`) {
		t.Fatalf("import: %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	m.host.ServeHTTP(rec, httptest.NewRequest("POST", "/runtime/v1"+base+"/backups/import", strings.NewReader("not a dump")))
	if rec.Code != 422 {
		t.Fatalf("import of junk: %d", rec.Code)
	}

	// Change the data and the image, then restore: both come back, and what was there is dumped first.
	if err := pgExec(context.Background(), dsn, `DELETE FROM posts`); err != nil {
		t.Fatal(err)
	}
	put(t, m.dir, siteMediaDir+"/01abcdefghij.png", "changed")
	code, out := call(t, m.host, "POST", base+"/backups/"+id+"/restore", map[string]any{})
	if code != 200 || out["ok"] != true || out["restoredFrom"] != id {
		t.Fatalf("restore: %d %v", code, out)
	}
	if bk, _ := out["backup"].(map[string]any); bk["reason"] != "before-restore" {
		t.Fatalf("restore safety dump: %v", out["backup"])
	}
	if got := pgScalar(t, dsn, `SELECT COUNT(*)::text FROM posts`); got != before {
		t.Fatalf("posts after restore: %s, want %s", got, before)
	}
	if raw, _ := os.ReadFile(filepath.Join(m.dir, siteMediaDir, "01abcdefghij.png")); string(raw) != "\x89PNG" {
		t.Fatalf("image after restore: %q", raw)
	}
	for _, bad := range []string{"../x", "pg-1", "pg-20261207-010000-nope"} {
		if code, _ := call(t, m.host, "POST", base+"/backups/"+bad+"/restore", map[string]any{}); code != 400 && code != 404 {
			t.Fatalf("restore %s: %d", bad, code)
		}
	}

	// Reset: content emptied, db:seed with the demo data on, a dump to undo.
	code, out = call(t, m.host, "POST", base+"/reset", map[string]any{})
	if code != 200 || out["ok"] != true {
		t.Fatalf("reset: %d %v", code, out)
	}
	if got := pgScalar(t, dsn, `SELECT COUNT(*)::text FROM posts`); got != "0" {
		t.Fatalf("posts after reset: %s", got)
	}
	if got := pgScalar(t, dsn, `SELECT string_agg(id, ',') FROM categories`); got != "demo" {
		t.Fatalf("categories after reset: %s", got)
	}
	if got := pgScalar(t, dsn, `SELECT COUNT(*)::text FROM migrations`); got != "2" {
		t.Fatalf("migrations after reset: %s", got)
	}
	if len(seeds) == 0 || strings.Join(seeds[len(seeds)-1], " ") != "db:seed --force" {
		t.Fatalf("seed calls: %v", seeds)
	}

	// The newest five stay.
	for i := 0; i < 5; i++ {
		if code, _ := call(t, m.host, "POST", base+"/backups", map[string]any{}); code != 201 {
			t.Fatalf("dump %d: %d", i, code)
		}
	}
	_, list := call(t, m.host, "GET", base+"/backups", nil)
	if items, _ := list["backups"].([]any); len(items) != pgBackupsKeep {
		t.Fatalf("kept %d backups", len(items))
	}
	if strings.Contains(m.log(), dsn) {
		t.Fatal("the database URL reached the log")
	}
}
