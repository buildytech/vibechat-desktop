// Package pgtest gives tests a PostgreSQL cluster admin URL: VIBECHAT_TEST_POSTGRES_ADMIN_URL when it is set (CI's
// postgres service), else a throwaway cluster started with the local initdb/pg_ctl on 127.0.0.1 and a free port
// (removed when the test binary ends). Without either the test is skipped.
package pgtest

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/buildytech/vibechat-desktop/server/internal/procgroup"
)

// EnvAdmin names an existing cluster's admin URL (superuser, or CREATEDB and CREATEROLE).
const EnvAdmin = "VIBECHAT_TEST_POSTGRES_ADMIN_URL"

var (
	once    sync.Once
	admin   string
	why     string
	cleanup func()
)

func pgBin(name string) string {
	if p, err := exec.LookPath(name); err == nil {
		return p
	}
	matches, _ := filepath.Glob("/usr/lib/postgresql/*/bin/" + name)
	sort.Strings(matches)
	if len(matches) > 0 {
		return matches[len(matches)-1]
	}
	return ""
}

func freePort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port, nil
}

func start() {
	if v := os.Getenv(EnvAdmin); v != "" {
		admin = v
		return
	}
	initdb, pgctl := pgBin("initdb"), pgBin("pg_ctl")
	if initdb == "" || pgctl == "" {
		why = "no PostgreSQL: set " + EnvAdmin + " or install the server (initdb, pg_ctl)"
		return
	}
	if os.Geteuid() == 0 {
		why = "initdb does not run as root: set " + EnvAdmin
		return
	}
	dir, err := os.MkdirTemp("", "vcpg")
	if err != nil {
		why = err.Error()
		return
	}
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	pass := hex.EncodeToString(b)
	pwfile := filepath.Join(dir, "pw")
	if err := os.WriteFile(pwfile, []byte(pass+"\n"), 0o600); err != nil {
		why = err.Error()
		return
	}
	data := filepath.Join(dir, "data")
	if out, err := procgroup.Command(initdb, "-D", data, "-U", "vcadmin", "--auth=scram-sha-256", "--pwfile="+pwfile, "-E", "UTF8").CombinedOutput(); err != nil {
		why = fmt.Sprintf("initdb: %v %s", err, out)
		return
	}
	port, err := freePort()
	if err != nil {
		why = err.Error()
		return
	}
	opts := fmt.Sprintf("-p %d -k %s -c listen_addresses=127.0.0.1 -c fsync=off", port, dir)
	if out, err := procgroup.Command(pgctl, "-D", data, "-o", opts, "-l", filepath.Join(dir, "log"), "-w", "-t", "60", "start").CombinedOutput(); err != nil {
		why = fmt.Sprintf("pg_ctl start: %v %s", err, out)
		return
	}
	cleanup = func() {
		_ = procgroup.Command(pgctl, "-D", data, "-m", "immediate", "stop").Run()
		_ = os.RemoveAll(dir)
	}
	u := url.URL{Scheme: "postgres", User: url.UserPassword("vcadmin", pass), Host: "127.0.0.1:" + strconv.Itoa(port), Path: "/postgres", RawQuery: "sslmode=disable"}
	admin = u.String()
	time.Sleep(100 * time.Millisecond)
}

// Admin answers the cluster admin URL, or skips t.
func Admin(t testing.TB) string {
	t.Helper()
	once.Do(start)
	if admin == "" {
		t.Skip(why)
	}
	return admin
}

// Main runs the tests and stops the throwaway cluster: call it from TestMain.
func Main(m interface{ Run() int }) int {
	code := m.Run()
	if cleanup != nil {
		cleanup()
	}
	return code
}
