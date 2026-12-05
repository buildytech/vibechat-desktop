package host

import (
	"bufio"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// followEnv is a project with one chat, for the follow-up queue (ADR 0010).
type followEnv struct {
	e         testEnv
	pid, sid  string
	base      string
	firstDone chan map[string]any
}

func newFollowEnv(t *testing.T) *followEnv {
	t.Helper()
	e := newEnv(t, pinnedSeam(t), true)
	pid := mustProject(t, e, "follow")["id"].(string)
	_, s := call(t, e.host, "POST", "/projects/"+pid+"/agent/sessions", nil)
	sid := s["session"].(map[string]any)["id"].(string)
	return &followEnv{e: e, pid: pid, sid: sid, base: "/projects/" + pid + "/agent/sessions/" + sid}
}

// start sends a prompt that holds its run until its gate is closed; the answer arrives on f.firstDone.
func (f *followEnv) start(t *testing.T, text string) {
	t.Helper()
	f.firstDone = make(chan map[string]any, 1)
	go func() {
		_, out := call(t, f.e.host, "POST", f.base+"/messages", map[string]any{"text": text, "modelId": "cursor/auto"})
		f.firstDone <- out
	}()
	f.waitStatus(t, "running")
	// the agent has the prompt and the host holds its run
	want := len(f.e.agent.promptTexts()) + 1
	deadline := time.Now().Add(10 * time.Second)
	for {
		f.e.host.mu.Lock()
		slot := f.e.host.runs[f.sid]
		started := slot != nil && slot.run != nil
		f.e.host.mu.Unlock()
		if started && len(f.e.agent.promptTexts()) >= want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the run never started")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (f *followEnv) waitStatus(t *testing.T, want string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if f.e.host.sessionStatus(f.sid) == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("chat never became %s", want)
}

func (f *followEnv) queue(t *testing.T, text string) (int, map[string]any) {
	t.Helper()
	return call(t, f.e.host, "POST", f.base+"/queue", map[string]any{"text": text, "modelId": "cursor/auto"})
}

func (f *followEnv) items(t *testing.T) []map[string]any {
	t.Helper()
	_, out := call(t, f.e.host, "GET", f.base+"/queue", nil)
	var items []map[string]any
	for _, it := range out["items"].([]any) {
		items = append(items, it.(map[string]any))
	}
	return items
}

func (f *followEnv) transcript(t *testing.T) []map[string]any {
	t.Helper()
	_, out := call(t, f.e.host, "GET", f.base+"/messages", nil)
	var rows []map[string]any
	for _, m := range out["messages"].([]any) {
		rows = append(rows, m.(map[string]any))
	}
	return rows
}

func userRows(rows []map[string]any) (texts []string, marked []bool) {
	for _, r := range rows {
		if r["role"] == "user" {
			texts = append(texts, r["content"].(string))
			v, _ := r["followUp"].(bool)
			marked = append(marked, v)
		}
	}
	return
}

func TestCapabilitiesAnnounceFollowUps(t *testing.T) {
	f := newFollowEnv(t)
	_, caps := call(t, f.e.host, "GET", "/projects/"+f.pid+"/agent/capabilities", nil)
	if caps["followUps"] != true {
		t.Fatalf("%v", caps)
	}
}

// The whole round: queue while the run works, edit, remove, and the rest goes out as the next turn of the same chat.
func TestFollowUpIsDeliveredAfterTheRun(t *testing.T) {
	f := newFollowEnv(t)
	srv := httptest.NewServer(f.e.host)
	defer srv.Close()
	res, err := http.Get(srv.URL + "/runtime/v1" + f.base + "/events")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	events := make(chan map[string]any, 256)
	go func() {
		sc := bufio.NewScanner(res.Body)
		for sc.Scan() {
			if raw, ok := strings.CutPrefix(sc.Text(), "data: "); ok {
				var ev map[string]any
				if json.Unmarshal([]byte(raw), &ev) == nil {
					events <- ev
				}
			}
		}
	}()
	<-events // initial status

	f.start(t, "hold-a")
	code, out := f.queue(t, "second")
	if code != http.StatusCreated {
		t.Fatalf("%d %v", code, out)
	}
	second := out["item"].(map[string]any)["id"].(string)
	_, out = f.queue(t, "third")
	third := out["item"].(map[string]any)["id"].(string)
	if code, _ := call(t, f.e.host, "PUT", f.base+"/queue/"+second, map[string]any{"text": "second edited"}); code != 200 {
		t.Fatalf("edit %d", code)
	}
	if code, _ := call(t, f.e.host, "DELETE", f.base+"/queue/"+third, nil); code != 204 {
		t.Fatalf("remove %d", code)
	}
	if items := f.items(t); len(items) != 1 || items[0]["text"] != "second edited" {
		t.Fatalf("%v", items)
	}
	if got := f.e.agent.promptTexts(); len(got) != 1 {
		t.Fatalf("a queued message ran early: %v", got)
	}

	close(f.e.agent.gate("hold-a"))
	if out := <-f.firstDone; out["continues"] != true || out["status"] != "idle" {
		t.Fatalf("first answer %v", out)
	}
	f.waitStatus(t, "idle")
	if items := f.items(t); len(items) != 0 {
		t.Fatalf("queue after delivery: %v", items)
	}
	if got := f.e.agent.promptTexts(); len(got) != 2 || !strings.HasSuffix(got[1], "second edited") {
		t.Fatalf("prompts %q", got)
	}
	texts, marked := userRows(f.transcript(t))
	if len(texts) != 2 || texts[1] != "second edited" || marked[0] || !marked[1] {
		t.Fatalf("transcript users %q %v", texts, marked)
	}
	// the stream told the Studio: queued, delivered as a turn with its run, its outcome, then idle
	var seen []string
	var deliveredRun string
	deadline := time.After(10 * time.Second)
	for !strings.Contains(strings.Join(seen, ","), "run.outcome") || seen[len(seen)-1] != "session.status" {
		select {
		case ev := <-events:
			typ := ev["type"].(string)
			if typ == "queue.changed" {
				if d, ok := ev["delivered"].(map[string]any); ok {
					deliveredRun, _ = ev["runId"].(string)
					typ += ":delivered:" + d["text"].(string)
				}
			}
			seen = append(seen, typ)
		case <-deadline:
			t.Fatalf("events so far %v", seen)
		}
	}
	joined := strings.Join(seen, ",")
	if !strings.Contains(joined, "queue.changed:delivered:second edited") || deliveredRun == "" {
		t.Fatalf("no delivered event: %v", seen)
	}
	if strings.Index(joined, "queue.changed:delivered") > strings.Index(joined, "run.outcome") {
		t.Fatalf("outcome before delivery: %v", seen)
	}
}

func TestQueueNeedsARunningAgent(t *testing.T) {
	f := newFollowEnv(t)
	if code, out := f.queue(t, "too early"); code != http.StatusConflict {
		t.Fatalf("%d %v", code, out)
	}
	if items := f.items(t); len(items) != 0 {
		t.Fatalf("%v", items)
	}
	f.start(t, "hold-v")
	for _, bad := range []map[string]any{{"text": "  ", "modelId": "cursor/auto"}, {"text": "x", "modelId": "not a model"}} {
		if code, out := call(t, f.e.host, "POST", f.base+"/queue", bad); code != http.StatusBadRequest {
			t.Fatalf("%v -> %d %v", bad, code, out)
		}
	}
	if code, _ := call(t, f.e.host, "POST", "/projects/"+f.pid+"/agent/sessions/nope/queue", map[string]any{"text": "x", "modelId": "cursor/auto"}); code != 404 {
		t.Fatalf("unknown chat %d", code)
	}
	close(f.e.agent.gate("hold-v"))
	<-f.firstDone
}

func TestQueueHasALimitAndDedupesAClientId(t *testing.T) {
	f := newFollowEnv(t)
	f.start(t, "hold-l")
	body := map[string]any{"text": "same", "modelId": "cursor/auto", "clientMsgId": "q-1"}
	call(t, f.e.host, "POST", f.base+"/queue", body)
	call(t, f.e.host, "POST", f.base+"/queue", body)
	if items := f.items(t); len(items) != 1 {
		t.Fatalf("a repeated clientMsgId queued twice: %v", items)
	}
	for i := 1; i < 10; i++ {
		if code, out := f.queue(t, "m"+strings.Repeat("x", i)); code != http.StatusCreated {
			t.Fatalf("%d: %d %v", i, code, out)
		}
	}
	if code, out := f.queue(t, "one too many"); code != http.StatusConflict {
		t.Fatalf("%d %v", code, out)
	}
	close(f.e.agent.gate("hold-l"))
	<-f.firstDone
	f.waitStatus(t, "idle")
}

// Stop means stop: the queued message is kept, shown as held, and "send now" starts it.
func TestStopHoldsTheQueueAndSendNowStartsIt(t *testing.T) {
	f := newFollowEnv(t)
	f.start(t, "hold-s")
	_, out := f.queue(t, "after the stop")
	id := out["item"].(map[string]any)["id"].(string)
	if code, _ := call(t, f.e.host, "POST", f.base+"/abort", nil); code != 204 {
		t.Fatalf("abort %d", code)
	}
	if out := <-f.firstDone; out["continues"] == true {
		t.Fatalf("a stopped run went on: %v", out)
	}
	f.waitStatus(t, "idle")
	_, q := call(t, f.e.host, "GET", f.base+"/queue", nil)
	if items := q["items"].([]any); len(items) != 1 || q["held"] != true {
		t.Fatalf("%v", q)
	}
	if got := f.e.agent.promptTexts(); len(got) != 1 {
		t.Fatalf("the stopped chat sent its queue by itself: %q", got)
	}
	if code, out := call(t, f.e.host, "POST", f.base+"/queue/"+id+"/send", nil); code != http.StatusAccepted {
		t.Fatalf("send now %d %v", code, out)
	}
	deadline := time.Now().Add(10 * time.Second)
	for len(f.e.agent.promptTexts()) < 2 || f.e.host.sessionStatus(f.sid) != "idle" {
		if time.Now().After(deadline) {
			t.Fatalf("held message never ran: %q", f.e.agent.promptTexts())
		}
		time.Sleep(5 * time.Millisecond)
	}
	texts, marked := userRows(f.transcript(t))
	if len(texts) != 2 || texts[1] != "after the stop" || !marked[1] {
		t.Fatalf("%q %v", texts, marked)
	}
	if code, _ := call(t, f.e.host, "POST", f.base+"/queue/"+id+"/send", nil); code != http.StatusConflict {
		t.Fatalf("a delivered message was sent again: %d", code)
	}
}

// "Send now" during a run: that run is stopped and the message goes out right after it, ahead of the others.
func TestSendNowDuringARunStopsItAndSendsFirst(t *testing.T) {
	f := newFollowEnv(t)
	f.start(t, "hold-n")
	f.queue(t, "later")
	_, out := f.queue(t, "urgent")
	urgent := out["item"].(map[string]any)["id"].(string)
	if code, _ := call(t, f.e.host, "POST", f.base+"/queue/"+urgent+"/send", nil); code != http.StatusAccepted {
		t.Fatalf("send now %d", code)
	}
	if out := <-f.firstDone; out["continues"] != true {
		t.Fatalf("%v", out)
	}
	f.waitStatus(t, "idle")
	got := f.e.agent.promptTexts()
	if len(got) != 3 || !strings.HasSuffix(got[1], "urgent") || !strings.HasSuffix(got[2], "later") {
		t.Fatalf("order %q", got)
	}
	if len(f.e.agent.cancelled) == 0 {
		t.Fatal("the running turn was not stopped")
	}
	if items := f.items(t); len(items) != 0 {
		t.Fatalf("%v", items)
	}
}

// A run that failed does not send the queue either: the user decides.
func TestAFailedRunHoldsTheQueue(t *testing.T) {
	f := newFollowEnv(t)
	f.start(t, "hold-fail-1")
	f.queue(t, "after the failure")
	close(f.e.agent.gate("hold-fail-1"))
	if out := <-f.firstDone; out["status"] != "error" || out["continues"] == true {
		t.Fatalf("%v", out)
	}
	f.waitStatus(t, "idle")
	if got := f.e.agent.promptTexts(); len(got) != 1 {
		t.Fatalf("queue sent after an error: %q", got)
	}
	if items := f.items(t); len(items) != 1 {
		t.Fatalf("%v", items)
	}
}

func TestEditAndRemoveOfADeliveredMessageAreRefused(t *testing.T) {
	f := newFollowEnv(t)
	f.start(t, "hold-d")
	_, out := f.queue(t, "delivered soon")
	id := out["item"].(map[string]any)["id"].(string)
	close(f.e.agent.gate("hold-d"))
	<-f.firstDone
	f.waitStatus(t, "idle")
	if code, _ := call(t, f.e.host, "PUT", f.base+"/queue/"+id, map[string]any{"text": "late"}); code != http.StatusConflict {
		t.Fatalf("edit %d", code)
	}
	if code, _ := call(t, f.e.host, "DELETE", f.base+"/queue/"+id, nil); code != http.StatusConflict {
		t.Fatalf("remove %d", code)
	}
}

// A chain of follow-ups: every message runs once and in order, with the chat busy all along.
func TestFollowUpsRunInOrderWithoutAGap(t *testing.T) {
	f := newFollowEnv(t)
	f.start(t, "hold-c")
	for _, text := range []string{"one", "two", "three"} {
		f.queue(t, text)
	}
	close(f.e.agent.gate("hold-c"))
	<-f.firstDone
	f.waitStatus(t, "idle")
	got := f.e.agent.promptTexts()
	if len(got) != 4 || !strings.HasSuffix(got[1], "one") || !strings.HasSuffix(got[2], "two") || !strings.HasSuffix(got[3], "three") {
		t.Fatalf("%q", got)
	}
	texts, marked := userRows(f.transcript(t))
	if len(texts) != 4 || marked[0] || !marked[1] || !marked[2] || !marked[3] {
		t.Fatalf("%q %v", texts, marked)
	}
}

func TestDeletingAChatDropsItsQueue(t *testing.T) {
	f := newFollowEnv(t)
	f.start(t, "hold-x")
	f.queue(t, "doomed")
	if code, _ := call(t, f.e.host, "DELETE", f.base, nil); code != 204 {
		t.Fatalf("delete %d", code)
	}
	<-f.firstDone
	if f.e.host.opts.Store.HasFollowUps(f.sid) {
		t.Fatal("queue left behind")
	}
	time.Sleep(50 * time.Millisecond)
	if got := f.e.agent.promptTexts(); len(got) != 1 {
		t.Fatalf("a deleted chat ran its queue: %q", got)
	}
}
