package providers

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/buildytech/vibechat-desktop/server/internal/contour"
	"github.com/buildytech/vibechat-desktop/server/internal/credentials"
)

const ruContour = `{
  "contour": "ru",
  "runtime": "pi",
  "runtimes": ["pi"],
  "provider": "gigachat",
  "gigachat": {"scope": "GIGACHAT_API_PERS", "models": [{"id": "gigachat-2-max", "label": "GigaChat 2 Max", "upstream": "GigaChat-2-Max", "contextWindow": 131072, "maxTokens": 8192}]},
  "openai": [{"id": "cloudru", "label": "Cloud.ru", "baseUrl": "https://foundation-models.api.cloud.ru/v1", "keyEnv": "VIBECHAT_CLOUDRU_KEY", "jurisdiction": "ru",
    "models": [{"id": "gigachat-4", "label": "GigaChat-4", "upstream": "GigaChat/GigaChat-4-708B-A41", "contextWindow": 1000000, "maxTokens": 8192}]}]
}
`

func editor(t *testing.T, doc string) (*Editor, *int) {
	t.Helper()
	dir := t.TempDir()
	file := filepath.Join(dir, "contour.json")
	if doc != "" {
		if err := os.WriteFile(file, []byte(doc), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	creds, _ := credentials.Load()
	creds.Set("VIBECHAT_CLOUDRU_KEY", "stored-cloudru", "test")
	restarts := 0
	return New(file, filepath.Join(dir, "secrets", "credentials"), creds, nil, func() { restarts++ }), &restarts
}

func ptr(s string) *string { return &s }

func status(t *testing.T, err error) int {
	t.Helper()
	var pe *Error
	if !errors.As(err, &pe) {
		t.Fatalf("not a providers error: %v", err)
	}
	return pe.Status
}

func TestStateShowsPolicyAndNeverAKey(t *testing.T) {
	e, _ := editor(t, ruContour)
	s, err := e.State()
	if err != nil {
		t.Fatal(err)
	}
	if !s.Editable || s.Pending || s.Policy.Contour != "ru" || s.Policy.Reason == "" {
		t.Fatalf("state %+v", s)
	}
	if len(s.Providers) != 2 || s.Providers[0].ID != "gigachat" || !s.Providers[0].Default || s.Providers[1].ID != "cloudru" {
		t.Fatalf("providers %+v", s.Providers)
	}
	if s.Providers[0].KeySet || !s.Providers[1].KeySet {
		t.Fatalf("key state %+v", s.Providers)
	}
	if got := strings.Join(s.Providers[0].Hosts, ","); got != "api.giga.chat,ngw.devices.sberbank.ru:9443" {
		t.Fatalf("gigachat hosts %s", got)
	}
	if s.Default.Provider != "gigachat" || s.Default.Model != "gigachat-2-max" {
		t.Fatalf("default %+v", s.Default)
	}
	allowed := map[string]bool{}
	for _, p := range s.Presets {
		allowed[p.ID] = p.Allowed
		if !p.Allowed && !strings.Contains(p.Reason, "RU contour") {
			t.Fatalf("%s: reason %q", p.ID, p.Reason)
		}
	}
	if !allowed["gigachat"] || !allowed["cloudru"] || allowed["openrouter"] || allowed["xai"] || !allowed["custom"] {
		t.Fatalf("presets %v", allowed)
	}
	raw, _ := json.Marshal(s)
	if strings.Contains(string(raw), "stored-cloudru") {
		t.Fatal("a key in the state")
	}
}

func TestNoPiContourIsNotEditable(t *testing.T) {
	e, _ := editor(t, "")
	s, err := e.State()
	if err != nil || s.Editable || !strings.Contains(s.Reason, "Edition") {
		t.Fatalf("%+v %v", s, err)
	}
	if _, err := e.Save(SaveInput{ID: "x", Preset: "custom"}); err == nil || status(t, err) != 409 {
		t.Fatalf("save without a contour: %v", err)
	}
}

func TestSaveRespectsTheContourPolicy(t *testing.T) {
	e, _ := editor(t, ruContour)
	in := SaveInput{ID: "openrouter", Preset: "openrouter", Key: ptr("k1"), Models: []ModelPick{{Upstream: "openai/gpt-oss-120b"}}}
	_, err := e.Save(in)
	if err == nil || status(t, err) != 409 || !strings.Contains(err.Error(), "outside the ru contour") {
		t.Fatalf("openrouter in ru: %v", err)
	}
	cus := SaveInput{ID: "immers", Preset: "custom", BaseURL: "https://api.immers.example/v1", Jurisdiction: "eu", Key: ptr("k2"), Models: []ModelPick{{Upstream: "Qwen/Qwen3-Coder"}}}
	if _, err := e.Save(cus); err == nil || status(t, err) != 409 {
		t.Fatalf("custom eu in ru: %v", err)
	}
	if _, err := os.Stat(filepath.Join(e.CredDir, "VIBECHAT_IMMERS_KEY")); err == nil {
		t.Fatal("a refused provider's key was stored")
	}
	// The server refuses such a file at start too.
	if _, err := contour.Parse([]byte(strings.Replace(ruContour, `"jurisdiction": "ru"`, `"jurisdiction": "us"`, 1)), "x"); err == nil {
		t.Fatal("contour accepted a us provider in the ru contour")
	}
}

func TestSaveCustomStoresTheKeyAndKeepsThePrevious(t *testing.T) {
	e, restarts := editor(t, ruContour)
	in := SaveInput{ID: "immers", Preset: "custom", Label: "immers", BaseURL: "https://api.immers.example/v1/", Jurisdiction: "ru",
		Key: ptr("  secret-immers  "), Models: []ModelPick{{Upstream: "Qwen/Qwen3-Coder-480B"}, {Upstream: "deepseek/GigaChat-2-Max", ContextWindow: 65536}}}
	s, err := e.Save(in)
	if err != nil {
		t.Fatal(err)
	}
	if !s.Pending {
		t.Fatal("not pending after a save")
	}
	var p Provider
	for _, x := range s.Providers {
		if x.ID == "immers" {
			p = x
		}
	}
	if p.KeyEnv != "VIBECHAT_IMMERS_KEY" || !p.KeySet || p.BaseURL != "https://api.immers.example/v1" || p.Jurisdiction != "ru" || p.Default {
		t.Fatalf("saved %+v", p)
	}
	// Model ids are unique across the providers: gigachat-2-max is GigaChat's.
	if len(p.Models) != 2 || p.Models[0].ID != "qwen3-coder-480b" || p.Models[1].ID != "gigachat-2-max-2" || p.Models[1].ContextWindow != 65536 {
		t.Fatalf("models %+v", p.Models)
	}
	fi, err := os.Stat(filepath.Join(e.CredDir, "VIBECHAT_IMMERS_KEY"))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("key file %v %v", fi, err)
	}
	raw, _ := os.ReadFile(filepath.Join(e.CredDir, "VIBECHAT_IMMERS_KEY"))
	if string(raw) != "secret-immers\n" || e.Creds.Getenv("VIBECHAT_IMMERS_KEY") != "secret-immers" {
		t.Fatalf("key %q", raw)
	}
	cont, _ := os.ReadFile(e.File)
	if strings.Contains(string(cont), "secret") {
		t.Fatal("a key in contour.json")
	}
	if prev, err := os.ReadFile(e.File + ".prev"); err != nil || string(prev) != ruContour {
		t.Fatalf("contour.json.prev %v", err)
	}
	// Again without a key: the stored one stays; a label change only.
	in.Key, in.Label = nil, "immers (RU)"
	if _, err := e.Save(in); err != nil {
		t.Fatal(err)
	}
	if e.Creds.Getenv("VIBECHAT_IMMERS_KEY") != "secret-immers" {
		t.Fatal("the key changed")
	}
	// A new provider without a key is refused; an empty key is refused.
	if _, err := e.Save(SaveInput{ID: "other", Preset: "custom", BaseURL: "https://o.example/v1", Jurisdiction: "ru", Models: []ModelPick{{Upstream: "m"}}}); err == nil || status(t, err) != 400 {
		t.Fatalf("no key: %v", err)
	}
	if _, err := e.Save(SaveInput{ID: "immers", Preset: "custom", BaseURL: "https://api.immers.example/v1", Jurisdiction: "ru", Key: ptr(" "), Models: []ModelPick{{Upstream: "m"}}}); err == nil {
		t.Fatal("empty key accepted")
	}
	if _, err := e.Save(SaveInput{ID: "plain", Preset: "custom", BaseURL: "http://o.example/v1", Jurisdiction: "ru", Key: ptr("k"), Models: []ModelPick{{Upstream: "m"}}}); err == nil {
		t.Fatal("http base URL accepted")
	}
	// Apply restarts once; with nothing changed it does not.
	if ok, err := e.Apply(); err != nil || !ok || *restarts != 1 {
		t.Fatalf("apply %v %v %d", ok, err, *restarts)
	}
	e2 := New(e.File, e.CredDir, e.Creds, nil, func() { *restarts++ })
	if ok, err := e2.Apply(); err != nil || ok || *restarts != 1 {
		t.Fatalf("apply unchanged %v %v %d", ok, err, *restarts)
	}
}

func TestDefaultAndRemove(t *testing.T) {
	e, _ := editor(t, ruContour)
	s, err := e.SetDefault("cloudru", "gigachat-4")
	if err != nil {
		t.Fatal(err)
	}
	if s.Default.Provider != "cloudru" || s.Providers[0].ID != "cloudru" {
		t.Fatalf("default %+v", s.Default)
	}
	c, err := contour.Load(e.File)
	if err != nil || c.Provider != "openai" || c.ProviderIDs()[0] != "cloudru" {
		t.Fatalf("file %+v %v", c.ProviderIDs(), err)
	}
	if _, err := e.SetDefault("cloudru", "nope"); err == nil {
		t.Fatal("unknown model accepted")
	}
	if err := os.MkdirAll(e.CredDir, 0o700); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(e.CredDir, "VIBECHAT_CLOUDRU_KEY"), []byte("x\n"), 0o600)
	s, err = e.Remove("cloudru")
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Providers) != 1 || s.Providers[0].ID != "gigachat" || s.Default.Provider != "gigachat" {
		t.Fatalf("after remove %+v", s.Providers)
	}
	if _, err := os.Stat(filepath.Join(e.CredDir, "VIBECHAT_CLOUDRU_KEY")); !os.IsNotExist(err) || e.Creds.Has("VIBECHAT_CLOUDRU_KEY") {
		t.Fatal("the removed provider's key stayed")
	}
	if _, err := e.Remove("gigachat"); err == nil || status(t, err) != 409 {
		t.Fatalf("removed the last provider: %v", err)
	}
	if _, err := e.Remove("nope"); err == nil || status(t, err) != 404 {
		t.Fatalf("unknown provider: %v", err)
	}
}

