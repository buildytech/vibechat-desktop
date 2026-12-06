package host

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/buildytech/vibechat-desktop/server/internal/codingagent"
	"github.com/buildytech/vibechat-desktop/server/internal/store"
)

const (
	promptTextMax   = 32000
	promptImagesMax = 4
	imageDataMax    = (4*1024*1024 + 2) / 3 * 4
	// agentRunTimeout bounds one prompt (vibecode AGENT_RUN_TIMEOUT_MS default).
	agentRunTimeout = 30 * time.Minute
)

type activeRun struct {
	runID string
	// projectID is the project the run works in (the editor's file operations wait for it).
	projectID string
	cancel    context.CancelFunc
	// run is the runtime's run, set once it started (nil while the session is being opened).
	run codingagent.Run
	// stopped: the user pressed Stop (or the chat was deleted, or the server closes); the queued follow-ups then wait
	// instead of being sent by themselves (followups.go).
	stopped bool
	// sendNow is the queued follow-up to deliver the moment this run has stopped ("Send now" during a run).
	sendNow string
}

func (h *Host) registerAgent() {
	h.router.Handle("GET /projects/:id/agent/capabilities", h.agentCapabilities)
	h.router.Handle("GET /projects/:id/agent/sessions", h.listSessions)
	h.router.Handle("POST /projects/:id/agent/sessions", h.createSession)
	h.router.Handle("DELETE /projects/:id/agent/sessions/:sid", h.deleteSession)
	h.router.Handle("POST /projects/:id/agent/sessions/:sid/messages", h.prompt)
	h.router.Handle("GET /projects/:id/agent/sessions/:sid/messages", h.transcript)
	h.router.Handle("GET /projects/:id/agent/sessions/:sid/events", h.events)
	h.router.Handle("GET /projects/:id/agent/sessions/:sid/export", h.exportSession)
	h.router.Handle("POST /projects/:id/agent/sessions/:sid/abort", h.abort)
	h.router.Handle("POST /projects/:id/agent/runs/:rid/feedback", h.feedback)
	h.router.Handle("GET /projects/:id/agent/sessions/:sid/queue", h.queueList)
	h.router.Handle("POST /projects/:id/agent/sessions/:sid/queue", h.queueAdd)
	h.router.Handle("PUT /projects/:id/agent/sessions/:sid/queue/:qid", h.queueEdit)
	h.router.Handle("DELETE /projects/:id/agent/sessions/:sid/queue/:qid", h.queueRemove)
	h.router.Handle("POST /projects/:id/agent/sessions/:sid/queue/:qid/send", h.queueSendNow)
}

func (h *Host) agentCapabilities(w http.ResponseWriter, r *http.Request, prm Params) {
	if _, ok := h.project(w, prm["id"]); !ok {
		return
	}
	// The menu is the runtime's own model list, minus what the owner hid. Without a credential or a reachable runtime
	// only its default model is offered (the run then reports what is wrong).
	ad := h.adapter(h.opts.Agents.Default())
	caps := codingagent.LegacyCapabilities
	models := []codingagent.Model{codingagent.LegacyDefaultModel}
	if ad != nil {
		caps = ad.Capabilities()
		models = h.menu(r.Context(), ad)
	}
	WriteJSON(w, http.StatusOK, map[string]any{
		"runtime": caps.Runtime, "runtimeLabel": caps.Label, "streaming": caps.Streaming, "tools": caps.Tools, "pty": caps.PTY, "snapshots": caps.Snapshots,
		"cost_usage": caps.CostUsage, "evidence_pack": caps.EvidencePack, "subagents": caps.Subagents, "models": models, "followUps": true,
		"ui": map[string]bool{"showThinking": caps.ShowThinking, "showToolTrace": caps.ShowToolTrace},
	})
}

