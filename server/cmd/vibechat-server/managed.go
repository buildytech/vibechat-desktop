package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/buildytech/vibechat-desktop/server/internal/host"
	"github.com/buildytech/vibechat-desktop/server/internal/managed"
)

// envPostgresAdmin may hand the cluster admin URL to `serve` once (e.g. from a systemd credential); it is stored in
// the data folder and removed from the environment, which the agent bridge inherits (ADR 0017).
const envPostgresAdmin = "VIBECHAT_POSTGRES_ADMIN_URL"

func (p paths) postgresAdmin() string { return managed.AdminFile(p.data) }

// managedOptions wires managed mode: the admin URL lives in <data>/secrets/postgres-admin-url (0600) and each managed
// project's own URL in <data>/secrets/managed/<id>.url; neither is ever in the environment of the server's children.
func managedOptions(p paths) *host.ManagedOptions {
	if v, ok := os.LookupEnv(envPostgresAdmin); ok {
		_ = os.Unsetenv(envPostgresAdmin)
		if strings.TrimSpace(v) != "" {
			if err := managed.StoreAdmin(p.postgresAdmin(), v); err != nil {
				log.Printf("managed: %s was not stored: %v", envPostgresAdmin, err)
			} else {
				_ = ownLikeData(p.data, p.postgresAdmin())
				log.Printf("managed: stored the cluster admin URL from %s in %s", envPostgresAdmin, p.postgresAdmin())
			}
		}
	}
	return &host.ManagedOptions{
		AdminURL: func() (string, error) { return managed.LoadAdmin(p.postgresAdmin()) },
		Secrets:  managed.Secrets{Dir: filepath.Join(p.data, "secrets", "managed")},
	}
}

// setPostgresAdmin reads the admin URL of the PostgreSQL cluster from stdin, checks it and stores it (0600). The URL
// is never echoed; the answer names the file only.
func setPostgresAdmin(p paths, stdin io.Reader, stderr io.Writer) int {
	fmt.Fprintln(stderr, "Paste the PostgreSQL admin URL (postgres://user:password@127.0.0.1:5432/postgres) and press Enter:")
	line, err := bufio.NewReader(stdin).ReadString('\n')
	if err != nil && line == "" {
		fmt.Fprintln(stderr, "set-postgres-admin: no URL read from stdin")
		return 1
	}
	v := strings.TrimSpace(line)
	if _, err := managed.ParseAdmin(v); err != nil {
		fmt.Fprintln(stderr, "set-postgres-admin:", err)
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	info, err := managed.Check(ctx, v)
	if err != nil {
		fmt.Fprintln(stderr, "set-postgres-admin:", err)
		return 1
	}
	if err := managed.StoreAdmin(p.postgresAdmin(), v); err != nil {
		fmt.Fprintln(stderr, "set-postgres-admin:", err)
		return 1
	}
	if err := ownLikeData(p.data, p.postgresAdmin()); err != nil {
		fmt.Fprintln(stderr, "set-postgres-admin:", err)
		return 1
	}
	fmt.Fprintf(stderr, "PostgreSQL %s checked; stored on this server (%s, 0600). Restart is not needed.\n", info.Version, p.postgresAdmin())
	return 0
}

// managedCheck is the doctor line of managed mode.
func managedCheck(p paths) check {
	v, err := managed.LoadAdmin(p.postgresAdmin())
	if err != nil {
		return bad("managed", err.Error())
	}
	if v == "" {
		return ok("managed", "off (no PostgreSQL cluster; `vibechat-server set-postgres-admin` turns it on)")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	info, err := managed.Check(ctx, v)
	if err != nil {
		return bad("managed", err.Error())
	}
	return ok("managed", fmt.Sprintf("PostgreSQL %s at %s (admin URL in %s)", info.Version, info.Host, p.postgresAdmin()))
}
