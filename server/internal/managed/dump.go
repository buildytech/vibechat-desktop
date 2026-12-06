package managed

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Dumps of a managed project's database (phase 7, ADR 0017): a gzip tar with manifest.json, one CSV per table
// (COPY ... TO STDOUT) and the site's uploaded images under media/. Written and read with the project's own role
// (no pg_dump binary, no superuser): the schema is the starter's migrations, so a dump carries rows only and is
// restored into a database migrated by the same or a newer starter. sessions are never dumped; migrations are
// listed but never restored (the target keeps its own).

// DumpFormat names the archive layout.
const DumpFormat = "buildy-managed-dump/1"

// Tables a reset keeps: the schema version, the site's API tokens (agents stay connected) and its admin accounts.
var resetKeeps = []string{MigrationsTable, "api_tokens", "admin_users"}

// DumpTable is one table of a dump.
type DumpTable struct {
	Name    string   `json:"name"`
	Columns []string `json:"columns"`
	Rows    int64    `json:"rows"`
}

// DumpManifest is manifest.json.
type DumpManifest struct {
	Format        string      `json:"format"`
	CreatedAt     string      `json:"createdAt"`
	Reason        string      `json:"reason,omitempty"`
	Migrations    int64       `json:"migrations"`
	LastMigration string      `json:"lastMigration,omitempty"`
	Tables        []DumpTable `json:"tables"`
	Media         int         `json:"media"`
	MediaBytes    int64       `json:"mediaBytes"`
}

// Rows is the number of rows over all tables.
func (m DumpManifest) Rows() int64 {
	var n int64
	for _, t := range m.Tables {
		n += t.Rows
	}
	return n
}

const (
	dumpMaxMedia     = 2 << 30
	dumpMaxTableCSV  = 1 << 30
	dumpMaxManifest  = 4 << 20
	dumpMaxMediaFile = 64 << 20
)

