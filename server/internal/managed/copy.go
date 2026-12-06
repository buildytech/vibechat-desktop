package managed

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	_ "modernc.org/sqlite" // database/sql driver "sqlite" (pure Go)
)

// Tables that are not copied: sessions are ephemeral (the site signs in again), migrations are written by the
// starter's own `migrate --force` on the new database (their count is checked instead).
const (
	SessionsTable   = "sessions"
	MigrationsTable = "migrations"
)

// TableCount is one table of the manifest, in creation order (parents before children).
type TableCount struct {
	Name string `json:"name"`
	Rows int64  `json:"rows"`
}

// Manifest describes a SQLite backup: the file, its checksum, every table's row count and the migrations it has.
type Manifest struct {
	CreatedAt  string       `json:"createdAt"`
	Source     string       `json:"source"`
	File       string       `json:"file"`
	SHA256     string       `json:"sha256"`
	Bytes      int64        `json:"bytes"`
	Tables     []TableCount `json:"tables"`
	Migrations int64        `json:"migrations"`
	// LastMigration is the newest migration name ("" when the table is missing).
	LastMigration string `json:"lastMigration"`
}

// Copied answers the tables the switch copies (all but sessions and migrations), in creation order.
func (m Manifest) Copied() []TableCount {
	var out []TableCount
	for _, t := range m.Tables {
		if t.Name != SessionsTable && t.Name != MigrationsTable {
			out = append(out, t)
		}
	}
	return out
}

// Rows is the number of rows the switch copies.
func (m Manifest) Rows() int64 {
	var n int64
	for _, t := range m.Copied() {
		n += t.Rows
	}
	return n
}

func openSQLite(path string, readOnly bool) (*sql.DB, error) {
	q := url.Values{}
	q.Add("_pragma", "busy_timeout(10000)")
	if readOnly {
		q.Set("mode", "ro")
	}
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path)+"?"+q.Encode())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

// Backup makes a consistent copy of the SQLite database src at dst (VACUUM INTO: an online backup that includes the
// WAL) and describes it. src is only read.
func Backup(ctx context.Context, src, dst string) (Manifest, error) {
	if info, err := os.Lstat(src); err != nil || !info.Mode().IsRegular() {
		return Manifest{}, fmt.Errorf("the project has no SQLite database at %s yet (start the preview once)", filepath.Base(src))
	}
	if _, err := os.Lstat(dst); err == nil {
		return Manifest{}, fmt.Errorf("the backup file %s already exists", dst)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return Manifest{}, err
	}
	db, err := openSQLite(src, true)
	if err != nil {
		return Manifest{}, err
	}
	_, err = db.ExecContext(ctx, `VACUUM INTO ?`, dst)
	db.Close()
	if err != nil {
		_ = os.Remove(dst)
		return Manifest{}, fmt.Errorf("SQLite backup: %v", err)
	}
	_ = os.Chmod(dst, 0o600)
	m, err := Describe(ctx, dst)
	if err != nil {
		_ = os.Remove(dst)
		return Manifest{}, err
	}
	m.Source = filepath.Base(src)
	return m, nil
}

