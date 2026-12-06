package managed

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/buildytech/vibechat-desktop/server/internal/managed/pgtest"
)

func TestMain(m *testing.M) { os.Exit(pgtest.Main(m)) }

func newID(t *testing.T, seed string) string {
	t.Helper()
	id := strings.Repeat("0", 32-len(seed)) + seed
	if _, err := Name(id); err != nil {
		t.Fatal(err)
	}
	return id
}

func pgConnect(t *testing.T, dsn string) (*pgx.Conn, error) {
	t.Helper()
	return pgx.Connect(context.Background(), dsn)
}

func exec1(t *testing.T, dsn string, stmts ...string) {
	t.Helper()
	conn, err := pgConnect(t, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	for _, s := range stmts {
		if _, err := conn.Exec(context.Background(), s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
}

func TestNameIsTheProjectID(t *testing.T) {
	if n, err := Name("0123456789abcdef0123456789abcdef"); err != nil || n != "p_0123456789abcdef0123456789abcdef" {
		t.Fatalf("%q %v", n, err)
	}
	for _, bad := range []string{"", "x", "../etc", "0123456789ABCDEF0123456789ABCDEF", "0123456789abcdef0123456789abcdef; drop"} {
		if _, err := Name(bad); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
}

func TestAdminURLErrorsNeverShowThePassword(t *testing.T) {
	for _, raw := range []string{"mysql://u:SeCrEt1@h/db", "postgres://:SeCrEt1@h/db", "postgres://h/db", "SeCrEt1"} {
		_, err := ParseAdmin(raw)
		if err == nil || strings.Contains(err.Error(), "SeCrEt1") {
			t.Fatalf("%q: %v", raw, err)
		}
	}
	_, err := Check(context.Background(), "postgres://u:SeCrEt1@127.0.0.1:1/db?sslmode=disable&connect_timeout=2")
	if err == nil || strings.Contains(err.Error(), "SeCrEt1") {
		t.Fatalf("unreachable cluster: %v", err)
	}
}

// adminVariants is the superuser admin and a CREATEDB CREATEROLE admin (the least the provisioner needs).
func adminVariants(t *testing.T) map[string]string {
	super := pgtest.Admin(t)
	u, _ := url.Parse(super)
	exec1(t, super, `DROP ROLE IF EXISTS vc_provisioner`, `CREATE ROLE vc_provisioner LOGIN CREATEDB CREATEROLE PASSWORD 'prov-pass-1'`)
	lim := *u
	lim.User = url.UserPassword("vc_provisioner", "prov-pass-1")
	return map[string]string{"superuser": super, "createdb+createrole": lim.String()}
}

func TestProvisionGivesEachProjectItsOwnDatabaseAndNothingElse(t *testing.T) {
	ctx := context.Background()
	for label, admin := range adminVariants(t) {
		t.Run(label, func(t *testing.T) {
			if _, err := Check(ctx, admin); err != nil {
				t.Fatal(err)
			}
			a, b := newID(t, "a1"), newID(t, "b2")
			for _, id := range []string{a, b} {
				_ = Drop(ctx, admin, id)
			}
			dsnA, err := Provision(ctx, admin, a)
			if err != nil {
				t.Fatal(err)
			}
			dsnB, err := Provision(ctx, admin, b)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := Provision(ctx, admin, a); err == nil {
				t.Fatal("a second Provision of the same project succeeded")
			}
			ua, _ := url.Parse(dsnA)
			if ua.User.Username() != "p_"+a || ua.Path != "/p_"+a || ua.Query().Get("sslmode") == "" {
				t.Fatalf("project URL shape: %s@%s%s", ua.User.Username(), ua.Host, ua.Path)
			}
			conn, err := pgConnect(t, dsnA)
			if err != nil {
				t.Fatal(err)
			}
			var super, createdb, createrole bool
			if err := conn.QueryRow(ctx, `select rolsuper, rolcreatedb, rolcreaterole from pg_roles where rolname = current_user`).Scan(&super, &createdb, &createrole); err != nil {
				t.Fatal(err)
			}
			if super || createdb || createrole {
				t.Fatalf("project role privileges: super %v createdb %v createrole %v", super, createdb, createrole)
			}
			if _, err := conn.Exec(ctx, `CREATE TABLE t (id text primary key)`); err != nil {
				t.Fatalf("the project cannot create its tables: %v", err)
			}
			if _, err := conn.Exec(ctx, `CREATE DATABASE p_other`); err == nil {
				t.Fatal("the project role created a database")
			}
			if _, err := conn.Exec(ctx, `CREATE ROLE p_other`); err == nil {
				t.Fatal("the project role created a role")
			}
			conn.Close(ctx)
			// A's role cannot open B's database.
			cross, _ := url.Parse(dsnB)
			pa, _ := ua.User.Password()
			cross.User = url.UserPassword("p_"+a, pa)
			if c, err := pgConnect(t, cross.String()); err == nil {
				c.Close(ctx)
				t.Fatal("project A connected to project B's database")
			}
			for _, id := range []string{a, b} {
				if err := Drop(ctx, admin, id); err != nil {
					t.Fatal(err)
				}
				if db, role, err := Exists(ctx, admin, id); err != nil || db || role {
					t.Fatalf("after Drop: db %v role %v %v", db, role, err)
				}
			}
			if err := Drop(ctx, admin, a); err != nil {
				t.Fatalf("Drop of nothing: %v", err)
			}
		})
	}
}

// fixture is a starter-like SQLite file: a parent and a child table with a foreign key, sessions and migrations,
// in WAL mode with rows still in the WAL.
func fixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "database.sqlite")
	db, err := sql.Open("sqlite", "file:"+p)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, s := range []string{
		`PRAGMA journal_mode=WAL`,
		`CREATE TABLE migrations (id integer primary key autoincrement, migration text, batch integer)`,
		`CREATE TABLE categories (id text primary key, name text, slug text unique, created_at text, updated_at text)`,
		`CREATE TABLE posts (id text primary key, title text, slug text unique, body_md text default '', category_id text references categories(id), featured bigint default 0, published_at text, created_at text, updated_at text)`,
		`CREATE TABLE sessions (id text primary key, payload text)`,
		`INSERT INTO migrations (migration, batch) VALUES ('0001_a', 1), ('0002_b', 1)`,
		`INSERT INTO categories VALUES ('01CAT', 'Go', 'go', '2026-12-04T00:00:00Z', '2026-12-04T00:00:00Z')`,
		`INSERT INTO posts VALUES ('01P1', 'One', 'one', '# One', '01CAT', 1, '2026-12-04T00:00:00Z', '2026-12-04T00:00:00Z', '2026-12-04T00:00:00Z')`,
		`INSERT INTO posts VALUES ('01P2', 'Two', 'two', 'it''s "quoted"', NULL, 0, NULL, '2026-12-04T00:00:00Z', '2026-12-04T00:00:00Z')`,
		`INSERT INTO sessions VALUES ('s1', 'x')`,
	} {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	return p
}

// pgSchema is what the starter's migrate would create on PostgreSQL for the fixture.
var pgSchema = []string{
	`CREATE TABLE migrations (id bigserial primary key, migration text, batch bigint)`,
	`INSERT INTO migrations (migration, batch) VALUES ('0001_a', 1), ('0002_b', 1)`,
	`CREATE TABLE categories (id text primary key, name text, slug text unique, created_at text, updated_at text)`,
	`CREATE TABLE posts (id text primary key, title text, slug text unique, body_md text default '', category_id text references categories(id), featured bigint default 0, published_at text, created_at text, updated_at text)`,
	`CREATE TABLE sessions (id text primary key, payload text)`,
}

func TestBackupCopyVerify(t *testing.T) {
	ctx := context.Background()
	admin := pgtest.Admin(t)
	id := newID(t, "c3")
	_ = Drop(ctx, admin, id)
	t.Cleanup(func() { _ = Drop(context.Background(), admin, id) })
	src := fixture(t)
	before, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "backup", "database.sqlite")
	m, err := Backup(ctx, src, dst)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int64{"migrations": 2, "categories": 1, "posts": 2, "sessions": 1}
	for _, tc := range m.Tables {
		if want[tc.Name] != tc.Rows {
			t.Fatalf("manifest %s: %d rows, want %d", tc.Name, tc.Rows, want[tc.Name])
		}
	}
	if m.Migrations != 2 || m.LastMigration != "0002_b" || m.SHA256 == "" || m.Rows() != 3 || len(m.Copied()) != 2 {
		t.Fatalf("manifest: %+v", m)
	}
	if after, _ := os.ReadFile(src); string(after) != string(before) {
		t.Fatal("the backup changed the SQLite file")
	}
	if _, err := Backup(ctx, src, dst); err == nil {
		t.Fatal("a backup overwrote an existing one")
	}
	dsn, err := Provision(ctx, admin, id)
	if err != nil {
		t.Fatal(err)
	}
	exec1(t, dsn, pgSchema...)
	var copied []string
	if err := Copy(ctx, dst, dsn, m, func(table string, n int64) { copied = append(copied, table) }); err != nil {
		t.Fatal(err)
	}
	if strings.Join(copied, ",") != "categories,posts" {
		t.Fatalf("copied %v (sessions and migrations are not copied; parents first)", copied)
	}
	bad, err := Verify(ctx, dst, dsn, m)
	if err != nil || len(bad) != 0 {
		t.Fatalf("verify: %v %v", bad, err)
	}
	conn, err := pgConnect(t, dsn)
	if err != nil {
		t.Fatal(err)
	}
	var body string
	var featured int64
	var cat *string
	if err := conn.QueryRow(ctx, `select body_md, featured, category_id from posts where id = '01P2'`).Scan(&body, &featured, &cat); err != nil {
		t.Fatal(err)
	}
	if body != `it's "quoted"` || featured != 0 || cat != nil {
		t.Fatalf("row values: %q %d %v", body, featured, cat)
	}
	if _, err := conn.Exec(ctx, `insert into categories values ('01X', 'x', 'x', '', '')`); err != nil {
		t.Fatal(err)
	}
	conn.Close(ctx)
	bad, err = Verify(ctx, dst, dsn, m)
	if err != nil || len(bad) != 1 || bad[0].Table != "categories" || bad[0].Want != 1 || bad[0].Got != 2 {
		t.Fatalf("verify after an extra row: %v %v", bad, err)
	}
}

func TestCopyIsAllOrNothing(t *testing.T) {
	ctx := context.Background()
	admin := pgtest.Admin(t)
	id := newID(t, "d4")
	_ = Drop(ctx, admin, id)
	t.Cleanup(func() { _ = Drop(context.Background(), admin, id) })
	src := fixture(t)
	dst := filepath.Join(t.TempDir(), "database.sqlite")
	m, err := Backup(ctx, src, dst)
	if err != nil {
		t.Fatal(err)
	}
	dsn, err := Provision(ctx, admin, id)
	if err != nil {
		t.Fatal(err)
	}
	// posts is missing on PostgreSQL: categories must not stay half copied.
	exec1(t, dsn, pgSchema[0], pgSchema[1], pgSchema[2])
	if err := Copy(ctx, dst, dsn, m, nil); err == nil || !strings.Contains(err.Error(), "posts") {
		t.Fatalf("copy with a missing table: %v", err)
	}
	conn, err := pgConnect(t, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var n int
	if err := conn.QueryRow(ctx, `select count(*) from categories`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("categories after a failed copy: %d %v", n, err)
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if err := Copy(cctx, dst, dsn, m, nil); err == nil {
		t.Fatal("a cancelled copy succeeded")
	}
}

func TestSecretsAreOwnerOnlyFiles(t *testing.T) {
	dir := t.TempDir()
	s := Secrets{Dir: filepath.Join(dir, "managed")}
	id := newID(t, "e5")
	if v, err := s.Get(id); err != nil || v != "" {
		t.Fatalf("empty: %q %v", v, err)
	}
	if err := s.Put(id, "postgres://p:x@127.0.0.1:5432/p?sslmode=disable"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(s.Dir, id+".url"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("mode: %v %v", info, err)
	}
	if v, _ := s.Get(id); !strings.HasPrefix(v, "postgres://") {
		t.Fatalf("get: %q", v)
	}
	if err := s.Forget(id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.file("../x"); err == nil {
		t.Fatal("a path id was accepted")
	}
	af := AdminFile(dir)
	if err := StoreAdmin(af, "not a url"); err == nil {
		t.Fatal("stored a bad admin URL")
	}
	if err := StoreAdmin(af, "postgres://a:b@127.0.0.1:5432/postgres"); err != nil {
		t.Fatal(err)
	}
	if v, err := LoadAdmin(af); err != nil || v == "" {
		t.Fatalf("load: %v", err)
	}
	_ = os.Chmod(af, 0o644)
	if _, err := LoadAdmin(af); err == nil {
		t.Fatal("a world-readable admin file was used")
	}
}
