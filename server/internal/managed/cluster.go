// Package managed is the host side of BuildY managed mode (ADR 0017): the shared PostgreSQL cluster of this server,
// one database and one role p_<project id> per switched project, and the SQLite → PostgreSQL copy of a project's
// rows (backup with a manifest, copy, verify).
//
// The cluster admin URL is used only here, for CREATE/DROP of databases and roles. It is never given to a project,
// a preview, the agent or the Studio, never logged and never put in argv. A project's own URL (its role and
// password) is kept by the host in a 0600 file outside the project and reaches the site only through the preview's
// process environment.
package managed

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

var projectIDRe = regexp.MustCompile(`^[0-9a-f]{32}$`)

// Name is the database and role name of a project: p_<id> (the host's 32-hex project id).
func Name(projectID string) (string, error) {
	if !projectIDRe.MatchString(projectID) {
		return "", fmt.Errorf("managed mode: %q is not a host project id", projectID)
	}
	return "p_" + projectID, nil
}

// ParseAdmin checks an admin URL: postgres:// or postgresql://, a host and a user. It answers the URL as given.
func ParseAdmin(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Host == "" || u.User == nil || u.User.Username() == "" {
		// Never echo the value: it holds the admin password.
		return nil, errors.New("the PostgreSQL admin URL must look like postgres://user:password@127.0.0.1:5432/postgres")
	}
	return u, nil
}