// Describe reads a SQLite file: checksum, size, row counts per table in creation order, migrations.
func Describe(ctx context.Context, path string) (Manifest, error) {
	m := Manifest{CreatedAt: time.Now().UTC().Format(time.RFC3339), File: filepath.Base(path)}
	f, err := os.Open(path)
	if err != nil {
		return m, err
	}
	h := sha256.New()
	n, err := io.Copy(h, f)
	f.Close()
	if err != nil {
		return m, err
	}
	m.SHA256, m.Bytes = hex.EncodeToString(h.Sum(nil)), n
	db, err := openSQLite(path, true)
	if err != nil {
		return m, err
	}
	defer db.Close()
	tables, err := sqliteTables(ctx, db)
	if err != nil {
		return m, err
	}
	for _, t := range tables {
		var c int64
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM "`+t+`"`).Scan(&c); err != nil {
			return m, fmt.Errorf("count %s: %v", t, err)
		}
		m.Tables = append(m.Tables, TableCount{Name: t, Rows: c})
		if t == MigrationsTable {
			m.Migrations = c
			var last sql.NullString
			_ = db.QueryRowContext(ctx, `SELECT max(migration) FROM "migrations"`).Scan(&last)
			m.LastMigration = last.String
		}
	}
	return m, nil
}

// sqliteTables are the user tables in creation order (the migrations create parents before children).
func sqliteTables(ctx context.Context, db *sql.DB) ([]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY rowid`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		if strings.ContainsAny(n, "\"\x00") {
			return nil, fmt.Errorf("unsupported table name %q", n)
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

type pgColumn struct{ name, typ string }

func pgColumns(ctx context.Context, conn *pgx.Conn, table string) ([]pgColumn, error) {
	rows, err := conn.Query(ctx, `SELECT column_name, data_type FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = $1 ORDER BY ordinal_position`, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []pgColumn
	for rows.Next() {
		var c pgColumn
		if err := rows.Scan(&c.name, &c.typ); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func sqliteColumns(ctx context.Context, db *sql.DB, table string) (map[string]bool, error) {
	rows, err := db.QueryContext(ctx, `SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out[n] = true
	}
	return out, rows.Err()
}

// convert turns a SQLite value into what the PostgreSQL column takes.
func convert(v any, typ string) (any, error) {
	if v == nil {
		return nil, nil
	}
	if b, ok := v.([]byte); ok && typ != "bytea" {
		v = string(b)
	}
	switch typ {
	case "bigint", "integer", "smallint":
		switch x := v.(type) {
		case int64:
			return x, nil
		case float64:
			return int64(x), nil
		case bool:
			if x {
				return int64(1), nil
			}
			return int64(0), nil
		case string:
			return strconv.ParseInt(strings.TrimSpace(x), 10, 64)
		}
	case "double precision", "real", "numeric":
		switch x := v.(type) {
		case int64:
			return float64(x), nil
		case float64:
			return x, nil
		case string:
			return strconv.ParseFloat(strings.TrimSpace(x), 64)
		}
	case "boolean":
		switch x := v.(type) {
		case int64:
			return x != 0, nil
		case bool:
			return x, nil
		case string:
			return strconv.ParseBool(x)
		}
	case "bytea":
		if s, ok := v.(string); ok {
			return []byte(s), nil
		}
		return v, nil
	default:
		switch x := v.(type) {
		case string:
			return x, nil
		case int64:
			return strconv.FormatInt(x, 10), nil
		case float64:
			return strconv.FormatFloat(x, 'f', -1, 64), nil
		case bool:
			return strconv.FormatBool(x), nil
		case time.Time:
			return x.UTC().Format(time.RFC3339Nano), nil
		}
	}
	return nil, fmt.Errorf("value %T does not fit a %s column", v, typ)
}

// Progress is told about each copied table.
type Progress func(table string, rows int64)

// Copy copies the rows of every table in m.Copied() from the SQLite file src (the backup) into the project database
// dsn, in one transaction: on any error nothing is kept. The starter's migrations must have created the tables
// (an app table missing on PostgreSQL is an error); columns are matched by name.
func Copy(ctx context.Context, src, dsn string, m Manifest, progress Progress) error {
	db, err := openSQLite(src, true)
	if err != nil {
		return err
	}
	defer db.Close()
	conn, err := connect(ctx, dsn)
	if err != nil {
		return err
	}
	defer conn.Close(context.Background())
	tx, err := conn.Begin(ctx)
	if err != nil {
		return errors.New(scrub(err.Error(), dsn))
	}
	defer tx.Rollback(context.Background())
	for _, t := range m.Copied() {
		pcols, err := pgColumns(ctx, conn, t.Name)
		if err != nil {
			return fmt.Errorf("%s: %s", t.Name, scrub(err.Error(), dsn))
		}
		if len(pcols) == 0 {
			return fmt.Errorf("table %s is missing on PostgreSQL: the starter's migrations did not create it", t.Name)
		}
		scols, err := sqliteColumns(ctx, db, t.Name)
		if err != nil {
			return err
		}
		var cols []pgColumn
		for _, c := range pcols {
			if scols[c.name] {
				cols = append(cols, c)
			}
		}
		for n := range scols {
			if !slices.ContainsFunc(pcols, func(c pgColumn) bool { return c.name == n }) {
				return fmt.Errorf("column %s.%s is missing on PostgreSQL", t.Name, n)
			}
		}
		if t.Rows == 0 {
			if progress != nil {
				progress(t.Name, 0)
			}
			continue
		}
		names := make([]string, len(cols))
		quoted := make([]string, len(cols))
		for i, c := range cols {
			names[i], quoted[i] = c.name, `"`+strings.ReplaceAll(c.name, `"`, `""`)+`"`
		}
		rows, err := db.QueryContext(ctx, `SELECT `+strings.Join(quoted, ", ")+` FROM "`+t.Name+`"`)
		if err != nil {
			return fmt.Errorf("read %s: %v", t.Name, err)
		}
		var data [][]any
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				rows.Close()
				return fmt.Errorf("read %s: %v", t.Name, err)
			}
			for i, c := range cols {
				v, err := convert(vals[i], c.typ)
				if err != nil {
					rows.Close()
					return fmt.Errorf("%s.%s: %v", t.Name, c.name, err)
				}
				vals[i] = v
			}
			data = append(data, vals)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return fmt.Errorf("read %s: %v", t.Name, err)
		}
		n, err := tx.CopyFrom(ctx, pgx.Identifier{t.Name}, names, pgx.CopyFromRows(data))
		if err != nil {
			return fmt.Errorf("copy %s: %s", t.Name, scrub(err.Error(), dsn))
		}
		if progress != nil {
			progress(t.Name, n)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit: %s", scrub(err.Error(), dsn))
	}
	return nil
}

// Mismatch is one difference Verify found.
type Mismatch struct {
	Table string `json:"table"`
	Want  int64  `json:"want"`
	Got   int64  `json:"got"`
}

// Verify compares the project database with the manifest: the row count of every copied table, the number of
// migrations, and that a sample of ids of each table with an id column exists. It answers the differences.
func Verify(ctx context.Context, src, dsn string, m Manifest) ([]Mismatch, error) {
	conn, err := connect(ctx, dsn)
	if err != nil {
		return nil, err
	}
	defer conn.Close(context.Background())
	db, err := openSQLite(src, true)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	var bad []Mismatch
	check := func(table string, want int64) error {
		var got int64
		if err := conn.QueryRow(ctx, `SELECT count(*) FROM `+pgx.Identifier{table}.Sanitize()).Scan(&got); err != nil {
			return fmt.Errorf("count %s on PostgreSQL: %s", table, scrub(err.Error(), dsn))
		}
		if got != want {
			bad = append(bad, Mismatch{Table: table, Want: want, Got: got})
		}
		return nil
	}
	for _, t := range m.Copied() {
		if err := check(t.Name, t.Rows); err != nil {
			return nil, err
		}
	}
	// Every migration the SQLite database ran must have run on PostgreSQL too; PostgreSQL may have more (the
	// managed add-on's own tables, which exist only on a managed project's database).
	if slices.ContainsFunc(m.Tables, func(t TableCount) bool { return t.Name == MigrationsTable }) {
		rows, err := db.QueryContext(ctx, `SELECT migration FROM "migrations"`)
		if err != nil {
			return nil, err
		}
		var names []string
		for rows.Next() {
			var n string
			if rows.Scan(&n) == nil {
				names = append(names, n)
			}
		}
		rows.Close()
		var missing int64
		for _, n := range names {
			var ok bool
			if err := conn.QueryRow(ctx, `SELECT exists(SELECT 1 FROM "migrations" WHERE migration = $1)`, n).Scan(&ok); err != nil {
				return nil, fmt.Errorf("check migrations on PostgreSQL: %s", scrub(err.Error(), dsn))
			}
			if !ok {
				missing++
			}
		}
		if missing > 0 {
			bad = append(bad, Mismatch{Table: MigrationsTable + " (ran on SQLite, missing on PostgreSQL)", Want: 0, Got: missing})
		}
	}
	for _, t := range m.Copied() {
		cols, err := sqliteColumns(ctx, db, t.Name)
		if err != nil || !cols["id"] || t.Rows == 0 {
			continue
		}
		rows, err := db.QueryContext(ctx, `SELECT id FROM "`+t.Name+`" ORDER BY random() LIMIT 5`)
		if err != nil {
			return nil, err
		}
		var ids []string
		for rows.Next() {
			var id any
			if rows.Scan(&id) == nil {
				if b, ok := id.([]byte); ok {
					id = string(b)
				}
				ids = append(ids, fmt.Sprint(id))
			}
		}
		rows.Close()
		for _, id := range ids {
			var ok bool
			if err := conn.QueryRow(ctx, `SELECT exists(SELECT 1 FROM `+pgx.Identifier{t.Name}.Sanitize()+` WHERE id::text = $1)`, id).Scan(&ok); err != nil {
				return nil, fmt.Errorf("check %s ids: %s", t.Name, scrub(err.Error(), dsn))
			}
			if !ok {
				bad = append(bad, Mismatch{Table: t.Name + " (id " + id + ")", Want: 1, Got: 0})
			}
		}
	}
	return bad, nil
}
