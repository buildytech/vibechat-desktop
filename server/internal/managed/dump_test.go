package managed

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"os"
	"strings"
	"testing"

	"github.com/buildytech/vibechat-desktop/server/internal/managed/pgtest"
)

var dumpSchema = []string{
	`CREATE TABLE migrations (id SERIAL PRIMARY KEY, migration TEXT NOT NULL, batch INT NOT NULL)`,
	`CREATE TABLE sessions (id TEXT PRIMARY KEY, payload TEXT)`,
	`CREATE TABLE admin_users (id TEXT PRIMARY KEY, email TEXT NOT NULL)`,
	`CREATE TABLE api_tokens (id TEXT PRIMARY KEY, name TEXT NOT NULL)`,
	// Children before parents by name: the restore must order by foreign keys, not names.
	`CREATE TABLE zz_categories (id TEXT PRIMARY KEY, name TEXT NOT NULL, parent_id TEXT REFERENCES zz_categories(id))`,
	`CREATE TABLE a_posts (id TEXT PRIMARY KEY, title TEXT NOT NULL, body_md TEXT, category_id TEXT REFERENCES zz_categories(id) ON DELETE SET NULL, published BOOLEAN NOT NULL DEFAULT false)`,
	`CREATE TABLE revisions (id BIGSERIAL PRIMARY KEY, post_id TEXT NOT NULL REFERENCES a_posts(id) ON DELETE CASCADE, note TEXT)`,
}

func provisionWith(t *testing.T, admin, seed string, stmts ...string) string {
	t.Helper()
	ctx := context.Background()
	id := newID(t, seed)
	_ = Drop(ctx, admin, id)
	t.Cleanup(func() { _ = Drop(context.Background(), admin, id) })
	dsn, err := Provision(ctx, admin, id)
	if err != nil {
		t.Fatal(err)
	}
	exec1(t, dsn, stmts...)
	return dsn
}

