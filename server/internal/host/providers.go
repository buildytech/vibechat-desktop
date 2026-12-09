package host

import (
	"errors"
	"net/http"
	"time"

	"github.com/buildytech/vibechat-desktop/server/internal/providers"
)

// Settings > Agents > Pi > Providers (ADR 0026): the Pi contour's providers after install. A key goes in on PUT and
// is never answered; GET says only whether one is stored.
func (h *Host) registerProviders() {
	h.router.Handle("GET /me/agents/pi/providers", h.getProviders)
	h.router.Handle("POST /me/agents/pi/providers/test", h.testProvider)
	h.router.Handle("PUT /me/agents/pi/providers/:pid", h.putProvider)
	h.router.Handle("DELETE /me/agents/pi/providers/:pid", h.deleteProvider)
	h.router.Handle("PUT /me/agents/pi/default", h.putPiDefault)
	h.router.Handle("POST /me/agents/pi/apply", h.applyProviders)
}

func (h *Host) providersOff(w http.ResponseWriter) bool {
	if h.opts.Providers == nil {
		WriteError(w, http.StatusNotFound, "The providers editor is not available on this host")
		return true
	}
	return false
}

func providersError(w http.ResponseWriter, err error) {
	var pe *providers.Error
	if errors.As(err, &pe) {
		WriteError(w, pe.Status, pe.Message)
		return
	}
	WriteError(w, http.StatusInternalServerError, "Saving the providers failed: "+err.Error())
}

func (h *Host) getProviders(w http.ResponseWriter, r *http.Request, _ Params) {
	if h.providersOff(w) {
		return
	}
	s, err := h.opts.Providers.State()
	if err != nil {
		providersError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, s)
}

func (h *Host) testProvider(w http.ResponseWriter, r *http.Request, _ Params) {
	if h.providersOff(w) {
		return
	}
	var in providers.TestInput
	if err := readJSON(r, 16<<10, &in); err != nil {
		WriteError(w, http.StatusBadRequest, "Invalid request")
		return
	}
	WriteJSON(w, http.StatusOK, h.opts.Providers.Test(r.Context(), in))
}

func (h *Host) putProvider(w http.ResponseWriter, r *http.Request, p Params) {
	if h.providersOff(w) {
		return
	}
	var in providers.SaveInput
	if err := readJSON(r, 256<<10, &in); err != nil {
		WriteError(w, http.StatusBadRequest, "Invalid request")
		return
	}
	in.ID = p["pid"]
	s, err := h.opts.Providers.Save(in)
	if err != nil {
		providersError(w, err)
		return
	}
	h.logf("providers: saved %s", in.ID)
	WriteJSON(w, http.StatusOK, s)
}

func (h *Host) deleteProvider(w http.ResponseWriter, r *http.Request, p Params) {
	if h.providersOff(w) {
		return
	}
	s, err := h.opts.Providers.Remove(p["pid"])
	if err != nil {
		providersError(w, err)
		return
	}
	h.logf("providers: removed %s", p["pid"])
	WriteJSON(w, http.StatusOK, s)
}

func (h *Host) putPiDefault(w http.ResponseWriter, r *http.Request, _ Params) {
	if h.providersOff(w) {
		return
	}
	var in struct {
		Provider string `json:"provider"`
		Model    string `json:"model"`
	}
	if err := readJSON(r, 4<<10, &in); err != nil {
		WriteError(w, http.StatusBadRequest, "Invalid request")
		return
	}
	s, err := h.opts.Providers.SetDefault(in.Provider, in.Model)
	if err != nil {
		providersError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, s)
}

// applyProviders answers first, then the server restarts (systemd starts it again within seconds).
func (h *Host) applyProviders(w http.ResponseWriter, r *http.Request, _ Params) {
	if h.providersOff(w) {
		return
	}
	s, err := h.opts.Providers.State()
	if err != nil {
		providersError(w, err)
		return
	}
	if !s.Pending {
		WriteJSON(w, http.StatusOK, map[string]any{"restarting": false})
		return
	}
	WriteJSON(w, http.StatusAccepted, map[string]any{"restarting": true})
	if fl, ok := w.(http.Flusher); ok {
		fl.Flush()
	}
	go func() {
		time.Sleep(500 * time.Millisecond)
		if _, err := h.opts.Providers.Apply(); err != nil {
			h.logf("providers: apply: %v", err)
		}
	}()
}
