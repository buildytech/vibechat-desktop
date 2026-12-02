package host

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/buildytech/vibechat-desktop/server/internal/codingagent"
)

func agentsOf(t *testing.T, out any) (def string, byRuntime map[string]map[string]any) {
	t.Helper()
	m := out.(map[string]any)
	byRuntime = map[string]map[string]any{}
	for _, a := range m["agents"].([]any) {
		e := a.(map[string]any)
		byRuntime[e["runtime"].(string)] = e
	}
	return m["default"].(string), byRuntime
}

func newProject(t *testing.T, e testEnv) string {
	t.Helper()
	_, p := goldenCall(t, e, "POST", "/projects", map[string]any{"name": "x", "templateId": "mini"})
	return "/projects/" + p.(map[string]any)["project"].(map[string]any)["id"].(string) + "/agent"
}

func TestAgentsSettingsChooseEnabledDefaultAndHiddenModels(t *testing.T) {
	pi := newFakePi()
	e := newEnvAgents(t, pinnedSeam(t), true, "", []codingagent.Adapter{pi})
	file := filepath.Join(e.dir, "agents.json")
	e.host.opts.AgentSettingsFile = file

	code, out := goldenCall(t, e, "GET", "/me/agents", nil)
	def, ag := agentsOf(t, out)
	if code != 200 || def != "cursor-sdk" || len(ag) != 2 {
		t.Fatalf("%d %v", code, out)
	}
	if ag["cursor-sdk"]["status"] != "ready" || ag["cursor-sdk"]["enabled"] != true || ag["pi"]["modelSource"] != "own-keys" {
		t.Fatalf("%v", ag)
	}
	cred := ag["cursor-sdk"]["credential"].(map[string]any)
	if cred["providerId"] != "cursor" || cred["saved"] != false {
		t.Fatalf("credential slot %v", cred)
	}
	if strings.Contains(strings.ToLower(jsonOf(out)), "grok_") {
		t.Fatal("a key leaked")
	}
	if len(ag["cursor-sdk"]["models"].([]any)) != 2 {
		t.Fatalf("models %v", ag["cursor-sdk"]["models"])
	}

	// new chats follow the default chosen in Settings
	base := newProject(t, e)
	_, s := goldenCall(t, e, "POST", base+"/sessions", nil)
	if s.(map[string]any)["session"].(map[string]any)["runtime"] != "cursor-sdk" {
		t.Fatalf("%v", s)
	}
	if code, out := goldenCall(t, e, "PUT", "/me/agents", map[string]any{"default": "pi"}); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	_, s = goldenCall(t, e, "POST", base+"/sessions", nil)
	if s.(map[string]any)["session"].(map[string]any)["runtime"] != "pi" {
		t.Fatalf("new chat must use the default from Settings: %v", s)
	}
	_, caps := goldenCall(t, e, "GET", base+"/capabilities", nil)
	if caps.(map[string]any)["runtime"] != "pi" || caps.(map[string]any)["runtimeLabel"] != "Pi" {
		t.Fatalf("%v", caps)
	}
	// the choice is on disk, and a fresh registry restores it
	st, ok, err := codingagent.LoadSettings(file)
	if err != nil || !ok || st.Default != "pi" {
		t.Fatalf("%v %v %+v", err, ok, st)
	}

	// the default must be on, at least one agent stays on, and only this edition's agents exist
	for name, body := range map[string]map[string]any{
		"default off":   {"enabled": []string{"cursor-sdk"}, "default": "pi"},
		"none":          {"enabled": []string{}, "default": "pi"},
		"not in edtion": {"enabled": []string{"pi", "gpt"}},
	} {
		if code, out := goldenCall(t, e, "PUT", "/me/agents", body); code != 400 {
			t.Fatalf("%s: %d %v", name, code, out)
		}
	}
	if d, _ := agentsOf(t, mustGet(t, e)); d != "pi" {
		t.Fatalf("a refused change must change nothing: %s", d)
	}

	// hidden models leave the chat's list, but never all of it
	if code, _ := goldenCall(t, e, "PUT", "/me/agents", map[string]any{"enabled": []string{"pi", "cursor-sdk"}, "default": "cursor-sdk", "hiddenModels": []string{"cursor/composer-2.5-fast"}}); code != 200 {
		t.Fatal(code)
	}
	_, caps = goldenCall(t, e, "GET", base+"/capabilities", nil)
	models := caps.(map[string]any)["models"].([]any)
	if len(models) != 1 || models[0].(map[string]any)["id"] != "cursor/auto" {
		t.Fatalf("hidden model still listed: %v", models)
	}
	_, out = goldenCall(t, e, "GET", "/me/agents", nil)
	_, ag = agentsOf(t, out)
	hidden := 0
	for _, m := range ag["cursor-sdk"]["models"].([]any) {
		if m.(map[string]any)["hidden"] == true {
			hidden++
		}
	}
	if hidden != 1 {
		t.Fatalf("Settings must still list the hidden model, marked: %v", ag["cursor-sdk"]["models"])
	}
	goldenCall(t, e, "PUT", "/me/agents", map[string]any{"hiddenModels": []string{"cursor/auto", "cursor/composer-2.5-fast"}})
	_, caps = goldenCall(t, e, "GET", base+"/capabilities", nil)
	if len(caps.(map[string]any)["models"].([]any)) != 2 {
		t.Fatalf("hiding everything must not leave the chat without a model: %v", caps)
	}
}

