package host

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/buildytech/vibechat-desktop/server/internal/codingagent"
	"github.com/buildytech/vibechat-desktop/server/internal/store"
)

// Follow-up messages (ADR 0010). A message sent while the agent of a chat is working is queued on the host and sent as
// the next turn of the same chat the moment the run ends cleanly. The runtimes have no common way to inject text into a
// running turn (the Cursor SDK's steer exists only for local TypeScript runs, the pinned bridge has no such call, Pi
// runs one process per prompt), so the host does it for all of them: nothing is lost when the user stops the run, and
// the queued text can be edited or removed until it is delivered.

// followUpJSON is the seam's QueuedFollowUp.
func followUpJSON(f store.FollowUp) map[string]any {
	m := map[string]any{"id": f.ID, "text": f.Text, "modelId": f.ModelID, "createdAt": f.CreatedAt}
	if f.UpdatedAt != "" {
		m["updatedAt"] = f.UpdatedAt
	}
	return m
}

func queueItem(f store.FollowUp) codingagent.QueueItem {
	return codingagent.QueueItem{ID: f.ID, Text: f.Text, CreatedAt: f.CreatedAt}
}

// queueEvent is the queue.changed event of a chat. delivered is the message that has just left the queue for the run
// runID. held: the messages wait for the user (nothing runs and they were not sent by themselves).
func (h *Host) queueEvent(sid string, delivered *store.FollowUp, runID string) codingagent.QueueChanged {
	list := h.opts.Store.FollowUps(sid)
	items := make([]codingagent.QueueItem, 0, len(list))
	for _, f := range list {
		items = append(items, queueItem(f))
	}
	e := codingagent.QueueChanged{Ref: codingagent.Ref{SessionID: sid, RunID: runID}, Items: items}
	h.mu.Lock()
	_, running := h.runs[sid]
	h.mu.Unlock()
	e.Held = len(items) > 0 && !running
	if delivered != nil {
		it := queueItem(*delivered)
		e.Delivered = &it
	}
	return e
}

// publishQueue sends the queue of a chat to its event stream.
func (h *Host) publishQueue(sid string, delivered *store.FollowUp, runID string) {
	h.publish(sid, h.queueEvent(sid, delivered, runID))
}

// publishHeld tells the Studio, when a run has ended, that messages are still queued and now wait for the user.
func (h *Host) publishHeld(sid string) {
	if h.opts.Store.HasFollowUps(sid) {
		h.publishQueue(sid, nil, "")
	}
}

// finishRun ends a run's turn in the chat. After a clean run (not stopped, no error), or when the user asked to send a
// queued message now, it takes the next queued message and keeps the chat busy: more is true and the caller delivers
// next. Otherwise it frees the chat; messages still queued then wait (held) for the user.
func (h *Host) finishRun(sid, status string) (next store.FollowUp, more bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	slot := h.runs[sid]
	if slot == nil {
		return store.FollowUp{}, false
	}
	if slot.sendNow != "" {
		if f, err := h.opts.Store.TakeFollowUp(sid, slot.sendNow); err == nil {
			slot.sendNow, slot.stopped = "", false
			return f, true
		}
		slot.sendNow = ""
	}
	if status == "idle" && !slot.stopped {
		if f, err := h.opts.Store.TakeFollowUp(sid, ""); err == nil {
			return f, true
		}
	}
	delete(h.runs, sid)
	return store.FollowUp{}, false
}

// deliverFollowUps runs queued messages one after the other, starting with first, until the queue is empty or a run
// stops or fails. The chat is busy (h.runs) the whole time; the answer of every run reaches the Studio as run.outcome.
func (h *Host) deliverFollowUps(projectID, sid string, first store.FollowUp) {
	f := first
	for {
		runID, outcome := h.deliverOne(projectID, sid, f)
		status, _ := outcome["status"].(string)
		next, more := h.finishRun(sid, status)
		ref := codingagent.Ref{SessionID: sid, RunID: runID}
		if more {
			outcome["continues"] = true
		}
		h.publish(sid, codingagent.RunOutcome{Ref: ref, Fields: outcome})
		if !more {
			h.publish(sid, codingagent.SessionStatus{Ref: ref, Status: status})
			h.publishHeld(sid)
			return
		}
		f = next
	}
}

