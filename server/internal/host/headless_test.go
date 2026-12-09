package host

import (
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/buildytech/vibechat-desktop/server/internal/cargodev"
	"github.com/buildytech/vibechat-desktop/server/internal/godev"
	"github.com/buildytech/vibechat-desktop/server/internal/managed"
	"github.com/buildytech/vibechat-desktop/server/internal/store"
	"github.com/buildytech/vibechat-desktop/server/internal/templates"
)

func TestParseSiteTemplateMode(t *testing.T) {
	for _, c := range []struct {
		raw, mode string
		bad       bool
	}{
		{"", store.SiteModeFull, false}, // no file
		{`{"name":"x"}`, store.SiteModeFull, false},
		{`{"mode":"full"}`, store.SiteModeFull, false},
		{`{"mode":" headless "}`, store.SiteModeHeadless, false},
		{`{"mode":"serverless"}`, "", true},
		{`{"mode":`, "", true},
	} {
		var raw []byte
		if c.raw != "" {
			raw = []byte(c.raw)
		}
		got, err := parseSiteTemplate(raw)
		if (err != nil) != c.bad || (!c.bad && got.Mode != c.mode) {
			t.Fatalf("%q: %+v %v", c.raw, got, err)
		}
	}
	tpl, _ := parseSiteTemplate([]byte(`{"mode":"headless","headless":{"presets":["blog","crm","shop","blog"]}}`))
	if got := tpl.allowedPresets(); !slices.Equal(got, []string{"blog", "shop"}) {
		t.Fatalf("allowed: %v", got)
	}
	tpl, _ = parseSiteTemplate([]byte(`{"mode":"headless"}`))
	if got := tpl.allowedPresets(); !slices.Equal(got, headlessPresets) {
		t.Fatalf("default allowed: %v", got)
	}
}

func importInputOf(files map[string]string) *importInput {
	fs := []importFile{}
	for p, d := range files {
		fs = append(fs, importFile{path: p, data: []byte(d)})
	}
	return newImportInput(fs)
}

// The ZIP's buildy.template.json decides the mode at import; a headless one that cannot build is a 409 before any
// build (crm/kanban, no add-on, not a Laravel starter), a broken mode a 400.
func TestImportModeGuards(t *testing.T) {
	rust := map[string]string{"Cargo.toml": "[package]\n", managedRustAddon: "//!\n", "Makefile": "PRESET ?= corporate\n"}
	with := func(base map[string]string, kv ...string) map[string]string {
		out := map[string]string{}
		for k, v := range base {
			out[k] = v
		}
		for i := 0; i+1 < len(kv); i += 2 {
			out[kv[i]] = kv[i+1]
		}
		return out
	}
	status := func(err error) int {
		if err == nil {
			return 0
		}
		return ImportErrorStatus(err)
	}
	// No template file, or "full": a full site.
	if m, err := importMode("rust", importInputOf(rust)); err != nil || m.Headless() {
		t.Fatalf("no template: %+v %v", m, err)
	}
	m, err := importMode("rust", importInputOf(with(rust, siteTemplateFile, `{"mode":"headless","preset":"blog"}`)))
	if err != nil || !m.Headless() || m.Preset != "corporate" { // the Makefile's PRESET wins over the template's preset
		t.Fatalf("headless rust: %+v %v", m, err)
	}
	m, err = importMode("rust", importInputOf(with(rust, siteTemplateFile, `{"mode":"headless"}`, ".env", "APP_PRESET=shop\n")))
	if err != nil || m.Preset != "shop" {
		t.Fatalf(".env preset: %+v %v", m, err)
	}
	for _, preset := range []string{"crm", "kanban"} {
		_, err := importMode("rust", importInputOf(with(rust, siteTemplateFile, `{"mode":"headless"}`, ".env", "APP_PRESET="+preset+"\n")))
		if status(err) != http.StatusConflict || !strings.Contains(err.Error(), "admin panel") {
			t.Fatalf("%s: %v", preset, err)
		}
	}
	// The template's own list narrows the presets.
	_, err = importMode("rust", importInputOf(with(rust, siteTemplateFile, `{"mode":"headless","headless":{"presets":["blog"]}}`)))
	if status(err) != http.StatusConflict {
		t.Fatalf("narrowed: %v", err)
	}
	// No managed add-on, or another adapter.
	noAddon := with(rust, siteTemplateFile, `{"mode":"headless"}`)
	delete(noAddon, managedRustAddon)
	if _, err := importMode("rust", importInputOf(noAddon)); status(err) != http.StatusConflict {
		t.Fatalf("no add-on: %v", err)
	}
	if _, err := importMode("svelte", importInputOf(map[string]string{siteTemplateFile: `{"mode":"headless","preset":"blog"}`})); status(err) != http.StatusConflict {
		t.Fatalf("vite: %v", err)
	}
	goZip := map[string]string{"go.mod": "module x\n", "main.go": "package main\n", managedAddon: "package managed\n", siteTemplateFile: `{"mode":"headless","preset":"blog"}`}
	if m, err := importMode("go", importInputOf(goZip)); err != nil || m.Preset != "blog" {
		t.Fatalf("go: %+v %v", m, err)
	}
	if _, err := importMode("rust", importInputOf(with(rust, siteTemplateFile, `{"mode":"no-admin"}`))); status(err) != http.StatusBadRequest {
		t.Fatalf("bad mode: %v", err)
	}
}

