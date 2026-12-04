package remote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// UpdateCommand is the console fallback when the server is too old for POST /host/update.
const UpdateCommand = "sudo vibechat-server update"

// Update is DesktopUpdateSchema (ADR 0007).
type Update struct {
	Supported     bool   `json:"supported"`
	Command       string `json:"command"`
	State         string `json:"state,omitempty"`
	Current       string `json:"current,omitempty"`
	Latest        string `json:"latest,omitempty"`
	Installed     string `json:"installed,omitempty"`
	Error         string `json:"error,omitempty"`
	RequestedAt   int64  `json:"requestedAt,omitempty"`
	StartedAt     int64  `json:"startedAt,omitempty"`
	FinishedAt    int64  `json:"finishedAt,omitempty"`
	At            string `json:"at,omitempty"`
	ServerVersion string `json:"serverVersion,omitempty"`
}

func (m *Manager) UpdatePath() string { return m.o.Prefix + "/desktop/update" }

func (m *Manager) isUpdatePath(p string) bool { return p == m.UpdatePath() }

func fallbackUpdate() Update {
	return Update{Supported: false, Command: UpdateCommand, State: "idle"}
}

func (m *Manager) decorateUpdate(u Update) Update {
	u.Command = UpdateCommand
	m.mu.Lock()
	if m.server != nil {
		u.ServerVersion = m.server.Version
	}
	m.mu.Unlock()
	return u
}

// hostUpdate calls POST /host/update or GET /host/update/status with the Bearer host token.
func (s *session) hostUpdate(ctx context.Context, prefix, token, method, path string) (Update, int, error) {
	var u Update
	req, err := http.NewRequestWithContext(ctx, method, "http://"+ServerAPI+prefix+path, nil)
	if err != nil {
		return u, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := s.api().Do(req)
	if err != nil {
		return u, 0, err
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	if res.StatusCode == http.StatusNotFound || res.StatusCode == http.StatusNotImplemented {
		return fallbackUpdate(), res.StatusCode, nil
	}
	if err := json.Unmarshal(raw, &u); err != nil && res.StatusCode != http.StatusOK {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(raw, &e)
		if e.Error == "" {
			e.Error = res.Status
		}
		return u, res.StatusCode, errors.New(e.Error)
	}
	u.Supported = res.StatusCode == http.StatusOK || res.StatusCode == http.StatusConflict || res.StatusCode == http.StatusTooManyRequests
	u.Command = UpdateCommand
	if res.StatusCode != http.StatusOK && u.Error == "" {
		return u, res.StatusCode, fmt.Errorf("update: %s", res.Status)
	}
	return u, res.StatusCode, nil
}

func (m *Manager) tokenAndSession() (*session, string, error) {
	m.mu.Lock()
	s := m.sess
	m.mu.Unlock()
	if s == nil {
		return nil, "", errors.New("connect to the server first")
	}
	token, err := m.o.Creds.Get(CredHostToken)
	if err != nil {
		return nil, "", errors.New("the host token is not in the system keychain: connect with it again")
	}
	return s, strings.TrimSpace(token), nil
}

// UpdateNow starts the official updater on the connected server (Bearer, no arguments).
func (m *Manager) UpdateNow(ctx context.Context) (Update, int, error) {
	s, token, err := m.tokenAndSession()
	if err != nil {
		return fallbackUpdate(), http.StatusConflict, err
	}
	u, code, err := s.hostUpdate(ctx, m.o.Prefix, token, http.MethodPost, "/host/update")
	if err != nil {
		return m.decorateUpdate(u), code, err
	}
	if u.Supported {
		m.noteUpdate(u)
	}
	return m.decorateUpdate(u), code, nil
}

// UpdateStatus is GET /host/update/status. When the official update has just been installed, the window is signed in
// again so it shows the new version.
func (m *Manager) UpdateStatus(ctx context.Context) (Update, int, error) {
	s, token, err := m.tokenAndSession()
	if err != nil {
		return fallbackUpdate(), http.StatusConflict, err
	}
	u, code, err := s.hostUpdate(ctx, m.o.Prefix, token, http.MethodGet, "/host/update/status")
	if err != nil {
		// The server is restarting after an install: keep "running" so the UI stays on the progress line.
		if in, ok := m.updateFlight(); ok {
			in.State, in.Error, in.Supported = "running", "", true
			return m.decorateUpdate(in), http.StatusOK, nil
		}
		return m.decorateUpdate(u), code, err
	}
	if u.Supported {
		m.noteUpdate(u)
		if u.State == "installed" {
			m.resumeAfterUpdate(ctx)
			u = m.decorateUpdate(u)
		}
	}
	return m.decorateUpdate(u), code, nil
}

func (m *Manager) noteUpdate(u Update) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastUpdate = u
}

func (m *Manager) updateFlight() (Update, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.lastUpdate.State
	return m.lastUpdate, st == "requested" || st == "running"
}

func (m *Manager) resumeAfterUpdate(ctx context.Context) {
	s, token, err := m.tokenAndSession()
	if err != nil {
		return
	}
	var hello Hello
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		var e error
		hello, e = s.hello(ctx, m.o.Prefix)
		if e == nil && hello.ServerVersion != "" {
			break
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(500 * time.Millisecond):
		}
	}
	if hello.ServerVersion == "" {
		return
	}
	m.mu.Lock()
	already := m.updateResumed == hello.ServerVersion
	if !already {
		m.updateResumed = hello.ServerVersion
		m.server, m.outdated = &ServerView{Version: hello.ServerVersion, Protocol: hello.Protocol, MinClientProtocol: hello.MinClientProtocol, InstanceID: hello.InstanceID}, versionLess(hello.ServerVersion, m.o.AppVersion)
	}
	m.mu.Unlock()
	if already {
		return
	}
	m.o.Log("remote: server is now " + hello.ServerVersion + " after the official update")
	if token == "" {
		return
	}
	m.Open(ctx, "/settings")
}

func (m *Manager) serveUpdate(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != m.UpdatePath() {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
	defer cancel()
	var (
		u    Update
		code int
		err  error
	)
	switch r.Method {
	case http.MethodGet:
		u, code, err = m.UpdateStatus(ctx)
	case http.MethodPost:
		u, code, err = m.UpdateNow(ctx)
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "GET or POST"})
		return
	}
	if code == 0 {
		code = http.StatusOK
	}
	if err != nil && (code == http.StatusOK || u.State == "") {
		if code == http.StatusOK {
			code = http.StatusInternalServerError
		}
		if u.Command == "" {
			u = m.decorateUpdate(fallbackUpdate())
		}
		u.Error = err.Error()
		writeJSON(w, code, u)
		return
	}
	writeJSON(w, code, u)
}