func TestSaveGigaChatScopeAndDefault(t *testing.T) {
	e, _ := editor(t, strings.Replace(ruContour, `"provider": "gigachat"`, `"provider": "openai"`, 1))
	in := SaveInput{ID: "gigachat", Preset: "gigachat", Scope: "GIGACHAT_API_B2B", Key: ptr("auth-key"), MakeDefault: true,
		Models: []ModelPick{{Upstream: "GigaChat-2-Pro"}, {Upstream: "GigaChat-2-Max"}}}
	s, err := e.Save(in)
	if err != nil {
		t.Fatal(err)
	}
	if s.Providers[0].ID != "gigachat" || s.Providers[0].Scope != "GIGACHAT_API_B2B" || s.Default.Model != "gigachat-2-pro" {
		t.Fatalf("%+v %+v", s.Providers[0], s.Default)
	}
	if !e.Creds.Has(contour.EnvGigaChatKey) {
		t.Fatal("GigaChat key not stored")
	}
	if _, err := e.Save(SaveInput{ID: "gigachat", Preset: "gigachat", Scope: "ANY", Models: in.Models}); err == nil {
		t.Fatal("bad scope accepted")
	}
	if _, err := e.Save(SaveInput{ID: "sber", Preset: "gigachat", Scope: "GIGACHAT_API_PERS", Key: ptr("k"), Models: in.Models}); err == nil {
		t.Fatal("GigaChat under another id accepted")
	}
}

