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
	if code := editionCmd(paths{data: dir}, []string{"apply", "--no-pi", f}, strings.NewReader(""), &out, &errb); code != 0 {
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

// apply --keys-stdin stores the keys (names only in the output), a second apply with another edition keeps them and
// the previous contour, and never touches other files of the data folder.
func TestEditionApplyKeysAndReapply(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("VIBECHAT_CONTOUR_FILE", "")
	t.Setenv("CREDENTIALS_DIRECTORY", "")
	project := filepath.Join(dir, "projects", "garage", "site.txt")
	_ = os.MkdirAll(filepath.Dir(project), 0o755)
	_ = os.WriteFile(project, []byte("keep"), 0o644)
	f := filepath.Join(dir, "in.json")
	_ = os.WriteFile(f, []byte(privateEdition), 0o600)
	secret := "sk-test-0123456789"
	var out, errb bytes.Buffer
	if code := editionCmd(paths{data: dir}, []string{"apply", "--no-pi", "--keys-stdin", f}, strings.NewReader("VIBECHAT_CLOUDRU_KEY="+secret+"\n"), &out, &errb); code != 0 {
		t.Fatalf("apply: %d %s", code, errb.String())
	}
	if strings.Contains(out.String()+errb.String(), secret) {
		t.Fatal("the key was printed")
	}
	if !strings.Contains(out.String(), "every key of the edition is set") {
		t.Fatal(out.String())
	}
	st, err := os.Stat(filepath.Join(dir, "secrets", "credentials", "VIBECHAT_CLOUDRU_KEY"))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("key file: %v %v", err, st)
	}
	// Re-apply: GigaChat first, Cloud.ru second, no keys on stdin.
	giga := mutate(t, func(m map[string]any) {
		ps := m["providers"].([]any)
		g := map[string]any{"id": "gigachat", "label": "GigaChat", "jurisdiction": "ru", "baseUrl": "https://api.giga.chat/v1",
			"keyEnv": "VIBECHAT_GIGACHAT_AUTH_KEY", "gigachat": map[string]any{"scope": "GIGACHAT_API_PERS"},
			"models": []any{map[string]any{"id": "gigachat-2-max", "label": "GigaChat 2 Max", "upstream": "GigaChat-2-Max"}}}
		m["providers"] = append([]any{g}, ps...)
	})
	_ = os.WriteFile(f, giga, 0o600)
	out.Reset()
	if code := editionCmd(paths{data: dir}, []string{"apply", "--no-pi", f}, strings.NewReader(""), &out, &errb); code != 0 {
		t.Fatalf("re-apply: %d %s", code, errb.String())
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "contour.json"))
	for _, want := range []string{`"provider": "gigachat"`, `"scope": "GIGACHAT_API_PERS"`, `"id": "cloudru"`} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("contour lacks %s: %s", want, raw)
		}
	}
	if strings.Contains(string(raw), "api.giga.chat") {
		t.Fatal("the default GigaChat URL is not written")
	}
	if prev, err := os.ReadFile(filepath.Join(dir, "contour.json.prev")); err != nil || strings.Contains(string(prev), "gigachat\"") {
		t.Fatalf("prev: %v %s", err, prev)
	}
	if !strings.Contains(out.String(), "keys not set yet: VIBECHAT_GIGACHAT_AUTH_KEY") || strings.Contains(out.String(), "VIBECHAT_CLOUDRU_KEY,") {
		t.Fatal(out.String())
	}
	if b, _ := os.ReadFile(project); string(b) != "keep" {
		t.Fatal("project touched")
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "edition.json")); !strings.Contains(string(b), "GIGACHAT_API_PERS") {
		t.Fatal("edition copy")
	}
}

func TestEditionGigaChatRules(t *testing.T) {
	g := func(mut func(p map[string]any)) []byte {
		return mutate(t, func(m map[string]any) {
			p := m["providers"].([]any)[0].(map[string]any)
			p["keyEnv"] = "VIBECHAT_GIGACHAT_AUTH_KEY"
			p["gigachat"] = map[string]any{"scope": "GIGACHAT_API_B2B"}
			if mut != nil {
				mut(p)
			}
		})
	}
	if _, err := parseEdition(g(nil)); err != nil {
		t.Fatal(err)
	}
	if _, err := parseEdition(g(func(p map[string]any) { p["keyEnv"] = "VIBECHAT_CLOUDRU_KEY" })); err == nil {
		t.Fatal("wrong GigaChat key name accepted")
	}
	if _, err := parseEdition(g(func(p map[string]any) { p["gigachat"] = map[string]any{"scope": "x", "extra": 1} })); err == nil {
		t.Fatal("unknown gigachat field accepted")
	}
	e, _ := parseEdition(g(func(p map[string]any) { p["gigachat"] = map[string]any{"scope": "WRONG"} }))
	if _, err := contourOf(e, piPaths{}); err == nil {
		t.Fatal("bad scope accepted by the contour check")
	}
}

func TestReadKeysRefusesOtherNames(t *testing.T) {
	if _, err := readKeys(strings.NewReader("PATH=/x\n")); err == nil {
		t.Fatal("PATH accepted")
	}
	k, err := readKeys(strings.NewReader("# c\nCURSOR_API_KEY=a\nVIBECHAT_X_KEY=b\n"))
	if err != nil || k["CURSOR_API_KEY"] != "a" || k["VIBECHAT_X_KEY"] != "b" {
		t.Fatal(k, err)
	}
}

// A re-apply with --no-pi on a server where ensure-pi already ran keeps the installed Node and Pi in the contour.
func TestEditionNoPiKeepsInstalledPi(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "edition.json")
	_ = os.WriteFile(f, []byte(privateEdition), 0o600)
	t.Setenv("VIBECHAT_CONTOUR_FILE", "")
	root := filepath.Join(dir, "opt")
	node, pdir := piDirs(root)
	_ = os.MkdirAll(filepath.Dir(node), 0o755)
	_ = os.WriteFile(node, []byte("#!/bin/sh\n"), 0o755)
	_ = os.MkdirAll(pdir, 0o755)
	var out, errb bytes.Buffer
	if code := editionCmd(paths{data: dir}, []string{"apply", "--no-pi", "--pi-root", root, f}, strings.NewReader(""), &out, &errb); code != 0 {
		t.Fatalf("apply: %d %s", code, errb.String())
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "contour.json"))
	if !strings.Contains(string(raw), pdir) || !strings.Contains(string(raw), node) {
		t.Fatalf("contour without the installed Pi: %s", raw)
	}
}
