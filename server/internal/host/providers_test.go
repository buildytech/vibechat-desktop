package host

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/buildytech/vibechat-desktop/server/internal/credentials"
	"github.com/buildytech/vibechat-desktop/server/internal/providers"
)

const hostRuContour = `{
  "contour": "ru",
  "runtime": "pi",
  "runtimes": ["pi"],
  "provider": "openai",
  "openai": [{"id": "cloudru", "label": "Cloud.ru", "baseUrl": "https://foundation-models.api.cloud.ru/v1", "keyEnv": "VIBECHAT_CLOUDRU_KEY", "jurisdiction": "ru",
    "models": [{"id": "gigachat-4", "label": "GigaChat-4", "upstream": "GigaChat/GigaChat-4-708B-A41", "contextWindow": 1000000, "maxTokens": 8192}]}]
}
`

func TestProvidersRoutes(t *testing.T) {
	e := newEnv(t, pinnedSeam(t), true)
	if code, _ := call(t, e.host, "GET", "/me/agents/pi/providers", nil); code != http.StatusNotFound {
		t.Fatalf("without an editor: %d", code)
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "contour.json")
	if err := os.WriteFile(file, []byte(hostRuContour), 0o600); err != nil {
		t.Fatal(err)
	}
	creds, _ := credentials.Load()
	restarted := make(chan struct{}, 1)
	e.host.opts.Providers = providers.New(file, filepath.Join(dir, "secrets", "credentials"), creds, nil, func() { restarted <- struct{}{} })

	code, out := call(t, e.host, "GET", "/me/agents/pi/providers", nil)
	if code != 200 || out["editable"] != true || out["pending"] != false || len(out["providers"].([]any)) != 1 {
		t.Fatalf("%d %v", code, out)
	}
	// The ru contour refuses a non-ru zone with a reason.
	code, out = call(t, e.host, "PUT", "/me/agents/pi/providers/or", map[string]any{"preset": "openrouter", "key": "sk-or-secret",
		"models": []any{map[string]any{"upstream": "x/y"}}})
	if code != http.StatusConflict || !strings.Contains(out["error"].(string), "ru") {
		t.Fatalf("policy: %d %v", code, out)
	}
	// A custom ru provider: the key is stored and never answered.
	code, out = call(t, e.host, "PUT", "/me/agents/pi/providers/mine", map[string]any{"preset": "custom", "label": "Mine",
		"baseUrl": "https://llm.ru.example/v1", "jurisdiction": "ru", "key": "sk-mine-secret",
		"models": []any{map[string]any{"upstream": "m-1", "label": "M 1"}}})
	if code != 200 || strings.Contains(mustJSON(out), "sk-mine-secret") || out["pending"] != true {
		t.Fatalf("save: %d %v", code, out)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "secrets", "credentials", "VIBECHAT_MINE_KEY")); err != nil || string(b) == "" {
		t.Fatalf("key file: %v", err)
	}
	if code, out = call(t, e.host, "PUT", "/me/agents/pi/default", map[string]any{"provider": "mine", "model": ""}); code != 200 ||
		out["default"].(map[string]any)["provider"] != "mine" {
		t.Fatalf("default: %d %v", code, out)
	}
	if code, out = call(t, e.host, "POST", "/me/agents/pi/providers/test", map[string]any{"preset": "openrouter", "key": "k"}); code != 200 ||
		out["ok"] != false || out["code"] != "policy" {
		t.Fatalf("test policy: %d %v", code, out)
	}
	if code, out = call(t, e.host, "POST", "/me/agents/pi/apply", nil); code != http.StatusAccepted || out["restarting"] != true {
		t.Fatalf("apply: %d %v", code, out)
	}
	select {
	case <-restarted:
	case <-time.After(3 * time.Second):
		t.Fatal("no restart")
	}
	if code, out = call(t, e.host, "DELETE", "/me/agents/pi/providers/cloudru", nil); code != 200 || len(out["providers"].([]any)) != 1 {
		t.Fatalf("remove: %d %v", code, out)
	}
}
