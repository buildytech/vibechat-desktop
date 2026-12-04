package host

import (
	"io"
	"net/http"
	"strings"
	"time"
)

// UpdateStatus is HostUpdateStatusSchema: the official updater's progress (ADR 0007).
type UpdateStatus struct {
	State       string `json:"state"`
	Current     string `json:"current,omitempty"`
	Latest      string `json:"latest,omitempty"`
	Installed   string `json:"installed,omitempty"`
	Error       string `json:"error,omitempty"`
	RequestedAt int64  `json:"requestedAt,omitempty"`
	StartedAt   int64  `json:"startedAt,omitempty"`
	FinishedAt  int64  `json:"finishedAt,omitempty"`
	At          string `json:"at"`
}

// Updater is the on-demand official update (vibechat-server): write the request file the path unit watches, and
// read the status the root updater writes. The service user never runs the installer itself.
type Updater interface {
	// Request records a new official-update request (no arguments). 409 if one is already running, 429 if too soon.
	Request() (UpdateStatus, int, error)
	Status() (UpdateStatus, error)
}

func (h *Host) registerUpdate() {
	h.router.Handle("POST /host/update", h.updateNow)
	h.router.Handle("GET /host/update/status", h.updateStatus)
}

func (h *Host) updateAuth(w http.ResponseWriter, r *http.Request) bool {
	if h.opts.Updater == nil || h.opts.Bearer == nil {
		WriteError(w, http.StatusNotImplemented, "This host has no on-demand update")
		return false
	}
	if !h.opts.Bearer(r) {
		WriteError(w, http.StatusUnauthorized, "the host token is required (Bearer)")
		return false
	}
	return true
}

func (h *Host) updateNow(w http.ResponseWriter, r *http.Request, _ Params) {
	if !h.updateAuth(w, r) {
		return
	}
	if r.URL.RawQuery != "" {
		WriteError(w, http.StatusBadRequest, "this route takes no arguments")
		return
	}
	raw, _ := io.ReadAll(io.LimitReader(r.Body, 64))
	if s := strings.TrimSpace(string(raw)); s != "" && s != "{}" {
		WriteError(w, http.StatusBadRequest, "this route takes no arguments")
		return
	}
	st, code, err := h.opts.Updater.Request()
	if st.At == "" {
		st.At = time.Now().UTC().Format(time.RFC3339)
	}
	if err != nil {
		if st.Error == "" {
			st.Error = err.Error()
		}
		if st.State == "" {
			st.State = "failed"
		}
		if code == 0 {
			code = http.StatusInternalServerError
		}
		WriteJSON(w, code, st)
		return
	}
	WriteJSON(w, http.StatusOK, st)
}

func (h *Host) updateStatus(w http.ResponseWriter, r *http.Request, _ Params) {
	if !h.updateAuth(w, r) {
		return
	}
	st, err := h.opts.Updater.Status()
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "update status: "+err.Error())
		return
	}
	if st.At == "" {
		st.At = time.Now().UTC().Format(time.RFC3339)
	}
	WriteJSON(w, http.StatusOK, st)
}