var (
	tableNameRe = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)
	mediaNameRe = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z_.-]{0,119}$`)
)

// appTables answers the tables of the current schema, parents before children (foreign keys), cycles by name.
func appTables(ctx context.Context, conn *pgx.Conn) ([]string, error) {
	rows, err := conn.Query(ctx, `SELECT table_name FROM information_schema.tables WHERE table_schema = current_schema() AND table_type = 'BASE TABLE' ORDER BY table_name`)
	if err != nil {
		return nil, err
	}
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			rows.Close()
			return nil, err
		}
		if tableNameRe.MatchString(n) {
			names = append(names, n)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	deps := map[string][]string{}
	frows, err := conn.Query(ctx, `SELECT c.conrelid::regclass::text, c.confrelid::regclass::text FROM pg_constraint c
		JOIN pg_namespace n ON n.oid = c.connamespace WHERE c.contype = 'f' AND n.nspname = current_schema()`)
	if err != nil {
		return nil, err
	}
	for frows.Next() {
		var child, parent string
		if err := frows.Scan(&child, &parent); err != nil {
			frows.Close()
			return nil, err
		}
		child, parent = strings.Trim(child, `"`), strings.Trim(parent, `"`)
		if child != parent {
			deps[child] = append(deps[child], parent)
		}
	}
	frows.Close()
	if err := frows.Err(); err != nil {
		return nil, err
	}
	return topo(names, deps), nil
}

// topo orders names so every table comes after the tables it references (stable by name; a cycle keeps name order).
func topo(names []string, deps map[string][]string) []string {
	done := map[string]bool{}
	visiting := map[string]bool{}
	known := map[string]bool{}
	for _, n := range names {
		known[n] = true
	}
	var out []string
	var visit func(string)
	visit = func(n string) {
		if done[n] || visiting[n] {
			return
		}
		visiting[n] = true
		ps := slices.Clone(deps[n])
		sort.Strings(ps)
		for _, p := range ps {
			if known[p] {
				visit(p)
			}
		}
		visiting[n] = false
		done[n] = true
		out = append(out, n)
	}
	for _, n := range names {
		visit(n)
	}
	return out
}

func columnNames(ctx context.Context, conn *pgx.Conn, table string) ([]string, error) {
	cols, err := pgColumns(ctx, conn, table)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(cols))
	for _, c := range cols {
		out = append(out, c.name)
	}
	return out, nil
}

func quoteList(cols []string) string {
	q := make([]string, len(cols))
	for i, c := range cols {
		q[i] = quoteIdent(c)
	}
	return strings.Join(q, ", ")
}

// Dump writes the database at dsn (and the images in mediaDir, when there is one) to w.
func Dump(ctx context.Context, dsn string, media *os.Root, reason string, w io.Writer) (DumpManifest, error) {
	m := DumpManifest{Format: DumpFormat, CreatedAt: time.Now().UTC().Format(time.RFC3339), Reason: reason, Tables: []DumpTable{}}
	conn, err := connect(ctx, dsn)
	if err != nil {
		return m, err
	}
	defer conn.Close(context.Background())
	// One snapshot for every table.
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return m, errors.New("could not start a read snapshot: " + scrub(err.Error(), dsn))
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	tables, err := appTables(ctx, conn)
	if err != nil {
		return m, fmt.Errorf("could not list the tables: %s", scrub(err.Error(), dsn))
	}
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	now := time.Now()
	for _, t := range tables {
		if t == SessionsTable {
			continue
		}
		cols, err := columnNames(ctx, conn, t)
		if err != nil {
			return m, err
		}
		var buf bytes.Buffer
		tag, err := conn.PgConn().CopyTo(ctx, &buf, fmt.Sprintf("COPY (SELECT %s FROM %s) TO STDOUT WITH (FORMAT csv)", quoteList(cols), quoteIdent(t)))
		if err != nil {
			return m, fmt.Errorf("could not read %s: %s", t, scrub(err.Error(), dsn))
		}
		if err := tarFile(tw, "tables/"+t+".csv", buf.Bytes(), now); err != nil {
			return m, err
		}
		m.Tables = append(m.Tables, DumpTable{Name: t, Columns: cols, Rows: tag.RowsAffected()})
		if t == MigrationsTable {
			m.Migrations = tag.RowsAffected()
			_ = conn.QueryRow(ctx, `SELECT migration FROM migrations ORDER BY id DESC LIMIT 1`).Scan(&m.LastMigration)
		}
	}
	if media != nil {
		entries, err := fs.ReadDir(media.FS(), ".")
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return m, err
		}
		for _, e := range entries {
			if !e.Type().IsRegular() || !mediaNameRe.MatchString(e.Name()) {
				continue
			}
			raw, err := media.ReadFile(e.Name())
			if err != nil {
				return m, err
			}
			if m.MediaBytes += int64(len(raw)); m.MediaBytes > dumpMaxMedia {
				return m, errors.New("the site's images are larger than 2 GB: not dumped")
			}
			if err := tarFile(tw, "media/"+e.Name(), raw, now); err != nil {
				return m, err
			}
			m.Media++
		}
	}
	man, _ := json.MarshalIndent(m, "", " ")
	if err := tarFile(tw, "manifest.json", man, now); err != nil {
		return m, err
	}
	if err := tw.Close(); err != nil {
		return m, err
	}
	return m, gz.Close()
}

func tarFile(tw *tar.Writer, name string, data []byte, at time.Time) error {
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(data)), ModTime: at, Typeflag: tar.TypeReg}); err != nil {
		return err
	}
	_, err := tw.Write(data)
	return err
}

// ReadDump reads an archive: its manifest, the CSV of each table and the images. Anything else, an unknown format,
// a path outside tables/ and media/ or a file over its limit is refused.
func ReadDump(r io.Reader) (DumpManifest, map[string][]byte, map[string][]byte, error) {
	var m DumpManifest
	tables, media := map[string][]byte{}, map[string][]byte{}
	gz, err := gzip.NewReader(r)
	if err != nil {
		return m, nil, nil, errors.New("not a dump: not gzip")
	}
	tr := tar.NewReader(gz)
	var manifest []byte
	var total int64
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return m, nil, nil, errors.New("not a dump: " + err.Error())
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		name := path.Clean(h.Name)
		limit := int64(dumpMaxTableCSV)
		switch {
		case name == "manifest.json":
			limit = dumpMaxManifest
		case strings.HasPrefix(name, "media/") && mediaNameRe.MatchString(strings.TrimPrefix(name, "media/")):
			limit = dumpMaxMediaFile
		case strings.HasPrefix(name, "tables/") && strings.HasSuffix(name, ".csv") && tableNameRe.MatchString(strings.TrimSuffix(strings.TrimPrefix(name, "tables/"), ".csv")):
		default:
			return m, nil, nil, fmt.Errorf("not a dump: unexpected file %q", h.Name)
		}
		if h.Size > limit {
			return m, nil, nil, fmt.Errorf("dump file %s is too large", name)
		}
		if total += h.Size; total > dumpMaxMedia+dumpMaxTableCSV {
			return m, nil, nil, errors.New("the dump is too large")
		}
		raw, err := io.ReadAll(io.LimitReader(tr, limit+1))
		if err != nil {
			return m, nil, nil, err
		}
		switch {
		case name == "manifest.json":
			manifest = raw
		case strings.HasPrefix(name, "media/"):
			media[strings.TrimPrefix(name, "media/")] = raw
		default:
			tables[strings.TrimSuffix(strings.TrimPrefix(name, "tables/"), ".csv")] = raw
		}
	}
	if manifest == nil {
		return m, nil, nil, errors.New("not a dump: no manifest.json")
	}
	if err := json.Unmarshal(manifest, &m); err != nil || m.Format != DumpFormat {
		return m, nil, nil, fmt.Errorf("not a dump of this kind (want %s)", DumpFormat)
	}
	for _, t := range m.Tables {
		if !tableNameRe.MatchString(t.Name) {
			return m, nil, nil, fmt.Errorf("bad table name %q", t.Name)
		}
		if _, ok := tables[t.Name]; !ok {
			return m, nil, nil, fmt.Errorf("the dump has no rows file for %s", t.Name)
		}
	}
	return m, tables, media, nil
}

// Restore replaces every row of the database at dsn with the dump's, in one transaction: all tables but migrations
// are emptied, the dump's tables are copied back parents first (columns the target no longer has are refused; new
// columns take their defaults), and serial sequences move past the restored ids. The images are written to media
// (existing names are replaced, others kept).
func Restore(ctx context.Context, dsn string, r io.Reader, media *os.Root) (DumpManifest, error) {
	m, tables, files, err := ReadDump(r)
	if err != nil {
		return m, err
	}
	conn, err := connect(ctx, dsn)
	if err != nil {
		return m, err
	}
	defer conn.Close(context.Background())
	order, err := appTables(ctx, conn)
	if err != nil {
		return m, fmt.Errorf("could not list the tables: %s", scrub(err.Error(), dsn))
	}
	have := map[string][]string{}
	for _, t := range order {
		cols, err := columnNames(ctx, conn, t)
		if err != nil {
			return m, err
		}
		have[t] = cols
	}
	byName := map[string]DumpTable{}
	for _, t := range m.Tables {
		if t.Name == MigrationsTable || t.Name == SessionsTable {
			continue
		}
		cols, ok := have[t.Name]
		if !ok {
			return m, fmt.Errorf("the dump has table %s, which this site does not: restore it into the starter it came from", t.Name)
		}
		for _, c := range t.Columns {
			if !slices.Contains(cols, c) {
				return m, fmt.Errorf("the dump has column %s.%s, which this site does not", t.Name, c)
			}
		}
		byName[t.Name] = t
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		return m, err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var wipe []string
	for _, t := range order {
		if t != MigrationsTable {
			wipe = append(wipe, quoteIdent(t))
		}
	}
	if len(wipe) > 0 {
		if _, err := tx.Exec(ctx, "TRUNCATE "+strings.Join(wipe, ", ")+" CASCADE"); err != nil {
			return m, fmt.Errorf("could not empty the tables: %s", scrub(err.Error(), dsn))
		}
	}
	for _, t := range order {
		dt, ok := byName[t]
		if !ok || len(dt.Columns) == 0 {
			continue
		}
		tag, err := tx.Conn().PgConn().CopyFrom(ctx, bytes.NewReader(tables[t]),
			fmt.Sprintf("COPY %s (%s) FROM STDIN WITH (FORMAT csv)", quoteIdent(t), quoteList(dt.Columns)))
		if err != nil {
			return m, fmt.Errorf("could not restore %s: %s", t, scrub(err.Error(), dsn))
		}
		if tag.RowsAffected() != dt.Rows {
			return m, fmt.Errorf("%s: restored %d rows, the dump has %d", t, tag.RowsAffected(), dt.Rows)
		}
		for _, c := range have[t] {
			var seq *string
			if err := tx.QueryRow(ctx, `SELECT pg_get_serial_sequence($1, $2)`, quoteIdent(t), c).Scan(&seq); err != nil || seq == nil {
				continue
			}
			q := fmt.Sprintf(`SELECT setval($1, COALESCE((SELECT MAX(%s) FROM %s), 0) + 1, false)`, quoteIdent(c), quoteIdent(t))
			if _, err := tx.Exec(ctx, q, *seq); err != nil {
				return m, fmt.Errorf("could not move the id sequence of %s: %s", t, scrub(err.Error(), dsn))
			}
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return m, fmt.Errorf("could not commit the restore: %s", scrub(err.Error(), dsn))
	}
	if media != nil {
		for name, raw := range files {
			if err := media.WriteFile(name, raw, 0o644); err != nil {
				return m, fmt.Errorf("the rows are restored, but image %s could not be written: %v", name, err)
			}
		}
	}
	return m, nil
}

// Wipe empties every table but the ones a reset keeps (migrations, the site's API tokens, its admin accounts), so
// the starter's db:seed fills them again. It answers the number of rows removed.
func Wipe(ctx context.Context, dsn string) (int64, error) {
	conn, err := connect(ctx, dsn)
	if err != nil {
		return 0, err
	}
	defer conn.Close(context.Background())
	order, err := appTables(ctx, conn)
	if err != nil {
		return 0, fmt.Errorf("could not list the tables: %s", scrub(err.Error(), dsn))
	}
	var wipe []string
	var removed int64
	for _, t := range order {
		if slices.Contains(resetKeeps, t) {
			continue
		}
		var n int64
		if err := conn.QueryRow(ctx, "SELECT COUNT(*) FROM "+quoteIdent(t)).Scan(&n); err == nil {
			removed += n
		}
		wipe = append(wipe, quoteIdent(t))
	}
	if len(wipe) == 0 {
		return 0, nil
	}
	if _, err := conn.Exec(ctx, "TRUNCATE "+strings.Join(wipe, ", ")+" RESTART IDENTITY"); err != nil {
		return 0, fmt.Errorf("could not empty the tables: %s", scrub(err.Error(), dsn))
	}
	return removed, nil
}