func TestSiteBuildFlags(t *testing.T) {
	full := siteBuild{cargo: true}
	if got := full.cargoArgs(false); len(got) != 0 {
		t.Fatalf("full sqlite: %v", got)
	}
	if got := full.cargoArgs(true); !slices.Equal(got, []string{"--features", managedCargoFeatures}) {
		t.Fatalf("full managed: %v", got)
	}
	hl := siteBuild{cargo: true, Headless: true, Preset: "blog"}
	if got := hl.cargoArgs(true); !slices.Equal(got, []string{"--no-default-features", "--features", "headless,blog," + managedCargoFeatures}) {
		t.Fatalf("headless managed: %v", got)
	}
	if got := hl.cargoArgs(false); !slices.Equal(got, []string{"--no-default-features", "--features", "headless,blog"}) {
		t.Fatalf("headless sqlite: %v", got)
	}
	env := hl.runnerEnv(true)
	for _, want := range []string{cargodev.EnvNoDefaultFeatures + "=1", cargodev.EnvFeatures + "=headless,blog," + managedCargoFeatures, "APP_PRESET=blog"} {
		if !slices.Contains(env, want) {
			t.Fatalf("rust env %v lacks %s", env, want)
		}
	}
	if slices.ContainsFunc(full.runnerEnv(false), func(s string) bool { return strings.HasPrefix(s, cargodev.EnvNoDefaultFeatures) }) {
		t.Fatal("full build with --no-default-features")
	}
	goHL := siteBuild{Headless: true, Preset: "corporate"}
	if got := goHL.goArgs(); !slices.Equal(got, []string{"-tags", "headless,corporate"}) {
		t.Fatalf("go args: %v", got)
	}
	if env := goHL.runnerEnv(true); !slices.Contains(env, godev.EnvTags+"=headless,corporate") || slices.ContainsFunc(env, func(s string) bool { return strings.HasPrefix(s, cargodev.EnvFeatures) }) {
		t.Fatalf("go env: %v", env)
	}
	if got := (siteBuild{}).goArgs(); got != nil {
		t.Fatalf("go full: %v", got)
	}
	off := siteBuild{AdminDisabled: true}
	if env := off.runnerEnv(false); !slices.Equal(env, []string{"ADMIN_ENABLED=false"}) {
		t.Fatalf("admin off env: %v", env)
	}
	// The template's build argv gets the mode's flags.
	goTpl := templates.Profile{Runner: "go-templ", Build: []string{"go", "build", "-o", ".vibechat/bin/site", "."}}
	if got := withModeBuild(goTpl, goHL, true); !slices.Equal(got, []string{"go", "build", "-tags", "headless,corporate", "-o", ".vibechat/bin/site", "."}) {
		t.Fatalf("go build argv: %v", got)
	}
	rsTpl := templates.Profile{Runner: "cargo", Build: []string{"cargo", "build", "--release"}}
	if got := withModeBuild(rsTpl, hl, true); !slices.Equal(got, []string{"cargo", "build", "--release", "--no-default-features", "--features", "headless,blog," + managedCargoFeatures}) {
		t.Fatalf("rust build argv: %v", got)
	}
}

// headlessEnv is a host with a go starter project, a recording preview and managed mode configured (no cluster is
// reached by these tests).
func headlessEnv(t *testing.T, withManaged bool) (managedEnvT, store.Project) {
	t.Helper()
	fp := &envPreview{}
	e := newEnv(t, pinnedSeam(t), false)
	g := miniTemplate
	g.ID, g.Name, g.Runner, g.Tool, g.Dev = "go", "Go (root main)", "go-templ", "go", []string{"{self}", "go-dev"}
	g.Build = []string{"go", "build", "-o", ".vibechat/bin/site", "."}
	e.host.opts.Templates = append(e.host.opts.Templates, g)
	e.host.opts.Preview = fp
	if withManaged {
		e.host.opts.Managed = &ManagedOptions{AdminURL: func() (string, error) { return "", nil }, Secrets: managed.Secrets{Dir: t.TempDir()}}
	}
	id, dir := dataProject(t, e, "go")
	put(t, dir, "internal/managed/managed.go", "package managed\n")
	put(t, dir, "Makefile", "PRESET ?= corporate\n")
	p, err := e.host.opts.Store.Project(id)
	if err != nil {
		t.Fatal(err)
	}
	return managedEnvT{testEnv: e, id: id, dir: dir, preview: fp}, p
}