// menu is what the chat's model picker lists for an adapter: the models that can run now (Pi: the providers whose
// key is set; Cursor: the key's own model list, Auto when it cannot be had), without the models the owner hid.
func (h *Host) menu(ctx context.Context, ad codingagent.Adapter) []codingagent.Model {
	models := []codingagent.Model{ad.DefaultModel()}
	ownKeys := ad.Capabilities().ModelSource == codingagent.ModelSourceOwnKeys
	if ownKeys || (ad.HasCredential() && ad.Ready() == nil) {
		ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		list, err := ad.Models(ctx)
		cancel()
		switch {
		case err != nil:
			h.logf("model list: %v", err)
		case len(list) > 0 || ownKeys:
			models = list
		}
	}
	return h.visible(models)
}

// visible drops the models the owner hid in Settings; a list that would end up empty is kept whole.
func (h *Host) visible(models []codingagent.Model) []codingagent.Model {
	out := make([]codingagent.Model, 0, len(models))
	for _, m := range models {
		if !h.opts.Agents.Hidden(m.ID) {
			out = append(out, m)
		}
	}
	if len(out) == 0 {
		return models
	}
	return out
}

// adapter is the adapter of a runtime (nil when this server has none).
func (h *Host) adapter(runtime string) codingagent.Adapter { return h.opts.Agents.Of(runtime) }

// adapterOf is the adapter of a chat's own runtime.
func (h *Host) adapterOf(s store.Session) codingagent.Adapter {
	return h.adapter(codingagent.RuntimeOf(s.Runtime))
}

func (h *Host) sessionStatus(sid string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.runs[sid]; ok {
		return "running"
	}
	return "idle"
}

func (h *Host) sessionJSON(s store.Session) map[string]any {
	var title, last any
	if s.Title != "" {
		title = s.Title
	}
	if s.LastMessageAt != "" {
		last = s.LastMessageAt
	}
	return map[string]any{"id": s.ID, "projectId": s.ProjectID, "userId": "local", "runtime": codingagent.RuntimeOf(s.Runtime), "status": h.sessionStatus(s.ID),
		"title": title, "lastMessageAt": last, "createdAt": s.CreatedAt, "updatedAt": s.UpdatedAt}
}

func (h *Host) listSessions(w http.ResponseWriter, _ *http.Request, prm Params) {
	p, ok := h.project(w, prm["id"])
	if !ok {
		return
	}
	out := []map[string]any{}
	for _, s := range h.opts.Store.Sessions(p.ID) {
		out = append(out, h.sessionJSON(s))
	}
	WriteJSON(w, http.StatusOK, map[string]any{"sessions": out})
}

func (h *Host) createSession(w http.ResponseWriter, r *http.Request, prm Params) {
	p, ok := h.project(w, prm["id"])
	if !ok {
		return
	}
	sid := store.NewID()
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
	defer cancel()
	dir, branch, err := h.createWorkspace(ctx, p, sid)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "Could not prepare the chat's worktree: "+err.Error())
		return
	}
	now := store.Now()
	s := store.Session{ID: sid, ProjectID: p.ID, CreatedAt: now, UpdatedAt: now, Branch: branch, Runtime: h.opts.Agents.Default()}
	if dir != p.Path {
		s.Worktree = dir
	}
	if err := h.opts.Store.PutSession(s); err != nil {
		WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	WriteJSON(w, http.StatusCreated, map[string]any{"session": h.sessionJSON(s)})
}

func (h *Host) session(w http.ResponseWriter, prm Params) (store.Project, store.Session, bool) {
	p, ok := h.project(w, prm["id"])
	if !ok {
		return p, store.Session{}, false
	}
	s, err := h.opts.Store.Session(p.ID, prm["sid"])
	if err != nil {
		WriteError(w, http.StatusNotFound, "Chat not found")
		return p, s, false
	}
	return p, s, true
}

func (h *Host) stopRun(sid string) {
	h.mu.Lock()
	run := h.runs[sid]
	h.mu.Unlock()
	if run == nil {
		return
	}
	h.mu.Lock()
	run.stopped = true
	started, hardStop := run.run, run.cancel
	h.mu.Unlock()
	if started != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		_ = started.Cancel(ctx)
		cancel()
	}
	// The hard stop is this run's own: a follow-up that starts right after must not be cut by it.
	go func() {
		time.Sleep(15 * time.Second)
		hardStop()
	}()
}

