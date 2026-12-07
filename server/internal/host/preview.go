package host

import (
	"context"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/buildytech/vibechat-desktop/server/internal/buildstate"
	"github.com/buildytech/vibechat-desktop/server/internal/store"
	"github.com/buildytech/vibechat-desktop/server/internal/templates"
)

// PreviewStatus is a project's dev server state.
type PreviewStatus struct {
	// Status: stopped | starting | running | error.
	Status string
	Ready  bool
	// URL is the preview proxy origin (no token); "" when stopped.
	URL   string
	Error string
	// Build is the build of the project's dev loop (building, ready, failed; PublicOrigin projects also report the
	// site's own state there); nil when the loop has not reported.
	Build *PreviewBuild
	// Log is the tail of the dev server's output for a PublicOrigin project (raw: redact before it leaves the host).
	Log string
}

// PreviewBuild is where a PublicOrigin project's cargo-dev loop is: State building | ready | failed, the step and
// the number of crates compiled so far while it builds, the end of the build log when it failed.
type PreviewBuild struct {
	State    string
	Step     string
	Compiled int
	Log      string
	// Tracked is the build state machine (package buildstate): phase, build number, the source revision and
	// fingerprint that were built, start and finish times, the trimmed error. nil before the dev loop has reported.
	Tracked *buildstate.State
	// CurrentFingerprint is the fingerprint of the build inputs on disk now: equal to Tracked.SourceFingerprint means
	// the last build already contains every change.
	CurrentFingerprint string
}

// Preview runs one dev server per project behind a loopback proxy with one-time tokens (internal/preview).
type Preview interface {
	Ensure(projectID, dir string, profile templates.Profile) (PreviewStatus, error)
	Status(projectID string) PreviewStatus
	// Grant mints a one-time URL that opens the preview (the proxy trades it for a cookie).
	Grant(projectID string) (url string, expires time.Time, err error)
	Stop(projectID string)
	StopAll()
}

func (h *Host) registerPreview() {
	h.router.Handle("POST /projects/:id/ensure", h.ensurePreview)
	h.router.Handle("POST /projects/:id/stop", h.stopPreview)
	h.router.Handle("GET /projects/:id/status", h.previewStatus)
	h.router.Handle("POST /projects/:id/preview/grant", h.previewGrant)
}

func (h *Host) noPreview(w http.ResponseWriter, tool string) bool {
	if h.opts.Preview == nil {
		WriteError(w, http.StatusServiceUnavailable, "Live preview is not available in this build")
		return true
	}
	switch {
	case tool == "cargo":
		// The Rust toolchain is installed by the project's setup on first use (ADR 0005); waitSetup reports it.
	case tool == "go" && !h.hasTool("go"):
		WriteError(w, http.StatusServiceUnavailable, "Live preview of a Go project needs Go on the server: run `sudo vibechat-server ensure-go`")
		return true
	case tool != "go" && tool != "none" && !h.hasTool("bun"):
		WriteError(w, http.StatusServiceUnavailable, "Live preview needs Bun (https://bun.sh); install it and restart VibeChat")
		return true
	}
	return false
}

