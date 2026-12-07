package host

import (
	"testing"
	"time"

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