func TestHeadlessGuardsBeforeTheBuild(t *testing.T) {
	m, p := headlessEnv(t, true)
	tpl, _ := m.host.template(p.TemplateID)
	if err := m.host.opts.Store.PutSiteMode(p.ID, store.SiteMode{Mode: store.SiteModeHeadless, Preset: "blog"}); err != nil {
		t.Fatal(err)
	}
	sb, err := m.host.siteBuildFor(p, tpl)
	if err != nil || !sb.Headless || sb.Preset != "corporate" {
		t.Fatalf("headless: %+v %v", sb, err)
	}
	// The preview gets the tags and the preset; the agent switching the preset to crm stops the next build (409).
	code, out := call(t, m.host, "POST", "/projects/"+p.ID+"/ensure", nil)
	if code != http.StatusOK {
		t.Fatalf("ensure: %d %v", code, out)
	}
	if env := m.preview.lastEnv(); !slices.Contains(env, godev.EnvTags+"=headless,corporate") || !slices.Contains(env, "APP_PRESET=corporate") {
		t.Fatalf("preview env: %v", env)
	}
	put(t, m.dir, ".env", "APP_PRESET=crm\n")
	starts := len(m.preview.starts)
	code, out = call(t, m.host, "POST", "/projects/"+p.ID+"/ensure", nil)
	if code != http.StatusConflict || !strings.Contains(out["error"].(string), "crm") || len(m.preview.starts) != starts {
		t.Fatalf("crm ensure: %d %v", code, out)
	}
	code, out = call(t, m.host, "GET", "/projects/"+p.ID+"/managed", nil)
	if code != http.StatusOK || out["mode"] != "headless" || out["canSwitch"] == true {
		t.Fatalf("managed answer: %d %v", code, out)
	}
	// Admin panel: read only for a headless site.
	code, out = call(t, m.host, "PUT", "/projects/"+p.ID+"/admin-panel", map[string]any{"enabled": false})
	if code != http.StatusConflict {
		t.Fatalf("headless toggle: %d %v", code, out)
	}
	code, out = call(t, m.host, "GET", "/projects/"+p.ID+"/admin-panel", nil)
	if code != http.StatusOK || out["mode"] != "headless" || out["canToggle"] != false || out["adminEnabled"] != false {
		t.Fatalf("headless panel: %d %v", code, out)
	}

	// No managed mode on the server: a headless site cannot build at all.
	m2, p2 := headlessEnv(t, false)
	_ = m2.host.opts.Store.PutSiteMode(p2.ID, store.SiteMode{Mode: store.SiteModeHeadless})
	code, out = call(t, m2.host, "POST", "/projects/"+p2.ID+"/ensure", nil)
	if code != http.StatusConflict || !strings.Contains(out["error"].(string), "managed mode") || len(m2.preview.starts) != 0 {
		t.Fatalf("no managed: %d %v", code, out)
	}
}

func TestAdminPanelToggleRestartsThePreview(t *testing.T) {
	m, p := headlessEnv(t, false)
	code, out := call(t, m.host, "GET", "/projects/"+p.ID+"/admin-panel", nil)
	if code != http.StatusOK || out["mode"] != "full" || out["adminEnabled"] != true || out["canToggle"] != true {
		t.Fatalf("full panel: %d %v", code, out)
	}
	if code, _ := call(t, m.host, "PUT", "/projects/"+p.ID+"/admin-panel", map[string]any{}); code != http.StatusBadRequest {
		t.Fatalf("no enabled: %d", code)
	}
	code, out = call(t, m.host, "PUT", "/projects/"+p.ID+"/admin-panel", map[string]any{"enabled": false})
	if code != http.StatusOK || out["adminEnabled"] != false || out["restarted"].(map[string]any)["preview"] != true {
		t.Fatalf("off: %d %v", code, out)
	}
	if env := m.preview.lastEnv(); !slices.Contains(env, "ADMIN_ENABLED=false") {
		t.Fatalf("preview env after off: %v", env)
	}
	if rec := m.host.opts.Store.SiteMode(p.ID); !rec.AdminDisabled {
		t.Fatalf("stored: %+v", rec)
	}
	code, out = call(t, m.host, "PUT", "/projects/"+p.ID+"/admin-panel", map[string]any{"enabled": true})
	if code != http.StatusOK || out["adminEnabled"] != true {
		t.Fatalf("on: %d %v", code, out)
	}
	if env := m.preview.lastEnv(); slices.Contains(env, "ADMIN_ENABLED=false") {
		t.Fatalf("preview env after on: %v", env)
	}
	// Not a Laravel starter: no switch.
	_ = os.RemoveAll(filepath.Join(m.dir, "internal"))
	code, _ = call(t, m.host, "PUT", "/projects/"+p.ID+"/admin-panel", map[string]any{"enabled": false})
	if code != http.StatusConflict {
		t.Fatalf("no add-on: %d", code)
	}
}