func connect(ctx context.Context, raw string) (*pgx.Conn, error) {
	if _, err := ParseAdmin(raw); err != nil {
		return nil, err
	}
	cfg, err := pgx.ParseConfig(raw)
	if err != nil {
		return nil, errors.New("the PostgreSQL URL could not be parsed")
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	conn, err := pgx.ConnectConfig(cctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("could not connect to PostgreSQL at %s: %s", cfg.Host, scrub(err.Error(), raw))
	}
	return conn, nil
}

// scrub removes a URL and its password from an error text.
func scrub(s, raw string) string {
	if raw == "" {
		return s
	}
	s = strings.ReplaceAll(s, raw, "[postgres url]")
	if u, err := url.Parse(raw); err == nil && u.User != nil {
		if pw, ok := u.User.Password(); ok && pw != "" {
			s = strings.ReplaceAll(s, pw, "[redacted]")
		}
	}
	return s
}

// Info is what Check found about the cluster.
type Info struct {
	Version   string `json:"version"`
	Superuser bool   `json:"superuser"`
	Host      string `json:"host"`
}

// Check connects with the admin URL and checks that the role can create databases and roles (or is a superuser) on
// PostgreSQL 13 or newer (DROP DATABASE ... WITH (FORCE)).
func Check(ctx context.Context, admin string) (Info, error) {
	conn, err := connect(ctx, admin)
	if err != nil {
		return Info{}, err
	}
	defer conn.Close(context.Background())
	var info Info
	var num int
	var createdb, createrole bool
	if err := conn.QueryRow(ctx, `select current_setting('server_version'), current_setting('server_version_num')::int, r.rolsuper, r.rolcreatedb, r.rolcreaterole
		from pg_roles r where r.rolname = current_user`).Scan(&info.Version, &num, &info.Superuser, &createdb, &createrole); err != nil {
		return Info{}, fmt.Errorf("could not read the admin role: %s", scrub(err.Error(), admin))
	}
	info.Host = conn.Config().Host
	if num < 130000 {
		return info, fmt.Errorf("PostgreSQL %s is too old: managed mode needs 13 or newer (17 is tested)", info.Version)
	}
	if !info.Superuser && (!createdb || !createrole) {
		return info, errors.New("the admin role needs CREATEDB and CREATEROLE (or SUPERUSER) to provision project databases")
	}
	return info, nil
}

func quoteIdent(s string) string { return pgx.Identifier{s}.Sanitize() }

func password() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// ProjectURL is the project's own URL on the admin URL's host, port and sslmode (disable when the admin URL names none).
func ProjectURL(admin *url.URL, name, pass string) string {
	q := url.Values{}
	mode := admin.Query().Get("sslmode")
	if mode == "" {
		mode = "disable"
	}
	q.Set("sslmode", mode)
	u := url.URL{Scheme: "postgres", User: url.UserPassword(name, pass), Host: admin.Host, Path: "/" + name, RawQuery: q.Encode()}
	return u.String()
}

// Provision creates the role p_<id> (LOGIN with a new password, no SUPERUSER, CREATEDB, CREATEROLE, REPLICATION or
// BYPASSRLS) and the database p_<id> owned by it (UTF8, template0), revokes everything on the database from PUBLIC,
// and answers the project's URL. Leftovers of an earlier attempt must be dropped first (Drop): an existing role or
// database is an error.
func Provision(ctx context.Context, admin, projectID string) (string, error) {
	name, err := Name(projectID)
	if err != nil {
		return "", err
	}
	au, err := ParseAdmin(admin)
	if err != nil {
		return "", err
	}
	conn, err := connect(ctx, admin)
	if err != nil {
		return "", err
	}
	defer conn.Close(context.Background())
	pass, err := password()
	if err != nil {
		return "", err
	}
	id := quoteIdent(name)
	var super bool
	var num int
	if err := conn.QueryRow(ctx, `select rolsuper, current_setting('server_version_num')::int from pg_roles where rolname = current_user`).Scan(&super, &num); err != nil {
		return "", fmt.Errorf("could not read the admin role: %s", scrub(err.Error(), admin))
	}
	// The password is hex (no quoting issue); the statement is never logged.
	steps := []string{
		"CREATE ROLE " + id + " LOGIN PASSWORD '" + pass + "' NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS CONNECTION LIMIT 32",
	}
	switch {
	case super:
	case num >= 160000:
		// PostgreSQL 16+: the creating role administers the new role but is not a member; CREATE DATABASE ... OWNER
		// needs SET, and DROP DATABASE on rollback needs the owner's privileges (INHERIT).
		steps = append(steps, "GRANT "+id+" TO CURRENT_USER WITH INHERIT TRUE, SET TRUE")
	default:
		steps = append(steps, "GRANT "+id+" TO CURRENT_USER")
	}
	steps = append(steps,
		"CREATE DATABASE "+id+" OWNER "+id+" ENCODING 'UTF8' TEMPLATE template0",
		"REVOKE ALL ON DATABASE "+id+" FROM PUBLIC",
		"GRANT CONNECT, TEMPORARY ON DATABASE "+id+" TO "+id,
	)
	for _, s := range steps {
		if _, err := conn.Exec(ctx, s); err != nil {
			first, _, _ := strings.Cut(s, " PASSWORD")
			return "", fmt.Errorf("%s: %s", first, scrub(scrub(err.Error(), admin), pass))
		}
	}
	return ProjectURL(au, name, pass), nil
}

// Drop removes the database p_<id> (closing its connections) and the role p_<id>; nothing there is not an error.
func Drop(ctx context.Context, admin, projectID string) error {
	name, err := Name(projectID)
	if err != nil {
		return err
	}
	conn, err := connect(ctx, admin)
	if err != nil {
		return err
	}
	defer conn.Close(context.Background())
	id := quoteIdent(name)
	for _, s := range []string{"DROP DATABASE IF EXISTS " + id + " WITH (FORCE)", "DROP ROLE IF EXISTS " + id} {
		if _, err := conn.Exec(ctx, s); err != nil {
			return fmt.Errorf("%s: %s", s, scrub(err.Error(), admin))
		}
	}
	return nil
}

// Exists reports whether the database and the role p_<id> exist.
func Exists(ctx context.Context, admin, projectID string) (db, role bool, err error) {
	name, err := Name(projectID)
	if err != nil {
		return false, false, err
	}
	conn, err := connect(ctx, admin)
	if err != nil {
		return false, false, err
	}
	defer conn.Close(context.Background())
	err = conn.QueryRow(ctx, `select exists(select 1 from pg_database where datname = $1), exists(select 1 from pg_roles where rolname = $1)`, name).Scan(&db, &role)
	if err != nil {
		return false, false, errors.New(scrub(err.Error(), admin))
	}
	return db, role, nil
}