func jsonOf(v any) string {
	var b strings.Builder
	var walk func(any)
	walk = func(x any) {
		switch t := x.(type) {
		case map[string]any:
			for k, v := range t {
				b.WriteString(k + "=")
				walk(v)
			}
		case []any:
			for _, v := range t {
				walk(v)
			}
		case string:
			b.WriteString(t + ";")
		}
	}
	walk(v)
	return b.String()
}

func mustGet(t *testing.T, e testEnv) any {
	t.Helper()
	code, out := goldenCall(t, e, "GET", "/me/agents", nil)
	if code != 200 {
		t.Fatal(code)
	}
	return out
}

func TestTurnedOffAgentRefusesItsOldChatsAndKeepsThem(t *testing.T) {
	pi := newFakePi()
	e := newEnvAgents(t, pinnedSeam(t), true, "", []codingagent.Adapter{pi})
	base := newProject(t, e)
	_, s := goldenCall(t, e, "POST", base+"/sessions", nil)
	sid := s.(map[string]any)["session"].(map[string]any)["id"].(string)
	if code, _ := goldenCall(t, e, "PUT", "/me/agents", map[string]any{"enabled": []string{"pi"}, "default": "pi"}); code != 200 {
		t.Fatal(code)
	}
	code, out := goldenCall(t, e, "POST", base+"/sessions/"+sid+"/messages", map[string]any{"text": "hello", "modelId": "cursor/auto"})
	if code != 409 || !strings.Contains(out.(map[string]any)["error"].(string), "turned off in Settings") {
		t.Fatalf("%d %v", code, out)
	}
	if len(e.agent.cwds) != 0 {
		t.Fatal("a turned-off agent ran")
	}
	_, ls := goldenCall(t, e, "GET", base+"/sessions", nil)
	if len(ls.(map[string]any)["sessions"].([]any)) != 1 {
		t.Fatalf("the chat must stay: %v", ls)
	}
}

func TestPiOnlyEditionHasNoCursorAgent(t *testing.T) {
	pi := newFakePi()
	e := newEnvAgents(t, pinnedSeam(t), true, codingagent.RuntimePi, []codingagent.Adapter{pi}, true)
	_, out := goldenCall(t, e, "GET", "/me/agents", nil)
	def, ag := agentsOf(t, out)
	if def != "pi" || len(ag) != 1 || ag["pi"] == nil {
		t.Fatalf("%v", out)
	}
	if code, out := goldenCall(t, e, "PUT", "/me/agents", map[string]any{"enabled": []string{"cursor-sdk"}, "default": "cursor-sdk"}); code != 400 || !strings.Contains(out.(map[string]any)["error"].(string), "not part of this edition") {
		t.Fatalf("%d %v", code, out)
	}
	if code, _ := goldenCall(t, e, "PUT", "/me/credentials/cursor-sdk/cursor", map[string]any{"key": "grok_x"}); code != 404 {
		t.Fatalf("the Cursor key slot must not exist in a Pi-only edition: %d", code)
	}
	if code, _ := goldenCall(t, e, "GET", "/me/cursor", nil); code != 503 {
		t.Fatalf("/me/cursor: %d", code)
	}
}

func TestAgentStatusSaysWhyAnAgentIsOff(t *testing.T) {
	e := newEnv(t, pinnedSeam(t), true)
	e.agent.key = false
	_, out := goldenCall(t, e, "GET", "/me/agents", nil)
	if _, ag := agentsOf(t, out); ag["cursor-sdk"]["status"] != "no_key" || len(ag["cursor-sdk"]["models"].([]any)) != 0 {
		t.Fatalf("%v", ag)
	}
	e.agent.key, e.agent.sandbox = true, errTest("no sandbox here")
	_, out = goldenCall(t, e, "GET", "/me/agents", nil)
	if _, ag := agentsOf(t, out); ag["cursor-sdk"]["status"] != "unavailable" || !strings.Contains(ag["cursor-sdk"]["detail"].(string), "no sandbox here") {
		t.Fatalf("%v", ag)
	}
}

type errTest string

func (e errTest) Error() string { return string(e) }
