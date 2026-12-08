package host

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/buildytech/vibechat-desktop/server/internal/gitx"
	"github.com/buildytech/vibechat-desktop/server/internal/store"
	"github.com/buildytech/vibechat-desktop/server/internal/templates"
)

// Names with Cyrillic letters are written with escapes (no Cyrillic in source).
const (
	vEmail = "EMAIL_\u041f\u0423\u0411\u041b\u0418\u0427\u041d\u042b\u0419" // EMAIL_PUBLICHNYY
	vBank  = "\u0411\u0410\u041d\u041a"                                     // BANK
	vDate  = "\u0414\u0410\u0422\u0410_\u0420\u0415\u0414\u0410\u041a\u0426\u0418\u0418"
)

func varsCall(t *testing.T, h *Host, method, path, body string, want int) map[string]any {
	t.Helper()
	code, raw := rawCall(t, h, method, path, body)
	if code != want {
		t.Fatalf("%s %s: %d %s", method, path, code, raw)
	}
	var out map[string]any
	_ = json.Unmarshal([]byte(raw), &out)
	return out
}

func varsByName(out map[string]any) map[string]map[string]any {
	m := map[string]map[string]any{}
	list, _ := out["variables"].([]any)
	for _, v := range list {
		x := v.(map[string]any)
		m[x["name"].(string)] = x
	}
	return m
}

