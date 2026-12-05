package codingagent

import (
	"encoding/json"
	"errors"
	"testing"
)

type stub struct {
	Adapter
	rt string
}

func (s stub) Runtime() string { return s.rt }
func (s stub) Close()          {}

func TestRuntimeOf(t *testing.T) {
	if RuntimeOf("") != RuntimeCursorSDK || RuntimeOf(RuntimePi) != RuntimePi {
		t.Fatal("empty stored runtime must be cursor-sdk, others unchanged")
	}
}

func TestRegistry(t *testing.T) {
	r, err := NewRegistry("", stub{rt: RuntimePi}, stub{rt: RuntimeCursorSDK})
	if err != nil || r.Default() != RuntimeCursorSDK {
		t.Fatalf("default %q err %v: cursor-sdk is the default when registered", r.Default(), err)
	}
	if got := r.Runtimes(); len(got) != 2 || got[0] != RuntimeCursorSDK || got[1] != RuntimePi {
		t.Fatalf("runtimes %v", got)
	}
	r, err = NewRegistry(RuntimePi, stub{rt: RuntimeCursorSDK}, stub{rt: RuntimePi})
	if err != nil || r.Default() != RuntimePi || r.Of(RuntimePi) == nil || r.Of("x") != nil {
		t.Fatal("contour config picks the default; both runtimes stay first class")
	}
	if _, err := NewRegistry("pi", stub{rt: RuntimeCursorSDK}); err == nil {
		t.Fatal("a configured runtime this build does not have must be an error, not a fallback")
	}
	if _, err := NewRegistry("", stub{rt: "a"}, stub{rt: "a"}); err == nil {
		t.Fatal("duplicate runtime")
	}
	var nilReg *Registry
	if nilReg.Default() != RuntimeCursorSDK || nilReg.Of(RuntimeCursorSDK) != nil || len(nilReg.Runtimes()) != 0 {
		t.Fatal("a nil registry has no runtime and the legacy default")
	}
}

// The wire shape of every event is the Agent Contract v1 and must not change.
func TestEventWire(t *testing.T) {
	ref := Ref{SessionID: "s", RunID: "r"}
	cases := []struct {
		e    Event
		want string
	}{
		{MessageDelta{Ref: ref, Text: "hi"}, `{"role":"assistant","runId":"r","sessionId":"s","text":"hi","type":"message.delta"}`},
		{MessageDelta{Ref{SessionID: "s"}, "hi"}, `{"role":"assistant","sessionId":"s","text":"hi","type":"message.delta"}`},
		{ThinkingDelta{ref, "t"}, `{"runId":"r","sessionId":"s","text":"t","type":"thinking.delta"}`},
		{ThinkingCompleted{ref, -1}, `{"runId":"r","sessionId":"s","type":"thinking.completed"}`},
		{ThinkingCompleted{ref, 7}, `{"durationMs":7,"runId":"r","sessionId":"s","type":"thinking.completed"}`},
		{ToolStarted{ref, "c", "shell", "shell", "ls"}, `{"callId":"c","kind":"shell","runId":"r","sessionId":"s","summary":"ls","tool":"shell","type":"tool.started"}`},
		{ToolStarted{ref, "", "shell", "shell", "ls"}, `{"kind":"shell","runId":"r","sessionId":"s","summary":"ls","tool":"shell","type":"tool.started"}`},
		{ToolDelta{ref, "c", "shell", "o"}, `{"callId":"c","runId":"r","sessionId":"s","text":"o","tool":"shell","type":"tool.delta"}`},
		{ToolFinished{ref, "c", "shell", "shell", "ls", "d"}, `{"callId":"c","detail":"d","kind":"shell","runId":"r","sessionId":"s","summary":"ls","tool":"shell","type":"tool.finished"}`},
		{ToolFinished{ref, "c", "shell", "shell", "ls", ""}, `{"callId":"c","kind":"shell","runId":"r","sessionId":"s","summary":"ls","tool":"shell","type":"tool.finished"}`},
		{FilesChanged{ref, []string{"a", "b"}}, `{"paths":["a","b"],"runId":"r","sessionId":"s","type":"files.changed"}`},
		{SessionStatus{ref, "idle"}, `{"runId":"r","sessionId":"s","status":"idle","type":"session.status"}`},
		{UsageEvent{ref, Usage{1, 2, 3, 4, 5, 6}}, `{"cacheReadTokens":3,"cacheWriteTokens":4,"reasoningTokens":6,"runId":"r","sessionId":"s","tokensIn":1,"tokensOut":2,"totalTokens":5,"type":"usage"}`},
	}
	for _, c := range cases {
		raw, _ := json.Marshal(c.e.Wire())
		if string(raw) != c.want {
			t.Errorf("%T:\n got %s\nwant %s", c.e, raw, c.want)
		}
	}
}

