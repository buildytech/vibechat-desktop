package host

import (
	"context"
	"sort"
	"sync"
	"time"

	"github.com/buildytech/vibechat-desktop/server/internal/managed"
	"github.com/buildytech/vibechat-desktop/server/internal/store"
)

// A managed site is a public service (its /mcp and /api/v1 are what the owner's agent and visitors call), so it must
// not need a click after the server restarts or updates. The intent is the project's managed record: state "on" and
// not Stopped (the owner's Stop sets it, the next start clears it). Two ways back:
//   - at boot, reviveAllManaged starts every such project's preview, one after another (a Rust build is heavy);
//   - the preview gateway calls ReviveManaged when a request names a project whose preview is not running, so a
//     request that arrives first (or a project the boot pass has not reached) starts it and waits for it.

const (
	reviveWait    = 60 * time.Second
	reviveBootGap = 500 * time.Millisecond
)

var reviveLocks sync.Map // project id -> *sync.Mutex: one start at a time per project

// wantedUp reports whether p is a managed site the owner wants running.
func (h *Host) wantedUp(id string) bool {
	if h.opts.Managed == nil || h.opts.Preview == nil {
		return false
	}
	rec := h.managedRecord(id)
	return rec.State == store.ManagedOn && !rec.Stopped && !h.managedBusy(id)
}

// ReviveManaged starts the preview of a managed site that is wanted up and waits until it answers (at most
// reviveWait). It answers whether the preview is ready. Safe to call from many requests at once.
func (h *Host) ReviveManaged(id string) bool {
	if !h.wantedUp(id) {
		return false
	}
	mu, _ := reviveLocks.LoadOrStore(id, &sync.Mutex{})
	l := mu.(*sync.Mutex)
	l.Lock()
	defer l.Unlock()
	if !h.wantedUp(id) {
		return false
	}
	if h.opts.Preview.Status(id).Ready {
		return true
	}
	if err := h.startManaged(id); err != nil {
		h.opts.Log("project " + id + ": reviving the managed site: " + redactManaged(err.Error()))
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), reviveWait)
	defer cancel()
	return h.waitPreviewReady(ctx, id) == nil
}

// startManaged runs the preview unless it already runs or starts.
func (h *Host) startManaged(id string) error {
	switch h.opts.Preview.Status(id).Status {
	case "running", "starting":
		return nil
	}
	p, err := h.opts.Store.Project(id)
	if err != nil {
		return err
	}
	tpl, ok := h.template(p.TemplateID)
	if !ok || len(tpl.Dev) == 0 {
		return nil
	}
	_, err = h.restartPreview(p, tpl)
	return err
}

// reviveAllManaged is the boot pass: every managed site that is wanted up gets its preview, sequentially.
func (h *Host) reviveAllManaged() {
	var ids []string
	for id := range h.opts.Store.ManagedAll() {
		if h.wantedUp(id) {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	for _, id := range ids {
		if h.ReviveManaged(id) {
			h.opts.Log("project " + id + ": managed site is up again after the start")
		}
		time.Sleep(reviveBootGap)
	}
}

// wakeCooldown: after a wake attempt whose token was not active, the same project ignores further attempts for this
// long, so a stream of made-up tokens cannot keep the host querying the site's database.
const wakeCooldown = 10 * time.Second

var wakeRefused sync.Map // project id -> time.Time of the last refused wake

// WakeManaged starts a managed site the owner stopped when a request to its own API (/mcp, /api/v1) carries an
// active API token of that site (backlog: an agent's first call starts the site instead of "not running"). The token
// is checked against the site's database (only its SHA-256 is stored there); the site checks it again, with its
// scopes. A wake clears the owner's Stop, as Play does. It answers whether the site is ready.
func (h *Host) WakeManaged(id, bearer string) bool {
	if h.opts.Managed == nil || h.opts.Preview == nil || h.opts.Managed.Secrets.Dir == "" || !managed.TokenShaped(bearer) {
		return false
	}
	rec := h.managedRecord(id)
	if rec.State != store.ManagedOn || h.managedBusy(id) {
		return false
	}
	if at, ok := wakeRefused.Load(id); ok && time.Since(at.(time.Time)) < wakeCooldown {
		return false
	}
	dsn, err := h.opts.Managed.Secrets.Get(id)
	if err != nil || dsn == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	active, err := managed.TokenActive(ctx, dsn, bearer)
	cancel()
	if err != nil || !active {
		wakeRefused.Store(id, time.Now())
		if err != nil {
			h.opts.Log("project " + id + ": waking the managed site: " + redactManaged(err.Error()))
		}
		return false
	}
	if rec.Stopped {
		if err := h.opts.Store.SetManagedStopped(id, false); err != nil {
			return false
		}
		h.opts.Log("project " + id + ": managed site started by an API request with an active token")
	}
	return h.ReviveManaged(id)
}