func TestSiteVariablesFilesFlow(t *testing.T) {
	h, dir, _ := gitHost(t)
	proj := filepath.Join(dir, "p1")
	write := func(rel, text string) {
		_ = os.MkdirAll(filepath.Dir(filepath.Join(proj, rel)), 0o755)
		if err := os.WriteFile(filepath.Join(proj, rel), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("content/pages/terms.md", "Edition [["+vDate+"]]\n\n| E-mail | [["+vEmail+"]] |\n| Bank | [["+vBank+"]] |\nWrite to [["+vEmail+"]].\nLiteral \\[[NOT]] and [[ -f x ]].\n")
	write("resources/lang/en.json", `{"footer.mail": "[[`+vEmail+`]]"}`+"\n")
	write("internal/edition.go", "package internal\n\nconst Edition = \"[["+vDate+"]]\"\n")
	write("tests/snapshots/contact.html", "<td>[["+vBank+"]]</td>\n")
	write("node_modules/x/readme.md", "[[IGNORED]]\n")
	if err := gitx.CommitAll(t.Context(), proj, "content"); err != nil {
		t.Fatal(err)
	}

	out := varsCall(t, h, "GET", "/projects/p1/variables", "", 200)
	vars := varsByName(out)
	if len(vars) != 3 || out["remaining"] != float64(7) || out["exists"] != false || out["managed"] != false {
		t.Fatalf("registry: %v", out)
	}
	if vars[vEmail]["type"] != "email" || vars[vEmail]["group"] != "contacts" || vars[vEmail]["count"] != float64(3) ||
		vars[vBank]["group"] != "requisites" || vars[vDate]["type"] != "date" || vars[vDate]["group"] != "legal" || vars[vBank]["status"] != "empty" {
		t.Fatalf("vars: %v", vars)
	}
	places := vars[vEmail]["places"].([]any)
	if len(places) != 3 || places[0] != "content/pages/terms.md:3" {
		t.Fatalf("places: %v", places)
	}

	// Values are checked against their type; an unknown name is refused.
	varsCall(t, h, "PUT", "/projects/p1/variables", `{"values":{"`+vEmail+`":{"value":"not an address"}}}`, 400)
	varsCall(t, h, "PUT", "/projects/p1/variables", `{"values":{"bad name":{"value":"x"}}}`, 400)
	varsCall(t, h, "PUT", "/projects/p1/variables", `{"values":{"`+vDate+`":{"value":"31.02.2026"}}}`, 400)
	out = varsCall(t, h, "PUT", "/projects/p1/variables", `{"values":{"`+vEmail+`":{"value":"office@example.org","source":"owner"},"`+vDate+`":{"value":"09.12.2026"}}}`, 200)
	vars = varsByName(out)
	if vars[vEmail]["status"] != "filled" || vars[vBank]["status"] != "empty" || out["exists"] != true {
		t.Fatalf("after save: %v", vars)
	}
	if log, _ := gitx.Run(t.Context(), proj, "log", "-1", "--format=%s"); log != "Site variables: save macros.json" {
		t.Fatalf("save commit: %q", log)
	}

	// Apply: files change (escaped for their type), one commit, the bank stays a macro.
	out = varsCall(t, h, "POST", "/projects/p1/variables/apply", `{}`, 200)
	ap := out["apply"].(map[string]any)
	if ap["filled"] != float64(5) || len(ap["files"].([]any)) != 3 || ap["commit"] == "" {
		t.Fatalf("apply: %v", ap)
	}
	terms, _ := os.ReadFile(filepath.Join(proj, "content/pages/terms.md"))
	if !strings.Contains(string(terms), "Edition 09.12.2026") || !strings.Contains(string(terms), "Write to office@example.org.") ||
		!strings.Contains(string(terms), "[["+vBank+"]]") || !strings.Contains(string(terms), "\\[[NOT]]") {
		t.Fatalf("terms: %s", terms)
	}
	code, _ := os.ReadFile(filepath.Join(proj, "internal/edition.go"))
	if !strings.Contains(string(code), `const Edition = "09.12.2026"`) {
		t.Fatalf("go: %s", code)
	}
	vars = varsByName(out)
	if vars[vEmail]["status"] != "applied" || vars[vEmail]["appliedCount"] != float64(3) || out["remaining"] != float64(2) {
		t.Fatalf("after apply: %v", out)
	}
	subj, _ := gitx.Run(t.Context(), proj, "log", "-1", "--format=%s")
	if !strings.HasPrefix(subj, "Site variables: apply ") || !strings.Contains(subj, "(3 files, 0 records)") {
		t.Fatalf("apply commit: %q", subj)
	}
	if st, _ := gitx.Run(t.Context(), proj, "status", "--porcelain"); st != "" {
		t.Fatalf("left uncommitted: %q", st)
	}
	if why := macrosGate([]string{vBank}); !strings.Contains(why, vBank) {
		t.Fatal(why)
	}
	if names, err := h.macrosLeft(t.Context(), store.Project{ID: "p1", Path: proj}, false); err != nil || len(names) != 1 || names[0] != vBank {
		t.Fatalf("left: %v %v", names, err)
	}

	// A changed value is written again where it was applied; a place edited since is a conflict.
	write("resources/lang/en.json", `{"footer.mail": "office@example.org", "other": "office@example.org"}`+"\n")
	varsCall(t, h, "PUT", "/projects/p1/variables", `{"values":{"`+vEmail+`":{"value":"hello@example.org"}}}`, 200)
	out = varsCall(t, h, "POST", "/projects/p1/variables/apply", `{}`, 200)
	ap = out["apply"].(map[string]any)
	if ap["reapplied"] != float64(2) || len(ap["conflicts"].([]any)) != 1 {
		t.Fatalf("reapply: %v", ap)
	}
	terms, _ = os.ReadFile(filepath.Join(proj, "content/pages/terms.md"))
	if strings.Contains(string(terms), "office@") || !strings.Contains(string(terms), "Write to hello@example.org.") {
		t.Fatalf("terms after reapply: %s", terms)
	}
	vars = varsByName(out)
	if vars[vEmail]["appliedCount"] != float64(2) || vars[vEmail]["value"] != "hello@example.org" {
		t.Fatalf("record after reapply: %v", vars[vEmail])
	}
	// Nothing to do: no commit, no change.
	before, _ := gitx.Run(t.Context(), proj, "rev-parse", "HEAD")
	varsCall(t, h, "POST", "/projects/p1/variables/apply", `{}`, 200)
	after, _ := gitx.Run(t.Context(), proj, "rev-parse", "HEAD")
	if before != after {
		t.Fatal("an empty apply made a commit")
	}
}

// A managed site's records are part of the registry; Apply saves them through the site's API (a revision each).
func TestSiteVariablesManagedRecords(t *testing.T) {
	m := newManagedEnv(t)
	m.host.managed.migrate = func(ctx context.Context, _ store.Project, _ templates.Profile, dsn string) error {
		return pgExec(ctx, dsn, append(starterPG, `INSERT INTO migrations (migration, batch) VALUES ('2026_12_07_100001_managed_create_api_tokens', 1)`)...)
	}
	m.host.managed.siteCmd = func(_ context.Context, _ store.Project, args ...string) ([]byte, error) {
		switch args[0] {
		case "managed:token-create":
			return []byte(`{"token":"bty_aaaaaaaaaa_0123456789abcdefghijklmnopqrstuvwxyz0123","record":{"id":"01JTOKEN000000000000000000"}}`), nil
		case "managed:token-list":
			return []byte(`{"data":[]}`), nil
		}
		return []byte(`{}`), nil
	}
	var mu sync.Mutex
	content := "Requisites: [[" + vBank + "]]"
	var puts []string
	m.host.managed.siteClient = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == "GET" && r.URL.Path == "/api/v1/entries":
			return siteAnswer(200, "application/json", `{"data":[{"id":"01PAGE"}],"page":1,"per_page":100,"total":1}`), nil
		case r.Method == "GET" && r.URL.Path == "/api/v1/entries/01PAGE":
			b, _ := json.Marshal(map[string]any{"id": "01PAGE", "kind": "page", "slug": "requisites", "title": "Requisites", "version": 4, "content": content,
				"metadata": map[string]any{"action_label": map[string]any{"value": "Mail [[" + vEmail + "]]"}}})
			return siteAnswer(200, "application/json", string(b)), nil
		case r.Method == "PUT" && r.URL.Path == "/api/v1/entries/01PAGE":
			puts = append(puts, string(raw)+" source="+r.Header.Get("X-Buildy-Source"))
			var patch map[string]any
			_ = json.Unmarshal(raw, &patch)
			if c, ok := patch["content"].(string); ok {
				content = c
			}
			return siteAnswer(200, "application/json", `{"id":"01PAGE","version":5}`), nil
		}
		return siteAnswer(404, "application/json", `{"message":"nope"}`), nil
	})}
	base := "/projects/" + m.id
	if code, out := call(t, m.host, "POST", base+"/managed/switch", map[string]any{}); code != 202 {
		t.Fatalf("switch: %d %v", code, out)
	}
	if out := m.waitState(t, "on", "failed"); out["state"] != "on" {
		t.Fatalf("switch: %v\n%s", out, m.log())
	}
	out := varsCall(t, m.host, "GET", base+"/variables", "", 200)
	vars := varsByName(out)
	if out["managed"] != true || vars[vBank]["count"] != float64(1) || vars[vEmail]["places"].([]any)[0] != "db:01PAGE/metadata.action_label:1" {
		t.Fatalf("registry: %v", out)
	}
	entries := out["entries"].(map[string]any)
	if entries["01PAGE"].(map[string]any)["slug"] != "requisites" {
		t.Fatalf("entries: %v", entries)
	}
	p, _ := m.host.opts.Store.Project(m.id)
	if names, err := m.host.macrosLeft(t.Context(), p, true); err != nil || len(names) != 2 {
		t.Fatalf("gate: %v %v", names, err)
	}
	varsCall(t, m.host, "PUT", base+"/variables", `{"values":{"`+vBank+`":{"value":"Test Bank","source":"test"}}}`, 200)
	out = varsCall(t, m.host, "POST", base+"/variables/apply", `{}`, 200)
	ap := out["apply"].(map[string]any)
	if len(ap["records"].([]any)) != 1 || len(puts) != 1 || !strings.Contains(puts[0], `"content":"Requisites: Test Bank"`) ||
		!strings.Contains(puts[0], `"version":4`) || strings.Contains(puts[0], "metadata") || !strings.HasSuffix(puts[0], "source=studio") {
		t.Fatalf("apply: %v %v", ap, puts)
	}
	vars = varsByName(out)
	if vars[vBank]["status"] != "applied" || vars[vBank]["appliedPlaces"].([]any)[0] != "db:01PAGE/content" {
		t.Fatalf("after: %v", vars[vBank])
	}
	if names, err := m.host.macrosLeft(t.Context(), p, true); err != nil || len(names) != 1 || names[0] != vEmail {
		t.Fatalf("gate after: %v %v", names, err)
	}
	// A stopped site: the registry says so, Apply and the gate refuse rather than guess.
	m.preview.status = func(int) PreviewStatus { return PreviewStatus{Status: "stopped"} }
	out = varsCall(t, m.host, "GET", base+"/variables", "", 200)
	if out["siteRunning"] != false || out["dbError"] == nil {
		t.Fatalf("stopped: %v", out)
	}
	varsCall(t, m.host, "POST", base+"/variables/apply", `{}`, 409)
	if _, err := m.host.macrosLeft(t.Context(), p, true); err == nil {
		t.Fatal("the gate must refuse when records cannot be read")
	}
}