func (h *Host) deleteSession(w http.ResponseWriter, _ *http.Request, prm Params) {
	p, s, ok := h.session(w, prm)
	if !ok {
		return
	}
	h.stopRun(s.ID)
	h.opts.Store.ClearFollowUps(s.ID)
	h.removeWorktree(p, s)
	_ = h.opts.Store.DeleteSession(s.ID)
	w.WriteHeader(http.StatusNoContent)
}

type promptBody struct {
	Text        string                   `json:"text"`
	ModelID     string                   `json:"modelId"`
	ModelParams []codingagent.ModelParam `json:"modelParams"`
	ClientMsgID string                   `json:"clientMsgId"`
	Images      []codingagent.Image      `json:"images"`
}

var imageTypes = map[string]bool{"image/png": true, "image/jpeg": true, "image/webp": true, "image/gif": true}

// validate checks the prompt; checkModel is the runtime's own refusal of a model id ("" = fine), nil when there is no runtime.
func (b promptBody) validate(checkModel func(string) string) error {
	n := utf8.RuneCountInString(b.Text)
	if strings.TrimSpace(b.Text) == "" || n > promptTextMax {
		return fmt.Errorf("Prompt must be 1–%d characters", promptTextMax)
	}
	if checkModel != nil {
		if msg := checkModel(b.ModelID); msg != "" {
			return errors.New(msg)
		}
	}
	if len(b.Images) > promptImagesMax {
		return fmt.Errorf("At most %d images per prompt", promptImagesMax)
	}
	for _, im := range b.Images {
		if !imageTypes[im.MediaType] || im.Data == "" || len(im.Data) > imageDataMax {
			return errors.New("Unsupported or too large image")
		}
	}
	if len(b.ClientMsgID) > 128 {
		return errors.New("clientMsgId too long")
	}
	return nil
}

func (h *Host) publish(sid string, e codingagent.Event) { h.bus.Publish(sid, e) }

