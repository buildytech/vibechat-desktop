package host

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/buildytech/vibechat-desktop/server/internal/store"
	"github.com/buildytech/vibechat-desktop/server/internal/templates"
)

// The site's token commands are faked: the starter's own tests cover them (managed_tokens_test.go there).
func TestManagedTokensGoThroughTheSiteCommands(t *testing.T) {
	m := newManagedEnv(t)
	// The add-on's own migration exists only on PostgreSQL: the verify step accepts migrations SQLite never ran.
	m.host.managed.migrate = func(ctx context.Context, _ store.Project, _ templates.Profile, dsn string) error {
		return pgExec(ctx, dsn, append(starterPG, `INSERT INTO migrations (migration, batch) VALUES ('2026_12_07_100001_managed_create_api_tokens', 1)`)...)
	}
	const secret = "bty_abcdefghij_0123456789abcdefghijklmnopqrstuvwxyz0123"
	var mu sync.Mutex
	var calls [][]string
	m.host.managed.siteCmd = func(_ context.Context, _ store.Project, args ...string) ([]byte, error) {
		mu.Lock()
		calls = append(calls, args)
		mu.Unlock()
		switch args[0] {
		case "managed:token-list":
			return []byte(`{"data":[{"id":"01JTOKEN0000000000000000AA","name":"agent","prefix":"bty_abcdefghij","scopes":["entries:read"],"expires_at":"2027-03-01T00:00:00Z","created_at":"2026-12-01T00:00:00Z"}]}`), nil
		case "managed:token-create":
			return []byte(`{"token":"` + secret + `","record":{"id":"01JTOKEN0000000000000000AB","name":"x","prefix":"bty_abcdefghij","scopes":["entries:read"],"expires_at":"2027-03-01T00:00:00Z","created_at":"2026-12-01T00:00:00Z"}}`), nil
		case "managed:token-revoke":
			if args[1] == "01JTOKEN0000000000000000AA" {
				return []byte(`{"revoked":true}`), nil
			}
			return nil, context.Canceled
		}
		return nil, context.Canceled
	}
	base := "/projects/" + m.id + "/managed/tokens"
	if code, _ := call(t, m.host, "GET", base, nil); code != 409 {
		t.Fatalf("tokens of an unmanaged project: %d", code)
	}
	if code, out := call(t, m.host, "POST", "/projects/"+m.id+"/managed/switch", map[string]any{}); code != 202 {
		t.Fatalf("switch: %d %v", code, out)
	}
	if out := m.waitState(t, "on", "failed"); out["state"] != "on" {
		t.Fatalf("switch with the add-on's extra migration: %v\n%s", out, m.log())
	}

	code, out := call(t, m.host, "GET", base, nil)
	if code != 200 || len(out["data"].([]any)) != 1 || len(out["scopes"].([]any)) == 0 {
		t.Fatalf("list: %d %v", code, out)
	}
	// The presets come from the shared MCP contract: the recommended one is the default and never mints tokens.
	presets, _ := out["presets"].([]any)
	if len(presets) < 2 {
		t.Fatalf("presets: %v", out["presets"])
	}
	first := presets[0].(map[string]any)
	if first["id"] != "recommended" || first["default"] != true || len(first["tools"].([]any)) == 0 {
		t.Fatalf("the default preset: %v", first)
	}
	for _, p := range presets {
		for _, s := range p.(map[string]any)["scopes"].([]any) {
			if s == "tokens:write" {
				t.Fatalf("a preset grants tokens:write: %v", p)
			}
		}
	}
	for _, bad := range []map[string]any{
		{"name": "", "scopes": []string{"entries:read"}},
		{"name": "x", "scopes": []string{}},
		{"name": "x", "scopes": []string{"root"}},
		{"name": "x", "scopes": []string{"entries:read"}, "days": 400},
	} {
		if code, out := call(t, m.host, "POST", base, bad); code != 400 {
			t.Fatalf("bad token request %v: %d %v", bad, code, out)
		}
	}
	code, out = call(t, m.host, "POST", base, map[string]any{"name": "Claude on my laptop", "scopes": []string{"entries:read", "entries:write"}, "days": 30})
	if code != 201 || out["token"] != secret || out["record"] == nil || out["connect"] == nil {
		t.Fatalf("create: %d %v", code, out)
	}
	mu.Lock()
	last := calls[len(calls)-1]
	mu.Unlock()
	if strings.Join(last, " ") != "managed:token-create --name Claude on my laptop --scopes entries:read,entries:write --days 30" {
		t.Fatalf("create argv: %q", last)
	}
	if code, _ := call(t, m.host, "DELETE", base+"/01JTOKEN0000000000000000AA", nil); code != 204 {
		t.Fatalf("revoke: %d", code)
	}
	if code, _ := call(t, m.host, "DELETE", base+"/01JTOKEN0000000000000000ZZ", nil); code != 404 {
		t.Fatalf("revoke of an unknown token: %d", code)
	}
	if code, _ := call(t, m.host, "DELETE", base+"/not;an;id", nil); code != 400 {
		t.Fatalf("revoke of a bad id: %d", code)
	}
	if strings.Contains(m.log(), secret) {
		t.Fatal("a token secret reached the host log")
	}
}