func count(t *testing.T, dsn, q string) string {
	t.Helper()
	conn, err := pgConnect(t, dsn)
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

// Phase 7 acceptance: a dump of a switched project restores into a fresh database and the content is the same;
// a reset empties the content and keeps the schema version, tokens and admins.
func TestDumpRestoresIntoAFreshDatabase(t *testing.T) {
	ctx := context.Background()
	admin := pgtest.Admin(t)
	src := provisionWith(t, admin, "d1", append(dumpSchema,
		`INSERT INTO migrations (migration, batch) VALUES ('0001_a', 1), ('0002_b', 1)`,
		`INSERT INTO sessions VALUES ('s1', 'secret session')`,
		`INSERT INTO admin_users VALUES ('u1', 'admin@example.com')`,
		`INSERT INTO api_tokens VALUES ('t1', 'agent')`,
		`INSERT INTO zz_categories VALUES ('c1', 'News', NULL), ('c2', 'Sub, "quoted"', 'c1')`,
		`INSERT INTO a_posts VALUES ('p1', 'Hello', E'# Hi\n\nLine, with comma and "quotes"', 'c2', true), ('p2', 'Draft', NULL, NULL, false)`,
		`INSERT INTO revisions (post_id, note) VALUES ('p1', 'one'), ('p1', 'two'), ('p2', NULL)`)...)

	mediaDir := t.TempDir()
	if err := os.WriteFile(mediaDir+"/01abc.png", []byte("\x89PNG"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(mediaDir+"/.hidden", []byte("x"), 0o644)
	root, err := os.OpenRoot(mediaDir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	var buf bytes.Buffer
	m, err := Dump(ctx, src, root, "test", &buf)
	if err != nil {
		t.Fatal(err)
	}
	if m.Migrations != 2 || m.LastMigration != "0002_b" || m.Media != 1 {
		t.Fatalf("manifest: %+v", m)
	}
	for _, tb := range m.Tables {
		if tb.Name == "sessions" {
			t.Fatal("sessions were dumped")
		}
	}
	if strings.Contains(buf.String(), "secret session") {
		t.Fatal("session payload in the dump")
	}

	// A fresh database migrated by a newer starter (one more column with a default).
	dst := provisionWith(t, admin, "d2", append(dumpSchema,
		`ALTER TABLE a_posts ADD COLUMN slug TEXT NOT NULL DEFAULT ''`,
		`INSERT INTO migrations (migration, batch) VALUES ('0001_a', 1), ('0002_b', 1), ('0003_c', 2)`,
		`INSERT INTO a_posts (id, title) VALUES ('old', 'Will be replaced')`)...)
	outDir := t.TempDir()
	out, err := os.OpenRoot(outDir)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	if _, err := Restore(ctx, dst, bytes.NewReader(buf.Bytes()), out); err != nil {
		t.Fatal(err)
	}
	for q, want := range map[string]string{
		`SELECT string_agg(id || ':' || title || ':' || COALESCE(body_md, '-') || ':' || COALESCE(category_id, '-') || ':' || published::text, '|' ORDER BY id) FROM a_posts`: "p1:Hello:# Hi\n\nLine, with comma and \"quotes\":c2:true|p2:Draft:-:-:false",
		`SELECT string_agg(name || ':' || COALESCE(parent_id, '-'), '|' ORDER BY id) FROM zz_categories`:                                                                      `News:-|Sub, "quoted":c1`,
		`SELECT COUNT(*)::text FROM migrations`:  "3",
		`SELECT COUNT(*)::text FROM sessions`:    "0",
		`SELECT COUNT(*)::text FROM revisions`:   "3",
		`SELECT COUNT(*)::text FROM api_tokens`:  "1",
		`SELECT COUNT(*)::text FROM admin_users`: "1",
	} {
		if got := count(t, dst, q); got != want {
			t.Fatalf("%s:\n got %q\nwant %q", q, got, want)
		}
	}
	// The id sequence moved past the restored rows.
	exec1(t, dst, `INSERT INTO revisions (post_id, note) VALUES ('p2', 'next')`)
	if got := count(t, dst, `SELECT MAX(id)::text FROM revisions`); got != "4" {
		t.Fatalf("next revision id %s", got)
	}
	if raw, err := os.ReadFile(outDir + "/01abc.png"); err != nil || string(raw) != "\x89PNG" {
		t.Fatalf("image: %q %v", raw, err)
	}
	if _, err := os.Stat(outDir + "/.hidden"); err == nil {
		t.Fatal("a hidden file travelled")
	}

	// A target without a dumped column refuses before touching anything.
	old := provisionWith(t, admin, "d3", `CREATE TABLE migrations (id SERIAL PRIMARY KEY, migration TEXT NOT NULL, batch INT NOT NULL)`,
		`CREATE TABLE zz_categories (id TEXT PRIMARY KEY, name TEXT NOT NULL)`, `INSERT INTO zz_categories VALUES ('keep', 'Keep')`)
	if _, err := Restore(ctx, old, bytes.NewReader(buf.Bytes()), nil); err == nil {
		t.Fatal("restored into a schema without the dumped tables")
	}
	if got := count(t, old, `SELECT COUNT(*)::text FROM zz_categories`); got != "1" {
		t.Fatal("a refused restore changed rows")
	}

	// Reset: content gone, schema version, tokens and admins kept.
	removed, err := Wipe(ctx, dst)
	if err != nil || removed == 0 {
		t.Fatalf("wipe: %d %v", removed, err)
	}
	for q, want := range map[string]string{
		`SELECT COUNT(*)::text FROM a_posts`: "0", `SELECT COUNT(*)::text FROM zz_categories`: "0", `SELECT COUNT(*)::text FROM revisions`: "0",
		`SELECT COUNT(*)::text FROM migrations`: "3", `SELECT COUNT(*)::text FROM api_tokens`: "1", `SELECT COUNT(*)::text FROM admin_users`: "1",
	} {
		if got := count(t, dst, q); got != want {
			t.Fatalf("after wipe %s: %s, want %s", q, got, want)
		}
	}
}

func TestReadDumpRefusesStrangeArchives(t *testing.T) {
	mk := func(files map[string]string) []byte {
		var b bytes.Buffer
		gz := gzip.NewWriter(&b)
		tw := tar.NewWriter(gz)
		for n, c := range files {
			_ = tw.WriteHeader(&tar.Header{Name: n, Mode: 0o600, Size: int64(len(c)), Typeflag: tar.TypeReg})
			_, _ = tw.Write([]byte(c))
		}
		_ = tw.Close()
		_ = gz.Close()
		return b.Bytes()
	}
	good := `{"format":"` + DumpFormat + `","tables":[{"name":"posts","columns":["id"],"rows":0}]}`
	for label, files := range map[string]map[string]string{
		"escape":       {"manifest.json": good, "tables/posts.csv": "", "../etc/passwd": "x"},
		"bad media":    {"manifest.json": good, "tables/posts.csv": "", "media/../x": "x"},
		"no manifest":  {"tables/posts.csv": ""},
		"wrong format": {"manifest.json": `{"format":"pg_dump"}`},
		"missing rows": {"manifest.json": good},
		"bad table":    {"manifest.json": `{"format":"` + DumpFormat + `","tables":[{"name":"x; drop","columns":["id"]}]}`},
	} {
		if _, _, _, err := ReadDump(bytes.NewReader(mk(files))); err == nil {
			t.Fatalf("%s: accepted", label)
		}
	}
	if _, _, _, err := ReadDump(strings.NewReader("plain")); err == nil {
		t.Fatal("accepted a non-gzip body")
	}
	if _, tables, _, err := ReadDump(bytes.NewReader(mk(map[string]string{"manifest.json": good, "tables/posts.csv": ""}))); err != nil || len(tables) != 1 {
		t.Fatalf("a good archive: %v", err)
	}
}
