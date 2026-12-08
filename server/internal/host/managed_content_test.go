package host

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/buildytech/vibechat-desktop/server/internal/store"
	"github.com/buildytech/vibechat-desktop/server/internal/templates"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type suffixPreview struct{ *envPreview }

func (suffixPreview) PublicSuffix() string { return "preview.app.example" }

func siteAnswer(status int, ctype, body string) *http.Response {
	h := http.Header{}
	if ctype != "" {
		h.Set("Content-Type", ctype)
	}
	return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(body))}
}

// The editor's routes call the site's API through the preview with the host's own token (the site is faked here: the
// starter's tests cover its API).
func TestManagedContentGoesThroughTheSiteWithTheHostsToken(t *testing.T) {
	m := newManagedEnv(t)
	m.host.managed.migrate = func(ctx context.Context, _ store.Project, _ templates.Profile, dsn string) error {
		return pgExec(ctx, dsn, append(starterPG, `INSERT INTO migrations (migration, batch) VALUES ('2026_12_07_100001_managed_create_api_tokens', 1)`)...)
	}
	secrets := []string{"bty_aaaaaaaaaa_0123456789abcdefghijklmnopqrstuvwxyz0123", "bty_bbbbbbbbbb_0123456789abcdefghijklmnopqrstuvwxyz0123",
		"bty_cccccccccc_0123456789abcdefghijklmnopqrstuvwxyz0123"}
	var mu sync.Mutex
	issued := 0
	var createArgs, revoked []string
	m.host.managed.siteCmd = func(_ context.Context, _ store.Project, args ...string) ([]byte, error) {
		mu.Lock()
		defer mu.Unlock()
		switch args[0] {
		case "managed:token-list":
			var rows []string
			for i := 0; i < issued; i++ {
				rows = append(rows, fmt.Sprintf(`{"id":"01JTOKEN00000000000000000%d","name":"BuildY Studio editor","prefix":"x","scopes":[],"expires_at":"","created_at":""}`, i))
			}
			rows = append(rows, `{"id":"01JTOKEN0000000000000000ZZ","name":"Someone else","prefix":"y","scopes":[],"expires_at":"","created_at":""}`)
			return []byte(`{"data":[` + strings.Join(rows, ",") + `]}`), nil
		case "managed:token-revoke":
			revoked = append(revoked, args[1])
			return []byte(`{}`), nil
		case "managed:token-create":
		default:
			return nil, context.Canceled
		}
		createArgs = args
		tok := secrets[issued]
		issued++
		return []byte(`{"token":"` + tok + `","record":{"id":"01JTOKEN00000000000000000` + strconv.Itoa(issued-1) + `"}}`), nil
	}
	var seen []*http.Request
	var bodies []string
	m.host.managed.siteClient = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		seen = append(seen, r)
		bodies = append(bodies, string(raw))
		n := len(seen)
		mu.Unlock()
		auth := r.Header.Get("Authorization")
		switch {
		case r.URL.Path == "/media/01abcdefghij.png":
			return siteAnswer(200, "image/png", "\x89PNG"), nil
		case r.URL.Path == "/media/01abcdefghij.webp":
			return siteAnswer(200, "image/svg+xml", "<svg/>"), nil
		case r.URL.Path == "/api/v1/graph" && auth == "Bearer "+secrets[1]:
			// A token from before the Studio asked for graph:read.
			return siteAnswer(403, "application/json", `{"code":"forbidden","message":"missing scope graph:read"}`), nil
		case r.URL.Path == "/api/v1/graph":
			return siteAnswer(200, "application/json", `{"nodes":[{"id":"route:/","type":"route"}],"edges":[]}`), nil
		case n == 3 && auth == "Bearer "+secrets[0]:
			// The site no longer knows the first token: the host issues another and retries.
			return siteAnswer(401, "application/json", `{"code":"unauthorized","message":"bad token"}`), nil
		case r.Method == "PUT" && strings.Contains(string(raw), `"title":""`):
			return siteAnswer(422, "application/json", `{"status":422,"code":"invalid","message":"title is required","field":"title"}`), nil
		case r.Method == "PUT":
			return siteAnswer(200, "application/json", `{"id":"01ENTRY","version":2}`), nil
		}
		return siteAnswer(200, "application/json", `{"data":[],"page":1,"per_page":20,"total":0}`), nil
	})}

	base := "/projects/" + m.id + "/managed"
	if code, _ := call(t, m.host, "GET", base+"/entries", nil); code != 409 {
		t.Fatalf("entries of an unmanaged project: %d", code)
	}
	if code, out := call(t, m.host, "POST", base+"/switch", map[string]any{}); code != 202 {
		t.Fatalf("switch: %d %v", code, out)
	}
	if out := m.waitState(t, "on", "failed"); out["state"] != "on" {
		t.Fatalf("switch: %v\n%s", out, m.log())
	}

	if code, out := call(t, m.host, "GET", base+"/entries?kind=post&evil=1&q=hello", nil); code != 200 || out["total"] != float64(0) {
		t.Fatalf("list: %d %v", code, out)
	}
	r0 := seen[0]
	if r0.URL.Host != "127.0.0.1:80" || r0.Host != "site.test" || r0.URL.Path != "/api/v1/entries" || r0.URL.Query().Get("kind") != "post" ||
		r0.URL.Query().Has("evil") || r0.Header.Get("Authorization") != "Bearer "+secrets[0] || r0.Header.Get("Sec-Fetch-Site") != "same-origin" {
		t.Fatalf("the site call: %v %v %v", r0.URL, r0.Host, r0.Header)
	}
	if strings.Join(createArgs, " ") != "managed:token-create --name BuildY Studio editor --scopes "+strings.Join(studioScopes, ",")+" --days 90" {
		t.Fatalf("token argv: %q", createArgs)
	}
	tokFile := filepath.Join(m.secrets, m.id+".studio-token")
	if st, err := os.Stat(tokFile); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("the Studio token file: %v %v", st, err)
	}

	// A save by the owner is a studio revision; an accepted suggestion an agent one.
	if code, out := call(t, m.host, "PUT", base+"/entries/01ENTRY", map[string]any{"title": "New"}); code != 200 || out["version"] != float64(2) {
		t.Fatalf("save: %d %v", code, out)
	}
	if seen[1].Header.Get("X-Buildy-Source") != "studio" || bodies[1] != `{"title":"New"}` || seen[1].Header.Get("Content-Type") != "application/json" {
		t.Fatalf("the save call: %v %q", seen[1].Header, bodies[1])
	}
	// The third call meets a 401: a new token, the same call again.
	if code, out := call(t, m.host, "PUT", base+"/entries/01ENTRY?source=agent", map[string]any{"title": "Agent"}); code != 200 {
		t.Fatalf("save after a refused token: %d %v", code, out)
	}
	if issued != 2 || seen[3].Header.Get("Authorization") != "Bearer "+secrets[1] || seen[3].Header.Get("X-Buildy-Source") != "agent" {
		t.Fatalf("reissue: %d %v", issued, seen[3].Header)
	}
	if code, out := call(t, m.host, "PUT", base+"/entries/01ENTRY", map[string]any{"title": ""}); code != 422 || out["error"] != "title is required" || out["field"] != "title" {
		t.Fatalf("a refused save: %d %v", code, out)
	}
	if code, _ := call(t, m.host, "GET", base+"/entries/bad;id", nil); code != 400 {
		t.Fatalf("bad entry id: %d", code)
	}
	if code, _ := call(t, m.host, "GET", base+"/entries/01ENTRY/revisions", nil); code != 200 || seen[len(seen)-1].URL.RawQuery != "entry_id=01ENTRY" {
		t.Fatalf("revisions: %d %v", code, seen[len(seen)-1].URL)
	}

	// The graph: a 403 for an older token without graph:read reissues it once.
	if code, out := call(t, m.host, "GET", base+"/graph", nil); code != 200 || len(out["nodes"].([]any)) != 1 || issued != 3 {
		t.Fatalf("graph: %d %v (issued %d)", code, out, issued)
	}
	// The manifest (record kinds and their fields) for the Studio's kind picker.
	if code, _ := call(t, m.host, "GET", base+"/manifest", nil); code != 200 || seen[len(seen)-1].URL.Path != "/api/v1/manifest" {
		t.Fatalf("manifest: %d %v", code, seen[len(seen)-1].URL)
	}
	// each reissue revoked the Studio's older tokens, never the new one or someone else's
	got := strings.Join(revoked, " ")
	if !strings.Contains(got, "01JTOKEN000000000000000000") || !strings.Contains(got, "01JTOKEN000000000000000001") ||
		strings.Contains(got, "01JTOKEN000000000000000002") || strings.Contains(got, "ZZ") {
		t.Fatalf("revoked: %v", revoked)
	}

	// Images: only the site's own raster files.
	rec := httptest.NewRecorder()
	m.host.ServeHTTP(rec, httptest.NewRequest("GET", "/runtime/v1"+base+"/media/01abcdefghij.png", nil))
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "image/png" || rec.Body.String() != "\x89PNG" {
		t.Fatalf("image: %d %v", rec.Code, rec.Header())
	}
	for _, bad := range []string{"01abcdefghij.webp", "x.svg", "..%2Fsecret.png"} {
		if code, _ := call(t, m.host, "GET", base+"/media/"+bad, nil); code != 404 && code != 400 {
			t.Fatalf("image %s: %d", bad, code)
		}
	}

	// The built-in agent's draft: a file in the chat's work folder, read back as the agent left it.
	s := store.Session{ID: "01SESSION", ProjectID: m.id, CreatedAt: store.Now(), UpdatedAt: store.Now()}
	if err := m.host.opts.Store.PutSession(s); err != nil {
		t.Fatal(err)
	}
	draft := map[string]any{"title": `Say "hi"`, "excerpt": "Short", "cover": "/media/a.png", "content": "# Hello\n\nText.",
		"media": []map[string]any{{"url": "/media/a.png", "alt": "A [cover]"}, {"url": "javascript:x", "alt": "no"}}}
	if code, out := call(t, m.host, "PUT", base+"/drafts/01SESSION/01ENTRY", draft); code != 200 || out["path"] != ".vibechat/content/01ENTRY.md" {
		t.Fatalf("put draft: %d %v", code, out)
	}
	file := filepath.Join(m.dir, ".vibechat", "content", "01ENTRY.md")
	raw, err := os.ReadFile(file)
	if err != nil || !strings.HasPrefix(string(raw), "---\ntitle: \"Say \\\"hi\\\"\"\n") || !strings.HasSuffix(string(raw), "# Hello\n\nText.") {
		t.Fatalf("draft file: %q %v", raw, err)
	}
	media, _ := os.ReadFile(filepath.Join(m.dir, ".vibechat", "content", "media.md"))
	if !strings.Contains(string(media), "![A cover](/media/a.png)") || strings.Contains(string(media), "javascript") {
		t.Fatalf("media list: %s", media)
	}
	if err := os.WriteFile(file, []byte("---\ntitle: Better title\nexcerpt: 'It''s short'\ncover: \"/media/a.png\"\n---\n\n# Hello\n\nBetter text.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out := call(t, m.host, "GET", base+"/drafts/01SESSION/01ENTRY", nil)
	if code != 200 || out["title"] != "Better title" || out["excerpt"] != "It's short" || out["cover"] != "/media/a.png" || out["content"] != "# Hello\n\nBetter text.\n" {
		t.Fatalf("get draft: %d %v", code, out)
	}
	if code, _ := call(t, m.host, "GET", base+"/drafts/01NOSESSION/01ENTRY", nil); code != 404 {
		t.Fatalf("draft of an unknown chat: %d", code)
	}

	// Connect agent: the public preview name when the server has one.
	p, _ := m.host.opts.Store.Project(m.id)
	if info := m.host.connectInfo(p); info["origin"] != "http://site.test" || info["public"] != false {
		t.Fatalf("connect without a suffix: %v", info)
	}
	m.host.opts.Preview = suffixPreview{m.preview}
	info := m.host.connectInfo(p)
	if info["mcp"] != "https://"+m.id+".preview.app.example/mcp" || info["tunnelOrigin"] != "http://site.test" || info["public"] != true {
		t.Fatalf("connect with a suffix: %v", info)
	}

	logs := m.log()
	for _, sec := range secrets {
		if strings.Contains(logs, sec) {
			t.Fatal("a token reached the host log")
		}
	}
}