func TestModelID(t *testing.T) {
	taken := map[string]bool{}
	for in, want := range map[string]string{"openai/gpt-oss-120b": "gpt-oss-120b", "GigaChat/GigaChat-4-708B-A41": "gigachat-4-708b-a41", "grok-4.20-0309": "grok-4.20-0309", "__x__": "x", "-": "m-"} {
		if got := modelID(in, taken); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
	if got := modelID("other/gpt-oss-120b", taken); got != "gpt-oss-120b-2" {
		t.Errorf("duplicate: %s", got)
	}
}

// fakeProvider answers GET /models and GigaChat's OAuth; dial redirects every host to it.
func fakeProvider(t *testing.T, wantAuth string) {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v2/oauth":
			if r.Header.Get("Authorization") == "Basic not-base64" {
				w.WriteHeader(400) // the real OAuth: an authorization key it cannot decode
				return
			}
			if r.Header.Get("Authorization") != "Basic giga-auth" || r.FormValue("scope") != "GIGACHAT_API_PERS" {
				w.WriteHeader(401)
				return
			}
			_, _ = w.Write([]byte(`{"access_token":"tok-1","expires_at":4102444800000}`))
		case strings.HasSuffix(r.URL.Path, "/models"):
			if r.Header.Get("Authorization") != wantAuth {
				w.WriteHeader(401)
				_, _ = w.Write([]byte(`{"error":"bad key ` + r.Header.Get("Authorization") + `"}`))
				return
			}
			_, _ = w.Write([]byte(`{"data":[{"id":"zeta"},{"id":"alpha","context_length":32768}]}`))
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	addr := srv.Listener.Addr().String()
	old := NewClient
	NewClient = func(hosts []string, ca string) (*http.Client, error) {
		d := &net.Dialer{}
		tr := &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // test server
			DialContext: func(ctx context.Context, network, a string) (net.Conn, error) {
				h, _, _ := net.SplitHostPort(a)
				ok := false
				for _, x := range hosts {
					ok = ok || x == h
				}
				if !ok {
					return nil, errors.New("egress policy: not a host of this provider")
				}
				return d.DialContext(ctx, network, addr)
			}}
		return &http.Client{Transport: tr}, nil
	}
	t.Cleanup(func() { NewClient = old })
}