func (h *Host) ensurePreview(w http.ResponseWriter, r *http.Request, prm Params) {
	p, ok := h.project(w, prm["id"])
	if !ok {
		return
	}
	tpl, ok := h.template(p.TemplateID)
	if !ok {
		if !h.noPreview(w, "bun") {
			WriteError(w, http.StatusConflict, "This project's template has no preview")
		}
		return
	}
	if h.noPreview(w, tpl.Tool) {
		return
	}
	if len(tpl.Dev) == 0 {
		WriteError(w, http.StatusConflict, "This project has no files yet. Import a ZIP or add files, then start the preview.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
	defer cancel()
	if err := h.waitSetup(ctx, p); err != nil {
		WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	// The build state and log the dev loop writes in .vibechat are the host's, never the project's: out of git, so a
	// "Studio edits" or agent commit does not pick them up.
	if err := excludeFromGit(p.Path, "/"+previewReportDir+"/"); err != nil {
		h.opts.Log("preview: " + err.Error())
	}
	if h.managedBusy(p.ID) {
		WriteError(w, http.StatusConflict, "The project is switching its database. The preview starts again when it has finished.")
		return
	}
	mtpl, err := h.managedProfile(p, tpl)
	if err != nil {
		WriteError(w, http.StatusConflict, err.Error())
		return
	}
	_ = h.opts.Store.SetManagedStopped(p.ID, false)
	st, err := h.opts.Preview.Ensure(p.ID, p.Path, mtpl)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "Could not start the preview: "+redactManaged(err.Error()))
		return
	}
	WriteJSON(w, http.StatusOK, map[string]any{"status": st.Status, "previewUrl": st.URL, "publicOrigin": tpl.PublicOrigin})
}

// publicOrigin reports whether the project's template is a PublicOrigin app (Laravel Rust, ADR 0005): its own frame and
// cookie policy stays, so the Studio shows its preview in a window of its own instead of the iframe.
func (h *Host) publicOrigin(p store.Project) bool {
	t, ok := h.template(p.TemplateID)
	return ok && t.PublicOrigin
}

func (h *Host) stopPreview(w http.ResponseWriter, _ *http.Request, prm Params) {
	p, ok := h.project(w, prm["id"])
	if !ok {
		return
	}
	if h.opts.Preview != nil {
		h.opts.Preview.Stop(p.ID)
	}
	// The owner's intent: a stopped managed site stays down across restarts (managed_revive.go).
	_ = h.opts.Store.SetManagedStopped(p.ID, true)
	WriteJSON(w, http.StatusOK, map[string]any{"status": "stopped"})
}

func (h *Host) previewStatus(w http.ResponseWriter, _ *http.Request, prm Params) {
	p, ok := h.project(w, prm["id"])
	if !ok {
		return
	}
	pub := h.publicOrigin(p)
	out := map[string]any{"status": "stopped", "previewUrl": nil, "ready": false, "publicOrigin": pub}
	if pr := h.progressFor(p.ID); pr != nil {
		out["setup"] = pr.snapshot() // an open ZIP import: toolchain, fetch, build
	}
	if h.opts.Preview == nil {
		WriteJSON(w, http.StatusOK, out)
		return
	}
	if d := h.dataSummary(p); d != nil {
		out["data"] = d // the preview has a database the Studio can reset (preview-data routes)
	}
	st := h.opts.Preview.Status(p.ID)
	if st.URL != "" {
		out["previewUrl"] = st.URL
	}
	out["status"], out["ready"] = st.Status, st.Ready
	if st.Error != "" {
		out["error"] = redact(st.Error)
	}
	if b := st.Build; b != nil {
		out["build"] = buildJSON(b, pub)
	}
	WriteJSON(w, http.StatusOK, out)
}

// PublicPreview is a Preview with a public gateway (ADR 0018): GrantPublic mints https://<id>.<suffix>/ grants; ok is
// false when the server has no public suffix.
type PublicPreview interface {
	GrantPublic(projectID string) (url string, expires time.Time, ok bool, err error)
}

// viaLoopback: the request reached the host on a loopback name (the desktop app's tunnel, its Go side), not through
// the owner's domain.
func viaLoopback(hostport string) bool {
	h := hostport
	if hh, _, err := net.SplitHostPort(hostport); err == nil {
		h = hh
	}
	h = strings.Trim(h, "[]")
	if strings.EqualFold(h, "localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

func (h *Host) previewGrant(w http.ResponseWriter, r *http.Request, prm Params) {
	p, ok := h.project(w, prm["id"])
	if !ok || h.noPreview(w, "none") {
		return
	}
	// A Studio opened through the owner's domain gets the public preview name; the tunnel keeps *.preview.localhost.
	if pp, isPublic := h.opts.Preview.(PublicPreview); isPublic && !viaLoopback(r.Host) {
		url, exp, on, err := pp.GrantPublic(p.ID)
		if on {
			if err != nil {
				WriteError(w, http.StatusConflict, err.Error())
				return
			}
			WriteJSON(w, http.StatusOK, map[string]any{"url": url, "expiresAt": exp.UTC().Format(time.RFC3339)})
			return
		}
	}
	url, exp, err := h.opts.Preview.Grant(p.ID)
	if err != nil {
		WriteError(w, http.StatusConflict, err.Error())
		return
	}
	WriteJSON(w, http.StatusOK, map[string]any{"url": url, "expiresAt": exp.UTC().Format(time.RFC3339)})
}

// buildJSON is the `build` object of GET /projects/:id/status and of .vibechat/preview-status.json (agentpreview.go).
// state, step, compiled and log are the older fields (a PublicOrigin project's site state); the rest is the build state
// machine: phase idle | building | ready | failed, the build number, the source revision and fingerprint that were built,
// whether they are still the sources on disk (upToDate), when the build started and finished, the trimmed error and the
// last good build (the one the running site came from).
func buildJSON(b *PreviewBuild, pub bool) map[string]any {
	out := map[string]any{"state": b.State, "step": redact(b.Step), "compiled": b.Compiled}
	if pub {
		out["log"] = redact(b.Log)
	}
	t := b.Tracked
	if t == nil {
		return out
	}
	out["phase"], out["buildId"] = string(t.Phase), t.BuildID
	out["runner"] = t.Runner
	if t.SourceRevision != "" {
		out["sourceRevision"] = t.SourceRevision
	}
	if t.SourceFingerprint != "" {
		out["sourceFingerprint"] = t.SourceFingerprint
		if b.CurrentFingerprint != "" {
			out["currentSourceFingerprint"] = b.CurrentFingerprint
			out["upToDate"] = b.CurrentFingerprint == t.SourceFingerprint
		}
	}
	if t.StartedAt != "" {
		out["buildStartedAt"] = t.StartedAt
	}
	if t.FinishedAt != "" {
		out["buildFinishedAt"] = t.FinishedAt
		out["durationMs"] = t.DurationMs
	}
	if t.Error != "" {
		out["error"] = redact(t.Error)
	}
	if t.LastGood != nil {
		out["lastGood"] = t.LastGood
	}
	return out
}
