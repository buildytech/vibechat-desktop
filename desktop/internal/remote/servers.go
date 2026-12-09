package remote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/buildytech/vibechat-desktop/protocol/auth"
)

// Saved servers (ADR 0023): the list, switching, forgetting another server and the multi-server toggle. Only the app's
// own origin (the start screen, answered by Middleware) and the native menu reach them; the proxy in front of a
// server's Studio answers GET /desktop/capabilities and refuses the rest, so a server can never add, switch or forget
// servers.

// Capabilities is GET /desktop/capabilities.
type Capabilities struct {
	MultiServer bool `json:"multiServer"`
	// ManageServers: this origin may add, switch and forget servers (the app's own; false through the proxy).
	ManageServers bool `json:"manageServers"`
}

// ServerEntry is one saved server in GET /desktop/servers (no secrets).
type ServerEntry struct {
	ID                 string `json:"id"`
	Label              string `json:"label"`
	Address            string `json:"address"`
	User               string `json:"user"`
	HostKeyFingerprint string `json:"hostKeyFingerprint"`
	TokenSaved         bool   `json:"tokenSaved"`
	Current            bool   `json:"current"`
	Connected          bool   `json:"connected"`
}

// Servers is GET /desktop/servers and the answer of PUT /desktop/servers/mode.
type Servers struct {
	MultiServer bool          `json:"multiServer"`
	Servers     []ServerEntry `json:"servers"`
}

// ServerModeInput is PUT /desktop/servers/mode.
type ServerModeInput struct {
	MultiServer bool `json:"multiServer"`
}

func (m *Manager) CapabilitiesPath() string { return m.o.Prefix + "/desktop/capabilities" }
func (m *Manager) ServersPath() string      { return m.o.Prefix + "/desktop/servers" }
func (m *Manager) ServerModePath() string   { return m.o.Prefix + "/desktop/servers/mode" }

func (m *Manager) isServersPath(p string) bool {
	return p == m.ServersPath() || p == m.ServerModePath()
}

// MultiServer reports the mode.
func (m *Manager) MultiServer() bool { return m.multi() }

// Servers answers the saved servers.
func (m *Manager) Servers() Servers {
	m.mu.Lock()
	st, cur, live, sessID := m.store, m.target, m.sess != nil, m.sessID
	m.mu.Unlock()
	out := Servers{MultiServer: st.Multi(), Servers: []ServerEntry{}}
	for _, t := range st.List() {
		_, err := m.o.Creds.Get(st.TokenName(t.ID))
		label := t.Label
		if label == "" {
			label = t.Address
		}
		current := cur != nil && cur.ID == t.ID
		out.Servers = append(out.Servers, ServerEntry{
			ID: t.ID, Label: label, Address: t.Address, User: t.User, HostKeyFingerprint: fingerprint(t.HostKey),
			TokenSaved: err == nil, Current: current, Connected: live && current && sessID == t.ID,
		})
	}
	return out
}

// savedFor answers the stored entry for a connect in multi-server mode: the one named by id (its address and user
// must be the input's), else the one with this address and user, else nil (a new server).
func (m *Manager) savedFor(id, addr, user string) (*Target, error) {
	m.mu.Lock()
	ms, _ := m.store.(*multiStore)
	m.mu.Unlock()
	if ms == nil {
		return nil, nil
	}
	if id == "" {
		return ms.find(addr, user), nil
	}
	if !idRe.MatchString(id) {
		return nil, fmt.Errorf("%q is not a saved server id", id)
	}
	t := ms.Get(id)
	if t == nil {
		return nil, errors.New("no saved server with this id (it was forgotten)")
	}
	if t.Address != addr || t.User != user {
		return nil, errors.New("the address and user are not the saved server's")
	}
	return t, nil
}

// freshPort picks the local window port of a server that has none yet: free now and not another saved server's, so
// every server keeps an origin (cookies, local storage) of its own.
func (m *Manager) freshPort(id string) int {
	m.mu.Lock()
	st := m.store
	m.mu.Unlock()
	taken := map[int]bool{}
	for _, t := range st.List() {
		if t.ID != id && t.ProxyPort > 0 {
			taken[t.ProxyPort] = true
		}
	}
	for range 20 {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return 0
		}
		p := ln.Addr().(*net.TCPAddr).Port
		_ = ln.Close()
		if !taken[p] {
			return p
		}
	}
	return 0
}

// reopen: the live session is the server with id; a fresh ticket moves the window back to its Studio (the start
// screen's Connect on the connected server). False when that is not the case or the ticket failed.
func (m *Manager) reopen(ctx context.Context, id string) bool {
	m.mu.Lock()
	s, origin, sid := m.sess, m.origin, m.sessID
	m.mu.Unlock()
	if s == nil || sid != id || origin == "" {
		return false
	}
	token, err := m.sessionToken()
	if err != nil {
		return false
	}
	ticket, err := s.ticket(ctx, m.o.Prefix, strings.TrimSpace(token))
	if err != nil {
		return false
	}
	go m.o.Navigate(origin + m.o.SessionPath + "?" + url.Values{m.o.TicketParam: {ticket}, auth.NextParam: {"/"}}.Encode())
	return true
}