func (h *Host) prompt(w http.ResponseWriter, r *http.Request, prm Params) {
	p, s, ok := h.session(w, prm)
	if !ok {
		return
	}
	var body promptBody
	if err := readJSON(r, 24<<20, &body); err != nil {
		WriteError(w, http.StatusBadRequest, "Invalid request")
		return
	}
	ad := h.adapterOf(s)
	if ad != nil && !h.opts.Agents.Enabled(ad.Runtime()) {
		WriteError(w, http.StatusConflict, "The "+ad.Capabilities().Label+" agent is turned off in Settings. Turn it on in Settings > Agents, or start a new chat with the default agent.")
		return
	}
	var checkModel func(string) string
	if ad != nil {
		checkModel = ad.CheckModel
	}
	if err := body.validate(checkModel); err != nil {
		WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	if ad == nil {
		WriteError(w, http.StatusServiceUnavailable, "The agent runtime is not part of this build")
		return
	}
	// Fail closed: the runtime's sandbox is not usable, no agent.
	if err := ad.Ready(); err != nil {
		h.agentUnavailable(w, err)
		return
	}
	if !ad.HasCredential() {
		WriteError(w, http.StatusServiceUnavailable, noCredential(ad).Error())
		return
	}
	cwd := h.sessionDir(p, s)
	// The project's network for this run (ADR 0015): the workspace sandbox.json and the install helper.
	if _, err := h.prepareRunNetwork(r.Context(), p, cwd); err != nil {
		WriteError(w, http.StatusConflict, err.Error())
		return
	}
	if err := ad.CheckWorkspace(cwd); err != nil {
		WriteError(w, http.StatusConflict, err.Error())
		return
	}
	runID := store.NewID()
	ctx, cancel := context.WithTimeout(context.Background(), agentRunTimeout)
	defer cancel()
	h.mu.Lock()
	if _, busy := h.runs[s.ID]; busy {
		h.mu.Unlock()
		WriteError(w, http.StatusConflict, "This chat is still working; wait or stop it")
		return
	}
	h.runs[s.ID] = &activeRun{runID: runID, projectID: p.ID, cancel: cancel}
	h.mu.Unlock()
	// The chat is free again when this handler is done, unless finishRun already freed it or handed it to a follow-up.
	released := false
	defer func() {
		if !released {
			h.mu.Lock()
			delete(h.runs, s.ID)
			h.mu.Unlock()
		}
	}()

	row, err := h.opts.Store.Append(store.Message{SessionID: s.ID, Role: "user", Content: body.Text, ClientID: body.ClientMsgID, RunID: runID})
	if err != nil {
		WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	// The same clientMsgId again (a double Enter/click or a repeated request): the message is stored once and runs once.
	if row.RunID != runID {
		WriteError(w, http.StatusConflict, "This message was already sent")
		return
	}
	if s.Title == "" {
		s.Title = oneLineTitle(body.Text)
	}
	ref := codingagent.Ref{SessionID: s.ID, RunID: runID}
	h.publish(s.ID, codingagent.SessionStatus{Ref: ref, Status: "running"})

	outcome := h.runPrompt(ctx, p, &s, body, ad, runID)
	status, _ := outcome["status"].(string)
	// After a clean run the chat goes straight on with the oldest queued follow-up (ADR 0010); the answer says so.
	next, more := h.finishRun(s.ID, status)
	released = true
	if more {
		outcome["continues"] = true
	} else {
		h.publish(s.ID, codingagent.SessionStatus{Ref: ref, Status: status})
		h.publishHeld(s.ID)
	}
	WriteJSON(w, http.StatusOK, outcome)
	if more {
		go h.deliverFollowUps(p.ID, s.ID, next)
	}
}

// runPrompt does the run and answers the PromptOutcome; the transcript gets the assistant row either way.
func (h *Host) runPrompt(ctx context.Context, p store.Project, s *store.Session, body promptBody, ad codingagent.Adapter, runID string) map[string]any {
	fail := func(msg string) map[string]any {
		_, _ = h.opts.Store.Append(store.Message{SessionID: s.ID, Role: "assistant", Content: "⚠ " + msg, RunID: runID})
		h.touch(s)
		return map[string]any{"status": "error", "text": "", "error": msg, "runId": runID}
	}
	if err := h.syncBeforeRun(ctx, p, *s); err != nil {
		return fail(err.Error())
	}
	// A Cargo app's preview is outside the agent's reach: its status and log are files in the work folder (agentpreview.go).
	stopReport := h.keepPreviewReport(p, h.sessionDir(p, *s))
	defer stopReport()
	// Network & tools (network.go, ADR 0015): the agent's install requests are answered while the run goes on.
	pol := h.opts.Store.Network(p.ID)
	stopInstall := onceFunc(h.keepInstallRequests(p, ad.Runtime(), h.sessionDir(p, *s), pol))
	defer stopInstall()
	sess, err := ad.Open(ctx, codingagent.OpenRequest{Resume: s.AgentID, Cwd: h.sessionDir(p, *s), ModelID: body.ModelID, ModelParams: body.ModelParams, Network: pol})
	if err != nil {
		var oe *codingagent.OpenError
		if errors.As(err, &oe) && oe.Phase == codingagent.PhaseModel {
			if errors.Is(err, codingagent.ErrUnknownModel) {
				return fail(err.Error() + " — pick another model (the list is refreshed when the chat is reopened)")
			}
			return fail(h.agentError(ad, "Could not start the agent: ", err))
		}
		return fail(h.agentError(ad, "Could not start the agent: ", err) + ad.DropModel(body.ModelID, err))
	}
	if handle := sess.Handle(); handle != s.AgentID {
		s.AgentID = handle
		_ = h.opts.Store.PutSession(*s)
	}
	// The harness (harness.go): the host notes, the system-level files and, for Pi, the rules as skills and the always
	// rules in its system prompt, all from the one source the Studio's Harness section edits.
	prompt, err := h.prepareHarness(p, h.sessionDir(p, *s), ad.Runtime(), body.Text)
	if err != nil {
		h.opts.Log("harness: " + err.Error())
		prompt = codingagent.Prompt{Text: h.promptFor(p, body.Text)}
	}
	prompt.Images = body.Images
	run := sess.Start(ctx, s.ID, runID, prompt, func(e codingagent.Event) { h.publish(s.ID, e) })
	h.mu.Lock()
	stopped := false
	if active := h.runs[s.ID]; active != nil {
		active.run = run
		stopped = active.stopped
	}
	h.mu.Unlock()
	if stopped { // Stop (or "send now") came while the session was being opened: stop the run the moment it exists
		cctx, ccancel := context.WithTimeout(context.Background(), 10*time.Second)
		_ = run.Cancel(cctx)
		ccancel()
	}
	res, sendErr := run.Wait()
	stopInstall() // no install may change the work folder while the host commits it
	lctx, lcancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer lcancel()
	changed, landErr := h.landRun(lctx, p, *s, body.Text)
	if len(changed) > 0 {
		h.publish(s.ID, codingagent.FilesChanged{Ref: codingagent.Ref{SessionID: s.ID, RunID: runID}, Paths: changed})
	}
	text := res.Text
	if text == "" {
		text = res.Summary
	}
	errMsg := ""
	switch {
	case sendErr != nil:
		errMsg = h.agentError(ad, "Agent run failed: ", sendErr) + ad.DropModel(body.ModelID, sendErr)
	case res.Error != "":
		errMsg = "Agent run " + strings.ToLower(res.Error) + ad.DropModel(body.ModelID, errors.New(res.Error))
	case landErr != nil:
		errMsg = landErr.Error()
	}
	content := text
	if errMsg != "" {
		content = strings.TrimSpace(text + "\n\n⚠ " + errMsg)
	}
	if content != "" {
		_, _ = h.opts.Store.Append(store.Message{SessionID: s.ID, Role: "assistant", Content: content, RunID: runID})
	}
	h.touch(s)
	out := map[string]any{"status": "idle", "text": text, "runId": runID, "toolCalls": res.ToolCalls, "filesChanged": len(changed)}
	if errMsg != "" {
		out["status"], out["error"] = "error", errMsg
	}
	if u := res.Usage; u != nil {
		out["usage"] = map[string]int64{"tokensIn": u.InputTokens, "tokensOut": u.OutputTokens, "cacheReadTokens": u.CacheReadTokens,
			"cacheWriteTokens": u.CacheWriteTokens, "reasoningTokens": u.ReasoningTokens, "totalTokens": u.TotalTokens}
	}
	line := fmt.Sprintf("run %s session %s runtime %s model %s: status %v tools %d files %d usage %+v", runID, s.ID, ad.Runtime(), body.ModelID, out["status"], res.ToolCalls, len(changed), res.Usage)
	if errMsg != "" {
		line += " error: " + oneLine(errMsg, 400)
	}
	h.opts.Log(line)
	return out
}

func (h *Host) touch(s *store.Session) {
	now := store.Now()
	s.LastMessageAt, s.UpdatedAt = now, now
	_ = h.opts.Store.PutSession(*s)
	if p, err := h.opts.Store.Project(s.ProjectID); err == nil {
		p.UpdatedAt = now
		_ = h.opts.Store.PutProject(p)
	}
}

func (h *Host) transcript(w http.ResponseWriter, r *http.Request, prm Params) {
	_, s, ok := h.session(w, prm)
	if !ok {
		return
	}
	after, _ := strconv.Atoi(r.URL.Query().Get("after"))
	msgs, err := h.opts.Store.Messages(s.ID, after)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := make([]map[string]any, 0, len(msgs))
	for _, m := range msgs {
		row := map[string]any{"id": m.ID, "sessionId": m.SessionID, "runId": m.RunID, "role": m.Role, "content": m.Content, "seq": m.Seq, "createdAt": m.CreatedAt}
		if m.Feedback != "" {
			row["feedback"] = m.Feedback
		}
		if m.FollowUp {
			row["followUp"] = true
		}
		out = append(out, row)
	}
	WriteJSON(w, http.StatusOK, map[string]any{"messages": out})
}

func (h *Host) events(w http.ResponseWriter, r *http.Request, prm Params) {
	_, s, ok := h.session(w, prm)
	if !ok {
		return
	}
	fl, _ := w.(http.Flusher)
	w.Header().Set("content-type", "text/event-stream")
	w.Header().Set("cache-control", "no-store")
	w.Header().Set("x-accel-buffering", "no")
	w.WriteHeader(http.StatusOK)
	ch, unsub := h.bus.Subscribe(s.ID)
	defer unsub()
	send := func(e codingagent.Event) bool {
		raw, _ := json.Marshal(e.Wire())
		if _, err := fmt.Fprintf(w, "data: %s\n\n", raw); err != nil {
			return false
		}
		if fl != nil {
			fl.Flush()
		}
		return true
	}
	if !send(codingagent.SessionStatus{Ref: codingagent.Ref{SessionID: s.ID}, Status: h.sessionStatus(s.ID)}) {
		return
	}
	// The queue as it is now, so a Studio that (re)connects shows the waiting follow-ups.
	if h.opts.Store.HasFollowUps(s.ID) {
		if !send(h.queueEvent(s.ID, nil, "")) {
			return
		}
	}
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case e := <-ch:
			if !send(e) {
				return
			}
		case <-tick.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			if fl != nil {
				fl.Flush()
			}
		}
	}
}

