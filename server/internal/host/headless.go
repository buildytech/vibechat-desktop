package host

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/buildytech/vibechat-desktop/server/internal/cargodev"
	"github.com/buildytech/vibechat-desktop/server/internal/godev"
	"github.com/buildytech/vibechat-desktop/server/internal/store"
	"github.com/buildytech/vibechat-desktop/server/internal/templates"
)

// Headless sites and the admin panel switch (ADR 0024, step 1 of the headless work).
//
// A Laravel starter (fastyrusty/starter, fastygo/laravel-starter) says in buildy.template.json "mode": "full" or
// "headless". The host reads it at import and keeps it per project (store.SiteMode); a missing field is full.
// A headless site ships without the embedded /admin: Rust builds with `--no-default-features --features
// headless,<preset>` (plus the PostgreSQL features when managed), Go with `-tags headless,<preset>`. The public site,
// /media/{file}, /api/v1 and /mcp stay. Administration moves to a remote admin app over /api/v1 with token scopes
// (future, not part of this host); the Studio editor works as before.
//
// Guards, before any long build starts (409): headless only for the Laravel starters' adapters, only on a server with
// managed mode (a PostgreSQL cluster: without it a headless site has no API to manage it with), and only with the
// presets corporate, blog and shop (crm and kanban are panel apps: their headless build fails on purpose).
//
// A full build can turn its panel off at run time: the per-project setting passes ADMIN_ENABLED=false to the
// preview and the production process, applied by restarting them (no rebuild).

const siteTemplateFile = "buildy.template.json"

// headlessPresets are the presets a headless build supports (both starters); a template's own list can only narrow it.
var headlessPresets = []string{"corporate", "blog", "shop"}

// siteTemplate is the part of buildy.template.json the host reads.
type siteTemplate struct {
	Mode     string `json:"mode"`
	Preset   string `json:"preset"`
	Headless *struct {
		Presets []string `json:"presets"`
	} `json:"headless"`
}

// parseSiteTemplate reads buildy.template.json (raw nil: no file, a full site). The mode is "full" or "headless".
func parseSiteTemplate(raw []byte) (siteTemplate, error) {
	var t siteTemplate
	if raw == nil {
		t.Mode = store.SiteModeFull
		return t, nil
	}
	if err := json.Unmarshal(raw, &t); err != nil {
		return t, errors.New(siteTemplateFile + " is not valid JSON")
	}
	t.Mode = strings.TrimSpace(t.Mode)
	switch t.Mode {
	case "":
		t.Mode = store.SiteModeFull
	case store.SiteModeFull, store.SiteModeHeadless:
	default:
		return t, errors.New(siteTemplateFile + `: "mode" must be "full" or "headless"`)
	}
	t.Preset = strings.TrimSpace(t.Preset)
	return t, nil
}

