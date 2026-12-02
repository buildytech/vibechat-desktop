package host

import (
	"context"
	"net/http"
	"time"

	"github.com/buildytech/vibechat-desktop/server/internal/codingagent"
)

func (h *Host) registerAgentSettings() {
	h.router.Handle("GET /me/agents", h.getAgents)
	h.router.Handle("PUT /me/agents", h.putAgents)
}

// agentsJSON is the body of GET and PUT /me/agents: the runtimes this edition allows, each with whether it is on, why
// it cannot run now, its credential slot (state only, never the key) and the models it offers now; plus the default
// agent and the hidden models. Additive to the seam.
func (h *Host) agentsJSON(ctx context.Context) map[string]any {
	set := h.opts.Agents.Settings()
	agents := []map[string]any{}
	for _, rt := range h.opts.Agents.Runtimes() {
		ad := h.adapter(rt)
		caps := ad.Capabilities()
		status, detail := codingagent.StatusOf(ad)
		entry := map[string]any{"runtime": rt, "label": caps.Label, "enabled": h.opts.Agents.Enabled(rt),
			"status": status, "detail": detail, "modelSource": caps.ModelSource}
		if spec := ad.Credential(); spec != nil {
			cred := map[string]any{"providerId": spec.Provider, "label": spec.Label, "saved": false}
			if key, source := spec.Store.Key(); key != "" {
				cred["saved"], cred["masked"], cred["hint"] = true, spec.Mask(key), source
			}
			entry["credential"] = cred
		}
		models := []map[string]any{}
		if status == codingagent.StatusReady {
			cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
			if list, err := ad.Models(cctx); err == nil {
				for _, m := range list {
					models = append(models, map[string]any{"id": m.ID, "label": m.Label, "provider": m.Provider, "hidden": h.opts.Agents.Hidden(m.ID)})
				}
			} else {
				h.logf("model list: %v", err)
			}
			cancel()
		}
		entry["models"] = models
		agents = append(agents, entry)
	}
	return map[string]any{"default": set.Default, "agents": agents, "hiddenModels": set.HiddenModels}
}

func (h *Host) getAgents(w http.ResponseWriter, r *http.Request, _ Params) {
	WriteJSON(w, http.StatusOK, h.agentsJSON(r.Context()))
}

// putAgents changes what Settings > Agents offers; every field is optional and an omitted one stays as it is.
func (h *Host) putAgents(w http.ResponseWriter, r *http.Request, _ Params) {
	var body struct {
		Enabled      *[]string `json:"enabled"`
		Default      *string   `json:"default"`
		HiddenModels *[]string `json:"hiddenModels"`
	}
	if err := readJSON(r, 64<<10, &body); err != nil {
		WriteError(w, http.StatusBadRequest, "Invalid request")
		return
	}
	h.agentsMu.Lock()
	defer h.agentsMu.Unlock()
	next := h.opts.Agents.Settings()
	if body.Enabled != nil {
		next.Enabled = *body.Enabled
	}
	if body.Default != nil {
		next.Default = *body.Default
	}
	if body.HiddenModels != nil {
		next.HiddenModels = *body.HiddenModels
	}
	if err := h.opts.Agents.Configure(next); err != nil {
		WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	if f := h.opts.AgentSettingsFile; f != "" {
		if err := codingagent.SaveSettings(f, h.opts.Agents.Settings()); err != nil {
			WriteError(w, http.StatusInternalServerError, "Could not save the agent settings: "+err.Error())
			return
		}
	}
	WriteJSON(w, http.StatusOK, h.agentsJSON(r.Context()))
}