// deliverOne sends one queued message as a prompt of its chat. It never returns nil: the outcome is the PromptOutcome.
func (h *Host) deliverOne(projectID, sid string, f store.FollowUp) (string, map[string]any) {
	runID := store.NewID()
	bad := func(msg string) (string, map[string]any) {
		_, _ = h.opts.Store.Append(store.Message{SessionID: sid, Role: "assistant", Content: "⚠ " + msg, RunID: runID})
		return runID, map[string]any{"status": "error", "text": "", "error": msg, "runId": runID}
	}
	p, perr := h.opts.Store.Project(projectID)
	s, serr := h.opts.Store.Session(projectID, sid)
	if perr != nil || serr != nil {
		return runID, map[string]any{"status": "error", "text": "", "error": "Chat not found", "runId": runID}
	}
	ctx, cancel := context.WithTimeout(context.Background(), agentRunTimeout)
	defer cancel()
	h.mu.Lock()
	if slot := h.runs[sid]; slot != nil {
		slot.runID, slot.cancel, slot.run = runID, cancel, nil
	}
	h.mu.Unlock()

	params := make([]codingagent.ModelParam, 0, len(f.ModelParams))
	for _, mp := range f.ModelParams {
		params = append(params, codingagent.ModelParam{ID: mp.ID, Value: mp.Value})
	}
	body := promptBody{Text: f.Text, ModelID: f.ModelID, ModelParams: params, ClientMsgID: f.ClientID}
	row, err := h.opts.Store.Append(store.Message{SessionID: sid, Role: "user", Content: f.Text, ClientID: f.ClientID, RunID: runID, FollowUp: true})
	if err != nil {
		return bad(err.Error())
	}
	if row.RunID != runID { // the same message is already in the transcript: it runs once
		return runID, map[string]any{"status": "idle", "text": "", "runId": runID}
	}
	h.publishQueue(sid, &f, runID)

	ad := h.adapterOf(s)
	switch {
	case ad == nil:
		return bad("The agent runtime is not part of this build")
	case !h.opts.Agents.Enabled(ad.Runtime()):
		return bad("The " + ad.Capabilities().Label + " agent is turned off in Settings.")
	}
	if err := body.validate(ad.CheckModel); err != nil {
		return bad(err.Error())
	}
	if err := ad.Ready(); err != nil {
		return bad(err.Error())
	}
	if !ad.HasCredential() {
		return bad(noCredential(ad).Error())
	}
	if _, err := h.prepareRunNetwork(ctx, p, h.sessionDir(p, s)); err != nil {
		return bad(err.Error())
	}
	if err := ad.CheckWorkspace(h.sessionDir(p, s)); err != nil {
		return bad(err.Error())
	}
	if s.Title == "" {
		s.Title = oneLineTitle(f.Text)
	}
	return runID, h.runPrompt(ctx, p, &s, body, ad, runID)
}

// --- routes ---

type followUpBody struct {
	Text        string                   `json:"text"`
	ModelID     string                   `json:"modelId"`
	ModelParams []codingagent.ModelParam `json:"modelParams"`
	ClientMsgID string                   `json:"clientMsgId"`
}

func (h *Host) queueList(w http.ResponseWriter, _ *http.Request, prm Params) {
	_, s, ok := h.session(w, prm)
	if !ok {
		return
	}
	items := []map[string]any{}
	for _, f := range h.opts.Store.FollowUps(s.ID) {
		items = append(items, followUpJSON(f))
	}
	h.mu.Lock()
	_, running := h.runs[s.ID]
	h.mu.Unlock()
	WriteJSON(w, http.StatusOK, map[string]any{"items": items, "held": len(items) > 0 && !running})
}