// ShowServers is the native menu's Switch server (add false) and Add server (add true): the live connection closes
// (the server stays saved, not resumed at start) and the window shows the start screen's list or its Add form.
func (m *Manager) ShowServers(add bool) {
	u := "/?servers=list"
	if add {
		u = "/?servers=add"
	}
	m.op.Lock()
	defer m.op.Unlock()
	m.mu.Lock()
	live, t := m.sess != nil, m.target
	m.mu.Unlock()
	if !live {
		go m.o.Navigate(u)
		return
	}
	m.stop(u)
	m.mu.Lock()
	m.server, m.outdated, m.problem = nil, false, nil
	m.mu.Unlock()
	if t != nil && t.Active {
		cp := *t
		cp.Active = false
		m.saveTarget(&cp)
	}
}

// SetMultiServer turns multi-server mode on or off. On: remote.json's server becomes the first entry of servers.json
// and its token moves to host-token:<id>. Off: refused (ErrTooManyServers) with more than one server; the one server
// goes back to remote.json and CredHostToken. Either way new data is written first, then the mode, then the old data
// is removed, so a crash anywhere leaves a setup the next start finishes. A live connection is closed first.
func (m *Manager) SetMultiServer(on bool) (Servers, error) {
	m.op.Lock()
	defer m.op.Unlock()
	m.mu.Lock()
	st := m.store
	m.mu.Unlock()
	if st.Multi() == on {
		return m.Servers(), nil
	}
	dir := m.o.DataDir
	var next TargetStore
	if on {
		ms, _, err := toMultiData(dir, m.o.Creds)
		if err != nil {
			return m.Servers(), err
		}
		m.stop("")
		m.settle()
		if err := saveMode(dir, true); err != nil {
			return m.Servers(), err
		}
		if err := toMultiCleanup(dir, m.o.Creds); err != nil {
			m.o.Log("remote: multi-server mode on, old data left (removed at the next start): " + err.Error())
		}
		next = ms
	} else {
		ms, _ := st.(*multiStore)
		e, err := toSingleData(dir, m.o.Creds, ms, false)
		if err != nil {
			return m.Servers(), err
		}
		m.stop("")
		m.settle()
		if err := saveMode(dir, false); err != nil {
			return m.Servers(), err
		}
		if err := toSingleCleanup(dir, m.o.Creds, e); err != nil {
			m.o.Log("remote: multi-server mode off, servers.json left (removed at the next start): " + err.Error())
		}
		ss, err := openSingle(dir)
		if err != nil {
			return m.Servers(), err
		}
		next = ss
	}
	m.mu.Lock()
	m.store, m.target = next, next.Active()
	m.server, m.outdated, m.problem = nil, false, nil
	m.mu.Unlock()
	m.o.Log(fmt.Sprintf("remote: multi-server mode %v", on))
	return m.Servers(), nil
}

// localOrigin: a request from the app's own origin (the start screen): no Origin, the app's wails:// scheme or
// wails.localhost (Windows), or the request's own host. Any other origin, such as a server's Studio on
// http://127.0.0.1:<port> or a preview, is refused.
func localOrigin(r *http.Request) bool {
	o := r.Header.Get("Origin")
	if o == "" {
		return true
	}
	u, err := url.Parse(o)
	if err != nil || u.Host == "" {
		return false
	}
	if u.Scheme == "wails" || u.Hostname() == "wails.localhost" {
		return true
	}
	return u.Host == r.Host
}

// serveServers answers GET /desktop/servers and PUT /desktop/servers/mode in the app's own origin.
func (m *Manager) serveServers(w http.ResponseWriter, r *http.Request) {
	if !localOrigin(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "cross-origin request"})
		return
	}
	switch {
	case r.URL.Path == m.ServersPath() && r.Method == http.MethodGet:
		writeJSON(w, http.StatusOK, m.Servers())
	case r.URL.Path == m.ServerModePath() && r.Method == http.MethodPut:
		if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			writeJSON(w, http.StatusUnsupportedMediaType, map[string]string{"error": "send JSON"})
			return
		}
		var in ServerModeInput
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<10)).Decode(&in); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request: " + err.Error()})
			return
		}
		out, err := m.SetMultiServer(in.MultiServer)
		switch {
		case errors.Is(err, ErrTooManyServers):
			writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		case err != nil:
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		default:
			writeJSON(w, http.StatusOK, out)
		}
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method not allowed"})
	}
}

func (m *Manager) serveCapabilities(w http.ResponseWriter, r *http.Request, local bool) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method not allowed"})
		return
	}
	writeJSON(w, http.StatusOK, Capabilities{MultiServer: m.multi(), ManageServers: local && localOrigin(r)})
}

// proxyConnectAllowed: through the proxy (a server's Studio) a connect may only name the connected server again,
// never another saved server, a new one or a name (multi-server mode; single-server mode is as before).
func (m *Manager) proxyConnectAllowed(in ConnectInput) bool {
	m.mu.Lock()
	st, t := m.store, m.target
	m.mu.Unlock()
	if !st.Multi() {
		return true
	}
	if strings.TrimSpace(in.Label) != "" || t == nil {
		return false
	}
	if id := strings.TrimSpace(in.ID); id != "" && id != t.ID {
		return false
	}
	return strings.TrimSpace(in.Address) == t.Address && strings.TrimSpace(in.User) == t.User
}

// proxyDisconnectAllowed: through the proxy only the connected server may be disconnected or forgotten.
func (m *Manager) proxyDisconnectAllowed(id string) bool {
	if id == "" {
		return true
	}
	m.mu.Lock()
	t := m.target
	m.mu.Unlock()
	return t != nil && t.ID == id
}
