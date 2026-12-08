package host

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
	"time"

	"github.com/buildytech/vibechat-desktop/server/internal/managed/pgtest"
	"github.com/jackc/pgx/v5"

	"github.com/buildytech/vibechat-desktop/server/internal/managed"
	"github.com/buildytech/vibechat-desktop/server/internal/store"
)

// A managed site that is on and not stopped comes back after a server restart (boot pass) and on the first request
// that reaches the gateway (ReviveManaged); the owner's Stop keeps it down, the next ensure clears that.
func TestManagedSiteRevivesUnlessStopped(t *testing.T) {
	fp := &envPreview{}
	e := newEnv(t, pinnedSeam(t), false)
	g := miniTemplate
	g.ID, g.Name, g.Runner, g.Tool, g.Dev = "go", "Go (root main)", "go-templ", "go", []string{"{self}", "go-dev"}
	e.host.opts.Templates = append(e.host.opts.Templates, g)
	e.host.opts.Preview = fp
	e.host.opts.LookPath = func(string) (string, error) { return "/usr/bin/tool", nil }
	sec := managed.Secrets{Dir: t.TempDir()}
	e.host.opts.Managed = &ManagedOptions{AdminURL: func() (string, error) { return "", nil }, Secrets: sec}
	e.host.managed.smokeWait = 3 * time.Second
	id, _ := dataProject(t, e, "go")
	other, _ := dataProject(t, e, "go")
	if err := sec.Put(id, "postgres://p_x:pw@127.0.0.1/p_x"); err != nil {
		t.Fatal(err)
	}
	starts := func() int { fp.mu.Lock(); defer fp.mu.Unlock(); return len(fp.starts) }

	// Not managed: nothing to revive.
	if e.host.ReviveManaged(other) || starts() != 0 {
		t.Fatalf("an unmanaged project was started (%d)", starts())
	}
	if err := e.host.opts.Store.PutManaged(id, store.Managed{State: store.ManagedOn, Locale: "en"}); err != nil {
		t.Fatal(err)
	}
	// Boot pass and gateway both start it; the preview then reports ready.
	fp.status = func(n int) PreviewStatus {
		if n == 0 {
			return PreviewStatus{Status: "stopped"}
		}
		return PreviewStatus{Status: "running", Ready: true, URL: "http://site.test/"}
	}
	e.host.reviveAllManaged()
	if starts() != 1 {
		t.Fatalf("boot pass starts: %d", starts())
	}
	env := fp.lastEnv()
	found := false
	for _, kv := range env {
		if kv == "BUILDY_MANAGED=1" {
			found = true
		}
	}
	if !found {
		t.Fatalf("revived without the managed environment: %v", env)
	}
	// Already ready: no second start.
	if !e.host.ReviveManaged(id) || starts() != 1 {
		t.Fatalf("second revive started again (%d)", starts())
	}

	// The owner stops it: it stays down for the boot pass and the gateway.
	code, _ := call(t, e.host, "POST", "/projects/"+id+"/stop", map[string]any{})
	if code != 200 || !e.host.managedRecord(id).Stopped {
		t.Fatalf("stop: %d %+v", code, e.host.managedRecord(id))
	}
	fp.mu.Lock()
	fp.starts = nil
	fp.mu.Unlock()
	e.host.reviveAllManaged()
	if e.host.ReviveManaged(id) || starts() != 0 {
		t.Fatalf("a stopped site was revived (%d)", starts())
	}
	// Starting it again clears the intent.
	if code, out := call(t, e.host, "POST", "/projects/"+id+"/ensure", map[string]any{}); code != 200 || e.host.managedRecord(id).Stopped {
		t.Fatalf("ensure: %d %v %+v", code, out, e.host.managedRecord(id))
	}
	if rec := e.host.managedRecord(id); rec.State != store.ManagedOn {
		t.Fatalf("the record changed: %+v", rec)
	}
}

// A site the owner stopped starts on a request with one of its active tokens (WakeManaged): the token is checked in
// the site's database; a refused one starts nothing and puts the project on a short cooldown.
func TestStoppedManagedSiteWakesOnAnActiveToken(t *testing.T) {
	ctx := context.Background()
	admin := pgtest.Admin(t)
	fp := &envPreview{}
	e := newEnv(t, pinnedSeam(t), false)
	g := miniTemplate
	g.ID, g.Name, g.Runner, g.Tool, g.Dev = "go", "Go (root main)", "go-templ", "go", []string{"{self}", "go-dev"}
	e.host.opts.Templates = append(e.host.opts.Templates, g)
	e.host.opts.Preview = fp
	e.host.opts.LookPath = func(string) (string, error) { return "/usr/bin/tool", nil }
	sec := managed.Secrets{Dir: t.TempDir()}
	e.host.opts.Managed = &ManagedOptions{AdminURL: func() (string, error) { return admin, nil }, Secrets: sec}
	e.host.managed.smokeWait = 3 * time.Second
	id, _ := dataProject(t, e, "go")
	_ = managed.Drop(ctx, admin, id)
	dsn, err := managed.Provision(ctx, admin, id)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = managed.Drop(context.Background(), admin, id) })
	if err := sec.Put(id, dsn); err != nil {
		t.Fatal(err)
	}
	good := "bty_wakewakewa_" + strings.Repeat("k", 40)
	sum := sha256.Sum256([]byte(good))
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`CREATE TABLE api_tokens (id text primary key, name text, prefix text unique, token_hash text, scopes text, expires_at text, revoked_at text, last_used_at text, created_at text)`,
		`INSERT INTO api_tokens VALUES ('1','agent','bty_wakewakewa','` + hex.EncodeToString(sum[:]) + `','[]','2999-01-01T00:00:00Z',NULL,NULL,'x')`,
	} {
		if _, err := conn.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	_ = conn.Close(ctx)
	if err := e.host.opts.Store.PutManaged(id, store.Managed{State: store.ManagedOn, Locale: "en", Stopped: true}); err != nil {
		t.Fatal(err)
	}
	fp.status = func(n int) PreviewStatus {
		if n == 0 {
			return PreviewStatus{Status: "stopped"}
		}
		return PreviewStatus{Status: "running", Ready: true, URL: "http://site.test/"}
	}
	starts := func() int { fp.mu.Lock(); defer fp.mu.Unlock(); return len(fp.starts) }
	wakeRefused.Delete(id)

	bad := "bty_wakewakewa_" + strings.Repeat("z", 40)
	if e.host.WakeManaged(id, bad) || starts() != 0 || !e.host.managedRecord(id).Stopped {
		t.Fatalf("a wrong secret woke the site (%d)", starts())
	}
	// Cooldown: even the right token waits after a refusal.
	if e.host.WakeManaged(id, good) || starts() != 0 {
		t.Fatal("no cooldown after a refused token")
	}
	wakeRefused.Delete(id)
	if !e.host.WakeManaged(id, good) || starts() != 1 || e.host.managedRecord(id).Stopped {
		t.Fatalf("wake: starts %d, record %+v", starts(), e.host.managedRecord(id))
	}
}