func (h *Host) exportSession(w http.ResponseWriter, _ *http.Request, prm Params) {
	p, s, ok := h.session(w, prm)
	if !ok {
		return
	}
	msgs, _ := h.opts.Store.Messages(s.ID, 0)
	rows := make([]map[string]any, 0, len(msgs))
	for _, m := range msgs {
		rows = append(rows, map[string]any{"role": m.Role, "text": m.Content, "createdAt": m.CreatedAt, "seq": m.Seq, "runId": m.RunID})
	}
	var title any
	if s.Title != "" {
		title = s.Title
	}
	bundle := map[string]any{"format": "buildy.chat.v1", "exportedAt": store.Now(), "projectId": p.ID,
		"session": map[string]any{"id": s.ID, "title": title, "runtime": codingagent.RuntimeOf(s.Runtime)}, "messages": rows}
	raw, _ := json.Marshal(bundle)
	sum := sha256.Sum256(raw)
	bundle["checksum"] = "sha256:" + hex.EncodeToString(sum[:])
	WriteJSON(w, http.StatusOK, bundle)
}

func (h *Host) abort(w http.ResponseWriter, _ *http.Request, prm Params) {
	_, s, ok := h.session(w, prm)
	if !ok {
		return
	}
	h.stopRun(s.ID)
	w.WriteHeader(http.StatusNoContent)
}

func (h *Host) feedback(w http.ResponseWriter, r *http.Request, prm Params) {
	p, ok := h.project(w, prm["id"])
	if !ok {
		return
	}
	var body struct {
		Rating string `json:"rating"`
	}
	if err := readJSON(r, 16<<10, &body); err != nil || (body.Rating != "up" && body.Rating != "down") {
		WriteError(w, http.StatusBadRequest, "rating must be up or down")
		return
	}
	s, err := h.opts.Store.SessionByRun(p.ID, prm["rid"])
	if err != nil {
		WriteError(w, http.StatusNotFound, "Run not found")
		return
	}
	if err := h.opts.Store.SetFeedback(s.ID, prm["rid"], body.Rating); err != nil {
		WriteError(w, http.StatusNotFound, "Run not found")
		return
	}
	WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// modelDropped marks a model that failed with an access or plan error unavailable for this key and says so.

// oneLine is s on one line, cut to max runes (for the log).
func oneLine(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > max {
		s = string(r[:max]) + "…"
	}
	return s
}