func TestRegistrySettingsAreValidatedPersistedAndRestored(t *testing.T) {
	mk := func() *Registry {
		r, err := NewRegistry("", stub{rt: RuntimeCursorSDK}, stub{rt: RuntimePi})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	r := mk()
	if s := r.Settings(); len(s.Enabled) != 2 || s.Default != RuntimeCursorSDK || len(s.HiddenModels) != 0 {
		t.Fatalf("%+v", s)
	}
	for name, s := range map[string]Settings{
		"none":        {Default: RuntimePi},
		"default off": {Enabled: []string{RuntimeCursorSDK}, Default: RuntimePi},
		"unknown":     {Enabled: []string{"gpt"}, Default: "gpt"},
	} {
		if err := r.Configure(s); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
	if err := r.Configure(Settings{Enabled: []string{RuntimePi}, Default: RuntimePi, HiddenModels: []string{"a/b"}}); err != nil {
		t.Fatal(err)
	}
	if r.Default() != RuntimePi || r.Enabled(RuntimeCursorSDK) || !r.Enabled(RuntimePi) || !r.Hidden("a/b") || r.Hidden("a/c") {
		t.Fatalf("%+v", r.Settings())
	}
	file := t.TempDir() + "/state/agents.json"
	if _, ok, err := LoadSettings(file); ok || err != nil {
		t.Fatalf("missing file: %v %v", ok, err)
	}
	if err := SaveSettings(file, r.Settings()); err != nil {
		t.Fatal(err)
	}
	st, ok, err := LoadSettings(file)
	if err != nil || !ok {
		t.Fatal(err)
	}
	fresh := mk()
	fresh.Restore(st)
	if fresh.Default() != RuntimePi || fresh.Enabled(RuntimeCursorSDK) || !fresh.Hidden("a/b") {
		t.Fatalf("%+v", fresh.Settings())
	}
	// an edition that no longer has Pi: the stored choice is dropped, the registry keeps what it has
	only, _ := NewRegistry("", stub{rt: RuntimeCursorSDK})
	only.Restore(st)
	if only.Default() != RuntimeCursorSDK || !only.Enabled(RuntimeCursorSDK) {
		t.Fatalf("%+v", only.Settings())
	}
}

type readyStub struct {
	stub
	err error
	key bool
}

func (r readyStub) Ready() error        { return r.err }
func (r readyStub) HasCredential() bool { return r.key }

func TestStatusOfFallsBackToReadyAndCredential(t *testing.T) {
	if s, _ := StatusOf(readyStub{key: true}); s != StatusReady {
		t.Fatal(s)
	}
	if s, _ := StatusOf(readyStub{}); s != StatusNoKey {
		t.Fatal(s)
	}
	if s, d := StatusOf(readyStub{err: errors.New("jail"), key: true}); s != StatusUnavailable || d != "jail" {
		t.Fatal(s, d)
	}
}

func TestQueueEventsWire(t *testing.T) {
	q := QueueChanged{Ref: Ref{SessionID: "s1", RunID: "r2"}, Items: []QueueItem{{ID: "b", Text: "two", CreatedAt: "t"}}, Held: true,
		Delivered: &QueueItem{ID: "a", Text: "one", CreatedAt: "t"}}
	w := q.Wire()
	if w["type"] != "queue.changed" || w["sessionId"] != "s1" || w["runId"] != "r2" || w["held"] != true {
		t.Fatalf("%v", w)
	}
	if items := w["items"].([]any); len(items) != 1 || items[0].(map[string]any)["id"] != "b" {
		t.Fatalf("%v", w["items"])
	}
	if d := w["delivered"].(map[string]any); d["id"] != "a" || d["text"] != "one" {
		t.Fatalf("%v", w["delivered"])
	}
	if _, ok := (QueueChanged{Ref: Ref{SessionID: "s1"}}).Wire()["delivered"]; ok {
		t.Fatal("a snapshot carries no delivered message")
	}
	o := RunOutcome{Ref: Ref{SessionID: "s1", RunID: "r2"}, Fields: map[string]any{"status": "idle", "text": "done", "runId": "other", "continues": true}}.Wire()
	if o["type"] != "run.outcome" || o["status"] != "idle" || o["continues"] != true || o["runId"] != "r2" {
		t.Fatalf("%v", o)
	}
}
