package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const privateEdition = `{"schemaVersion":1,"edition":"t","profile":"private-browser","contour":"ru","dataRegion":"ru","channel":"stable",
"runtimes":["pi"],"templates":["svelte"],"providers":[{"id":"cloudru","label":"Cloud.ru","jurisdiction":"ru",
"baseUrl":"https://foundation-models.api.cloud.ru/v1","keyEnv":"VIBECHAT_CLOUDRU_KEY","quirks":{"echoFields":["tool_state_id"]},
"models":[{"id":"gigachat-4","label":"GigaChat-4","upstream":"GigaChat/GigaChat-4-708B-A41","price":{"inputPer1M":1,"outputPer1M":2}}]}]}`

func mutate(t *testing.T, f func(m map[string]any)) []byte {
	var m map[string]any
	if err := json.Unmarshal([]byte(privateEdition), &m); err != nil {
		t.Fatal(err)
	}
	f(m)
	raw, _ := json.Marshal(m)
	return raw
}

func TestEditionApplyWritesContour(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "edition.json")
	_ = os.WriteFile(f, []byte(privateEdition), 0o600)
	t.Setenv("VIBECHAT_CONTOUR_FILE", "")
	var out, errb bytes.Buffer
	if code := editionCmd(paths{data: dir}, []string{"apply", f}, &out, &errb); code != 0 {
		t.Fatalf("apply: %d %s", code, errb.String())
	}
	raw, err := os.ReadFile(filepath.Join(dir, "contour.json"))
	if err != nil || !strings.Contains(string(raw), `"runtime": "pi"`) || strings.Contains(string(raw), "price") {
		t.Fatalf("contour: %v %s", err, raw)
	}
	if !strings.Contains(out.String(), "VIBECHAT_CLOUDRU_KEY") {
		t.Fatal(out.String())
	}
}

func TestEditionFailsClosed(t *testing.T) {
	cases := map[string]func(m map[string]any){
		"saas profile":     func(m map[string]any) { m["profile"] = "saas-ru" },
		"unknown key":      func(m map[string]any) { m["surprise"] = true },
		"ru with cursor":   func(m map[string]any) { m["runtimes"] = []string{"pi", "cursor-sdk"} },
		"ru data abroad":   func(m map[string]any) { m["dataRegion"] = "eu" },
		"foreign provider": func(m map[string]any) { m["providers"].([]any)[0].(map[string]any)["jurisdiction"] = "us" },
		"bad keyEnv":       func(m map[string]any) { m["providers"].([]any)[0].(map[string]any)["keyEnv"] = "PATH" },
		"plain http": func(m map[string]any) {
			m["providers"].([]any)[0].(map[string]any)["baseUrl"] = "http://example.com/v1"
		},
		"pi no provider": func(m map[string]any) { m["providers"] = []any{} },
		"schema version": func(m map[string]any) { m["schemaVersion"] = 2 },
		"unknown tier":   func(m map[string]any) { m["license"] = "platinum" },
		"unknown level":  func(m map[string]any) { m["security"] = "paranoid" },
	}
	for name, f := range cases {
		if _, err := parseEdition(mutate(t, f)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := parseEdition([]byte(privateEdition)); err != nil {
		t.Fatal(err)
	}
	ok := mutate(t, func(m map[string]any) {
		m["license"] = "regular"
		m["security"] = "hardware"
		m["cursorSdk"] = map[string]any{"keyEnv": "CURSOR_API_KEY"}
	})
	if _, err := parseEdition(ok); err != nil {
		t.Fatalf("license, security and cursorSdk (ADR 0004): %v", err)
	}
	only := mutate(t, func(m map[string]any) {
		m["contour"], m["dataRegion"] = "eu", "eu"
		m["runtimes"] = []string{"cursor-sdk"}
		m["providers"] = []any{}
		m["cursorSdk"] = map[string]any{"keyEnv": "CURSOR_API_KEY"}
	})
	if _, err := parseEdition(only); err != nil {
		t.Fatalf("cursor-only: %v", err)
	}
}