// allowedPresets is the template's headless preset list narrowed to the ones the host supports.
func (t siteTemplate) allowedPresets() []string {
	if t.Headless == nil || len(t.Headless.Presets) == 0 {
		return headlessPresets
	}
	out := []string{}
	for _, p := range t.Headless.Presets {
		if slices.Contains(headlessPresets, p) && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

// headlessPresetError is why preset cannot build headless ("" when it can).
func headlessPresetError(preset string, allowed []string) string {
	switch {
	case preset == "":
		return "A headless site needs a preset (APP_PRESET in .env, PRESET in the Makefile or \"preset\" in " + siteTemplateFile + "): one of " + strings.Join(allowed, ", ")
	case preset == "crm" || preset == "kanban":
		return "The " + preset + " preset needs the admin panel (its screens sign in through /admin), so it cannot build headless: use " + strings.Join(allowed, ", ") + `, or set "mode": "full"`
	case !slices.Contains(allowed, preset):
		return "The " + preset + " preset cannot build headless: use " + strings.Join(allowed, ", ")
	}
	return ""
}

// presetFromFiles is the preset the project starts with: APP_PRESET in .env, then PRESET in the Makefile (godev's
// rule, files in by), then fallback.
func presetFromFiles(by map[string][]byte, fallback string) string {
	if p := godev.PresetInEnv(by[".env"]); p != "" {
		return p
	}
	if p := godev.PresetInMakefile(by["Makefile"]); p != "" {
		return p
	}
	return fallback
}

// laravelAdapter reports the adapters whose projects can build headless (the Laravel starters: Rust and Go).
func laravelAdapter(adapterID string, by map[string][]byte) bool {
	switch adapterID {
	case "rust":
		return hasKey(by, managedRustAddon)
	case "go":
		return hasKey(by, managedAddon)
	}
	return false
}

// importMode reads the ZIP's buildy.template.json and checks a headless one (a 409 before anything is built).
func importMode(adapterID string, in *importInput) (store.SiteMode, error) {
	t, err := parseSiteTemplate(in.by[siteTemplateFile])
	if err != nil {
		return store.SiteMode{}, importFail(http.StatusBadRequest, err.Error())
	}
	rec := store.SiteMode{Mode: t.Mode, Preset: t.Preset}
	if !rec.Headless() {
		return rec, nil
	}
	if !laravelAdapter(adapterID, in.by) {
		return rec, importFail(http.StatusConflict, `A headless site ("mode": "headless" in `+siteTemplateFile+`) needs a Laravel starter with its managed-mode add-on (fastyrusty/starter, fastygo/laravel-starter)`)
	}
	rec.Preset = presetFromFiles(in.by, t.Preset)
	if why := headlessPresetError(rec.Preset, t.allowedPresets()); why != "" {
		return rec, importFail(http.StatusConflict, why)
	}
	return rec, nil
}

// siteBuild is what one build or run of the project passes for its mode.
type siteBuild struct {
	Headless      bool
	Preset        string // headless only
	AdminDisabled bool   // full builds only
	cargo         bool   // the cargo runner (Rust); else Go
}

// cargoArgs are the Cargo feature arguments of a build (managed adds the PostgreSQL features).
func (sb siteBuild) cargoArgs(managed bool) []string {
	feats := []string{}
	if sb.Headless {
		feats = append(feats, "headless", sb.Preset)
	}
	if managed {
		feats = append(feats, managedCargoFeatures)
	}
	out := []string{}
	if sb.Headless {
		out = append(out, "--no-default-features")
	}
	if len(feats) > 0 {
		out = append(out, "--features", strings.Join(feats, ","))
	}
	return out
}

// goTags is the -tags value of a Go build ("" for a full one).
func (sb siteBuild) goTags() string {
	if sb.Headless {
		return "headless," + sb.Preset
	}
	return ""
}

// goArgs are the go build arguments for the mode (before -o).
func (sb siteBuild) goArgs() []string {
	if t := sb.goTags(); t != "" {
		return []string{"-tags", t}
	}
	return nil
}

// runnerEnv is the environment the dev loop (cargo-dev, go-dev) reads its build flags from, plus the site's own
// settings for the mode (APP_PRESET of a headless build, ADMIN_ENABLED=false of a full build with the panel off).
func (sb siteBuild) runnerEnv(managed bool) []string {
	env := []string{}
	if sb.cargo {
		args := sb.cargoArgs(managed)
		for i := 0; i < len(args); i++ {
			switch args[i] {
			case "--no-default-features":
				env = append(env, cargodev.EnvNoDefaultFeatures+"=1")
			case "--features":
				if i+1 < len(args) {
					env = append(env, cargodev.EnvFeatures+"="+args[i+1])
					i++
				}
			}
		}
	} else if t := sb.goTags(); t != "" {
		env = append(env, godev.EnvTags+"="+t)
	}
	return append(env, sb.siteEnv()...)
}

// siteEnv is the site process's environment for the mode.
func (sb siteBuild) siteEnv() []string {
	env := []string{}
	if sb.Headless {
		env = append(env, "APP_PRESET="+sb.Preset)
	}
	if sb.AdminDisabled {
		env = append(env, "ADMIN_ENABLED=false")
	}
	return env
}

// siteBuildFor is p's build for its mode, or why a headless build cannot start (checked before every build).
func (h *Host) siteBuildFor(p store.Project, tpl templates.Profile) (siteBuild, error) {
	rec := h.opts.Store.SiteMode(p.ID)
	sb := siteBuild{cargo: rustManaged(tpl)}
	if !rec.Headless() {
		sb.AdminDisabled = rec.AdminDisabled
		return sb, nil
	}
	sb.Headless = true
	if err := starterSupported(p, tpl); err != nil {
		return sb, errors.New("A headless site needs a Laravel starter: " + err.Error())
	}
	if h.opts.Managed == nil {
		return sb, errors.New("A headless site has no admin panel and is managed over its API: it needs managed mode (vibechat-server with a PostgreSQL cluster)")
	}
	sb.Preset = godev.PresetFor(p.Path)
	if sb.Preset == "" {
		sb.Preset = rec.Preset
	}
	if why := headlessPresetError(sb.Preset, headlessPresets); why != "" {
		return sb, errors.New(why)
	}
	return sb, nil
}

// siteBuildOf answers the build that the import's Verify runs (the ctx carries it; none = a full build).
type siteBuildKey struct{}

func withSiteBuild(ctx context.Context, sb siteBuild) context.Context {
	return context.WithValue(ctx, siteBuildKey{}, sb)
}

func siteBuildOf(ctx context.Context) siteBuild {
	sb, _ := ctx.Value(siteBuildKey{}).(siteBuild)
	return sb
}

// modeLabel is the mode as the Studio shows it.
func siteModeAnswer(rec store.SiteMode) map[string]any {
	out := map[string]any{"mode": rec.Mode, "adminEnabled": !rec.Headless() && !rec.AdminDisabled}
	if rec.Headless() {
		out["preset"] = rec.Preset
	}
	return out
}

func (h *Host) registerSiteMode() {
	h.router.Handle("GET /projects/:id/admin-panel", h.getAdminPanel)
	h.router.Handle("PUT /projects/:id/admin-panel", h.putAdminPanel)
}

func (h *Host) adminPanelAnswer(p store.Project) map[string]any {
	rec := h.opts.Store.SiteMode(p.ID)
	out := siteModeAnswer(rec)
	tpl, ok := h.template(p.TemplateID)
	supported := ok && starterSupported(p, tpl) == nil
	out["canToggle"] = supported && !rec.Headless()
	switch {
	case rec.Headless():
		out["note"] = "Headless build: the site ships without its admin panel; administration is a remote admin app over /api/v1 with a token."
	case !supported:
		out["note"] = "The admin panel switch is for sites on the Laravel starters."
	}
	return out
}

func (h *Host) getAdminPanel(w http.ResponseWriter, _ *http.Request, prm Params) {
	p, ok := h.project(w, prm["id"])
	if !ok {
		return
	}
	WriteJSON(w, http.StatusOK, h.adminPanelAnswer(p))
}

// putAdminPanel turns a full build's panel on or off ({enabled}) and restarts the running preview and production
// site with the new environment (no rebuild).
func (h *Host) putAdminPanel(w http.ResponseWriter, r *http.Request, prm Params) {
	p, ok := h.project(w, prm["id"])
	if !ok {
		return
	}
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	if err := readJSON(r, 4<<10, &body); err != nil || body.Enabled == nil {
		WriteError(w, http.StatusBadRequest, "Send { enabled: true | false }")
		return
	}
	rec := h.opts.Store.SiteMode(p.ID)
	if rec.Headless() {
		WriteError(w, http.StatusConflict, "A headless site has no admin panel to turn on: its admin is a remote app over /api/v1")
		return
	}
	tpl, ok := h.template(p.TemplateID)
	if !ok {
		WriteError(w, http.StatusConflict, "The project's template is not part of this build")
		return
	}
	if err := starterSupported(p, tpl); err != nil {
		WriteError(w, http.StatusConflict, "The admin panel switch is for sites on the Laravel starters: "+err.Error())
		return
	}
	if h.managedBusy(p.ID) {
		WriteError(w, http.StatusConflict, "The project is switching its database. Try again when it has finished.")
		return
	}
	if h.siteBusy(p.ID) {
		WriteError(w, http.StatusConflict, "A publish is running: wait for it to finish")
		return
	}
	disabled := !*body.Enabled
	if rec.AdminDisabled != disabled {
		rec.AdminDisabled = disabled
		if err := h.opts.Store.PutSiteMode(p.ID, rec); err != nil {
			WriteError(w, http.StatusInternalServerError, err.Error())
			return
		}
		state := "on"
		if disabled {
			state = "off"
		}
		h.opts.Log("project " + p.ID + ": admin panel " + state)
	}
	out := h.adminPanelAnswer(p)
	restarted := map[string]any{}
	if h.opts.Preview != nil {
		if st := h.opts.Preview.Status(p.ID); st.Status == "running" || st.Status == "starting" {
			h.opts.Preview.Stop(p.ID)
			if _, err := h.restartPreview(p, tpl); err != nil {
				restarted["previewError"] = redactManaged(err.Error())
			} else {
				restarted["preview"] = true
			}
		}
	}
	if h.opts.Sites != nil && h.opts.Sites.Live != nil && h.opts.Sites.Live.Running(p.ID) {
		_, recs := h.opts.Store.Domains()
		if site := recs[p.ID]; site.Published && site.Host != "" {
			ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
			err := h.publishProject(ctx, p, site.Host, false)
			cancel()
			if err != nil {
				restarted["liveError"] = redactManaged(err.Error())
			} else {
				restarted["live"] = true
			}
		}
	}
	out["restarted"] = restarted
	WriteJSON(w, http.StatusOK, out)
}
