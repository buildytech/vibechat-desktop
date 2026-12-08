package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"

	"github.com/buildytech/vibechat-desktop/server/internal/procgroup"
	"strings"
	"time"

	"github.com/buildytech/vibechat-desktop/server/internal/managed"
)

// adminRole is the cluster role ensure-postgres makes for the host: LOGIN, CREATEDB and CREATEROLE, no superuser
// (ADR 0017: the host creates and drops p_<id> databases and roles, nothing else).
const adminRole = "vibechat_admin"

// ensurePostgres turns managed mode on for a server with no cluster yet (root; the setup wizard runs it): the Debian
// PostgreSQL package (17 on Debian 13, listening on localhost only), the role vibechat_admin with a random password
// and its URL stored like `set-postgres-admin` does (0600, never printed). A server whose stored URL already answers
// is left as it is, so a second run (or one on a server set up by hand) changes nothing.
func ensurePostgres(p paths, stdout, stderr io.Writer) int {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	if v, err := managed.LoadAdmin(p.postgresAdmin()); err == nil && v != "" {
		cctx, ccancel := context.WithTimeout(ctx, 15*time.Second)
		info, err := managed.Check(cctx, v)
		ccancel()
		if err == nil {
			fmt.Fprintf(stdout, "ensure-postgres: managed mode is on (PostgreSQL %s at %s)\n", info.Version, info.Host)
			return 0
		}
		fmt.Fprintln(stderr, "ensure-postgres: the stored admin URL does not answer, making a new one:", err)
	}
	if os.Geteuid() != 0 {
		fmt.Fprintln(stderr, "ensure-postgres: run it as root (sudo vibechat-server ensure-postgres)")
		return 1
	}
	if err := postgresInstall(ctx, stdout); err != nil {
		fmt.Fprintln(stderr, "ensure-postgres:", err)
		return 1
	}
	pw, err := randomHex(24)
	if err != nil {
		fmt.Fprintln(stderr, "ensure-postgres:", err)
		return 1
	}
	if err := postgresRole(ctx, pw); err != nil {
		fmt.Fprintln(stderr, "ensure-postgres:", err)
		return 1
	}
	url := "postgres://" + adminRole + ":" + pw + "@127.0.0.1:5432/postgres?sslmode=disable"
	var info managed.Info
	for i := 0; ; i++ { // the cluster may still be starting after the package install
		cctx, ccancel := context.WithTimeout(ctx, 15*time.Second)
		info, err = managed.Check(cctx, url)
		ccancel()
		if err == nil || i >= 10 {
			break
		}
		time.Sleep(2 * time.Second)
	}
	if err != nil {
		fmt.Fprintln(stderr, "ensure-postgres:", err)
		return 1
	}
	if err := managed.StoreAdmin(p.postgresAdmin(), url); err != nil {
		fmt.Fprintln(stderr, "ensure-postgres:", err)
		return 1
	}
	if err := ownLikeData(p.data, p.postgresAdmin()); err != nil {
		fmt.Fprintln(stderr, "ensure-postgres:", err)
		return 1
	}
	fmt.Fprintf(stdout, "ensure-postgres: PostgreSQL %s on 127.0.0.1, role %s; admin URL stored in %s (0600). Managed mode is on, no restart needed.\n", info.Version, adminRole, p.postgresAdmin())
	return 0
}

func postgresInstall(ctx context.Context, out io.Writer) error {
	if _, err := exec.LookPath("pg_ctlcluster"); err != nil {
		fmt.Fprintln(out, "ensure-postgres: installing postgresql (apt-get)")
		for _, args := range [][]string{{"update", "-qq"}, {"install", "-y", "-qq", "postgresql"}} {
			cmd := procgroup.CommandContext(ctx, "apt-get", args...)
			cmd.Env = append(os.Environ(), "DEBIAN_FRONTEND=noninteractive")
			if b, err := cmd.CombinedOutput(); err != nil {
				return fmt.Errorf("apt-get %s: %v: %s", args[0], err, tail(string(b)))
			}
		}
	}
	for _, args := range [][]string{{"enable", "--now", "postgresql"}} {
		if b, err := procgroup.CommandContext(ctx, "systemctl", args...).CombinedOutput(); err != nil {
			return fmt.Errorf("systemctl %s: %v: %s", strings.Join(args, " "), err, tail(string(b)))
		}
	}
	return nil
}

// postgresRole creates or resets vibechat_admin through the local postgres superuser (peer auth). The password goes
// to psql on stdin, never in argv.
func postgresRole(ctx context.Context, pw string) error {
	// pw is hex (no quoting issue); the role is created or reset in one DO block.
	sql := fmt.Sprintf(`DO $$
BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = '%[1]s') THEN
    CREATE ROLE %[1]s LOGIN CREATEDB CREATEROLE PASSWORD '%[2]s';
  ELSE
    ALTER ROLE %[1]s LOGIN CREATEDB CREATEROLE NOSUPERUSER PASSWORD '%[2]s';
  END IF;
END $$;
`, adminRole, pw)
	var last error
	for i := 0; i < 15; i++ {
		cmd := procgroup.CommandContext(ctx, "runuser", "-u", "postgres", "--", "psql", "-X", "-q", "-v", "ON_ERROR_STOP=1", "-d", "postgres", "-f", "-")
		cmd.Stdin = strings.NewReader(sql)
		cmd.Dir = "/"
		b, err := cmd.CombinedOutput()
		if err == nil {
			return nil
		}
		last = fmt.Errorf("psql: %v: %s", err, tail(strings.ReplaceAll(string(b), pw, "***")))
		time.Sleep(2 * time.Second)
	}
	return last
}

func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", errors.New("no randomness for the password")
	}
	return hex.EncodeToString(b), nil
}

func tail(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 400 {
		s = s[len(s)-400:]
	}
	return s
}