func TestProbeCustomAndStoredKey(t *testing.T) {
	fakeProvider(t, "Bearer stored-cloudru")
	e, _ := editor(t, ruContour)
	r := e.Test(context.Background(), TestInput{ID: "cloudru", Preset: "cloudru"})
	if !r.OK || len(r.Models) != 2 || r.Models[0].ID != "alpha" || r.Models[0].ContextWindow != 32768 {
		t.Fatalf("stored key: %+v", r)
	}
	r = e.Test(context.Background(), TestInput{Preset: "custom", BaseURL: "https://api.ru.example/v1", Key: "wrong-key-123"})
	if r.OK || r.Code != "key_refused" || strings.Contains(r.Error, "wrong-key-123") {
		t.Fatalf("wrong key: %+v", r)
	}
	if got := strings.Join(r.Hosts, ","); got != "api.ru.example" {
		t.Fatalf("hosts %s", got)
	}
	r = e.Test(context.Background(), TestInput{Preset: "openrouter", Key: "k"})
	if r.OK || r.Code != "policy" {
		t.Fatalf("openrouter in ru tested: %+v", r)
	}
	r = e.Test(context.Background(), TestInput{Preset: "custom", BaseURL: "http://x/v1", Key: "k"})
	if r.Code != "bad_input" {
		t.Fatalf("http: %+v", r)
	}
}

func TestProbeGigaChatOAuth(t *testing.T) {
	fakeProvider(t, "Bearer tok-1")
	e, _ := editor(t, ruContour)
	r := e.Test(context.Background(), TestInput{Preset: "gigachat", Scope: "GIGACHAT_API_PERS", Key: "giga-auth"})
	if !r.OK || len(r.Models) != 2 {
		t.Fatalf("gigachat: %+v", r)
	}
	r = e.Test(context.Background(), TestInput{Preset: "gigachat", Scope: "GIGACHAT_API_PERS", Key: "nope-nope"})
	if r.OK || r.Code != "key_refused" {
		t.Fatalf("gigachat wrong key: %+v", r)
	}
	r = e.Test(context.Background(), TestInput{Preset: "gigachat", Scope: "GIGACHAT_API_PERS", Key: "not-base64"})
	if r.OK || r.Code != "key_refused" || !strings.Contains(r.Error, "authorization key") {
		t.Fatalf("gigachat undecodable key: %+v", r)
	}
}

func TestProbeUnreachable(t *testing.T) {
	old := NewClient
	NewClient = func(hosts []string, ca string) (*http.Client, error) {
		return &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, n, a string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", "127.0.0.1:1")
		}}}, nil
	}
	t.Cleanup(func() { NewClient = old })
	e, _ := editor(t, ruContour)
	r := e.Test(context.Background(), TestInput{Preset: "custom", BaseURL: "https://api.ru.example/v1", Key: "k"})
	if r.OK || r.Code != "egress_blocked" || !strings.Contains(r.Error, "egress allowlist") || r.Egress == nil ||
		strings.Join(r.Egress.Hosts, ",") != "api.ru.example" || r.Egress.Reason != "provider:custom" {
		t.Fatalf("%+v", r)
	}
	r = e.Test(context.Background(), TestInput{ID: "mine", Preset: "custom", BaseURL: "https://llm.ru.example:8443/v1", Key: "k"})
	if r.Egress == nil || strings.Join(r.Egress.Hosts, ",") != "llm.ru.example:8443" || r.Egress.Reason != "provider:mine" {
		t.Fatalf("%+v", r.Egress)
	}
}