func (h *Host) queueAdd(w http.ResponseWriter, r *http.Request, prm Params) {
	_, s, ok := h.session(w, prm)
	if !ok {
		return
	}
	var body followUpBody
	if err := readJSON(r, 1<<20, &body); err != nil {
		WriteError(w, http.StatusBadRequest, "Invalid request")
		return
	}
	pb := promptBody{Text: body.Text, ModelID: body.ModelID, ModelParams: body.ModelParams, ClientMsgID: body.ClientMsgID}
	var checkModel func(string) string
	if ad := h.adapterOf(s); ad != nil {
		checkModel = ad.CheckModel
	}
	if err := pb.validate(checkModel); err != nil {
		WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	// Queued only while a run is going: with the lock held the run cannot end between this check and the insert, so
	// a message is never left behind in an idle chat.
	h.mu.Lock()
	if _, busy := h.runs[s.ID]; !busy {
		h.mu.Unlock()
		WriteError(w, http.StatusConflict, "The agent is not working; send the message as a normal prompt")
		return
	}
	f := store.FollowUp{SessionID: s.ID, Text: body.Text, ModelID: body.ModelID, ClientID: body.ClientMsgID}
	for _, mp := range body.ModelParams {
		f.ModelParams = append(f.ModelParams, store.FollowUpParam{ID: mp.ID, Value: mp.Value})
	}
	f, err := h.opts.Store.QueueFollowUp(f)
	h.mu.Unlock()
	switch {
	case errors.Is(err, store.ErrQueueFull):
		WriteError(w, http.StatusConflict, "Too many messages are waiting (at most 10); wait for the agent or remove one")
		return
	case err != nil:
		WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	h.publishQueue(s.ID, nil, "")
	WriteJSON(w, http.StatusCreated, map[string]any{"item": followUpJSON(f)})
}

// gone is the answer for a queued message that is no longer in the queue.
func gone(w http.ResponseWriter) {
	WriteError(w, http.StatusConflict, "This message was already delivered or removed")
}

func (h *Host) queueEdit(w http.ResponseWriter, r *http.Request, prm Params) {
	_, s, ok := h.session(w, prm)
	if !ok {
		return
	}
	var body struct {
		Text string `json:"text"`
	}
	if err := readJSON(r, 1<<20, &body); err != nil {
		WriteError(w, http.StatusBadRequest, "Invalid request")
		return
	}
	if err := (promptBody{Text: body.Text}).validate(nil); err != nil {
		WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	f, err := h.opts.Store.EditFollowUp(s.ID, prm["qid"], strings.TrimSpace(body.Text))
	if errors.Is(err, store.ErrNotFound) {
		gone(w)
		return
	}
	if err != nil {
		WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	h.publishQueue(s.ID, nil, "")
	WriteJSON(w, http.StatusOK, map[string]any{"item": followUpJSON(f)})
}

func (h *Host) queueRemove(w http.ResponseWriter, _ *http.Request, prm Params) {
	_, s, ok := h.session(w, prm)
	if !ok {
		return
	}
	if err := h.opts.Store.RemoveFollowUp(s.ID, prm["qid"]); errors.Is(err, store.ErrNotFound) {
		gone(w)
		return
	} else if err != nil {
		WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	h.publishQueue(s.ID, nil, "")
	w.WriteHeader(http.StatusNoContent)
}

// queueSendNow delivers a queued message at once: in an idle chat (its run was stopped or failed) it starts the run;
// during a run it stops that run and sends this message the moment it has stopped.
func (h *Host) queueSendNow(w http.ResponseWriter, _ *http.Request, prm Params) {
	p, s, ok := h.session(w, prm)
	if !ok {
		return
	}
	qid := prm["qid"]
	h.mu.Lock()
	if slot := h.runs[s.ID]; slot != nil {
		known := false
		for _, f := range h.opts.Store.FollowUps(s.ID) {
			known = known || f.ID == qid
		}
		if !known {
			h.mu.Unlock()
			gone(w)
			return
		}
		slot.sendNow = qid
		h.mu.Unlock()
		h.stopRun(s.ID)
		WriteJSON(w, http.StatusAccepted, map[string]any{"ok": true})
		return
	}
	f, err := h.opts.Store.TakeFollowUp(s.ID, qid)
	if err != nil {
		h.mu.Unlock()
		gone(w)
		return
	}
	h.runs[s.ID] = &activeRun{projectID: p.ID, cancel: func() {}}
	h.mu.Unlock()
	h.publish(s.ID, codingagent.SessionStatus{Ref: codingagent.Ref{SessionID: s.ID}, Status: "running"})
	WriteJSON(w, http.StatusAccepted, map[string]any{"ok": true})
	go h.deliverFollowUps(p.ID, s.ID, f)
}
