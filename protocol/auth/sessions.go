package auth

import (
	"encoding/json"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"
)

// LogoutPath ends this browser's session (POST); SessionsPath + "/revoke-all" ends every session of the server.
const (
	LogoutPath   = "/auth/logout"
	SessionsPath = "/auth/sessions"
	StatusPath   = "/auth/status"
)

// secureRequest: the request came over TLS, directly or through the owner's TLS edge (X-Forwarded-Proto: https).
func secureRequest(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

// sessionCookie is the session cookie for value s: HttpOnly, SameSite=Strict, Secure whenever the request came over
// HTTPS (a plain-HTTP loopback tunnel keeps it without Secure, or the WebView would drop it).
func sessionCookie(r *http.Request, s string) *http.Cookie {
	return &http.Cookie{Name: SessionCookie, Value: s, Path: "/", HttpOnly: true, Secure: secureRequest(r), SameSite: http.SameSiteStrictMode}
}

func clearCookie(r *http.Request) *http.Cookie {
	c := sessionCookie(r, "")
	c.MaxAge = -1
	c.Expires = time.Unix(1, 0)
	return c
}

func (a *TokenAuth) openSession() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.openSessionLocked(a.now())
}

func (a *TokenAuth) openSessionLocked(now time.Time) string {
	for k, e := range a.sessions {
		if now.After(e) {
			delete(a.sessions, k)
		}
	}
	s := randomID()
	a.sessions[s] = now.Add(SessionTTL)
	return s
}

// Logout ends the session of the request's cookie (if any).
func (a *TokenAuth) Logout(r *http.Request) {
	if c, err := r.Cookie(SessionCookie); err == nil && c.Value != "" {
		a.mu.Lock()
		delete(a.sessions, c.Value)
		a.mu.Unlock()
	}
}

// RevokeAll ends every session and drops every unused ticket; it answers how many sessions were open. The host token
// itself stays valid (a new one: `vibechat-server token new`).
func (a *TokenAuth) RevokeAll() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	n := len(a.sessions)
	a.sessions = map[string]time.Time{}
	a.tickets = map[string]time.Time{}
	return n
}

// SessionCount is the number of live sessions.
func (a *TokenAuth) SessionCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	now, n := a.now(), 0
	for _, e := range a.sessions {
		if !now.After(e) {
			n++
		}
	}
	return n
}

// jsonPost: a state-changing JSON call from the Studio's own page. Requiring a JSON body (or none) and refusing a
// cross-site Fetch Metadata keeps HTML forms of other sites out.
func jsonPost(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "POST only")
		return false
	}
	switch r.Header.Get("Sec-Fetch-Site") {
	case "cross-site", "same-site":
		writeError(w, http.StatusForbidden, "cross-origin request refused")
		return false
	}
	if ct := r.Header.Get("Content-Type"); ct != "" && !strings.HasPrefix(ct, "application/json") {
		writeError(w, http.StatusUnsupportedMediaType, "application/json only")
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("content-type", "application/json")
	w.Header().Set("cache-control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// SessionRoutes are the browser session routes. LogoutPath is safe to leave public (it only ends the caller's own
// session); every other route must sit behind the auth middleware. browserLogin tells the Studio whether a sign-in
// form exists (so it offers "Sign out").
func (a *TokenAuth) SessionRoutes(mux *http.ServeMux, browserLogin bool) {
	mux.HandleFunc(LogoutPath, func(w http.ResponseWriter, r *http.Request) {
		if !jsonPost(w, r) {
			return
		}
		a.Logout(r)
		http.SetCookie(w, clearCookie(r))
		next := "/"
		if browserLogin {
			next = LoginPath
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "next": next})
	})
	mux.HandleFunc(SessionsPath+"/revoke-all", func(w http.ResponseWriter, r *http.Request) {
		if !jsonPost(w, r) {
			return
		}
		n := a.RevokeAll()
		http.SetCookie(w, clearCookie(r))
		next := "/"
		if browserLogin {
			next = LoginPath
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "revoked": n, "next": next})
	})
	mux.HandleFunc(StatusPath, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeError(w, http.StatusMethodNotAllowed, "GET only")
			return
		}
		p, _ := a.Authenticate(r)
		st := map[string]any{"method": p.Method, "browserLogin": browserLogin, "sessions": a.SessionCount(), "totp": a.totpStatus()}
		writeJSON(w, http.StatusOK, st)
	})
	a.totpRoutes(mux)
}

// ClientIP is the address a login attempt counts against: the peer, or, when the peer is a trusted proxy, the
// rightmost X-Forwarded-For entry that is not itself a trusted proxy (what the edge saw; entries further left are
// whatever the client claimed).
func ClientIP(r *http.Request, trusted []netip.Prefix) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	peer, err := netip.ParseAddr(host)
	if err != nil {
		return host
	}
	peer = peer.Unmap()
	inTrusted := func(a netip.Addr) bool {
		for _, p := range trusted {
			if p.Contains(a) {
				return true
			}
		}
		return false
	}
	if !inTrusted(peer) {
		return peer.String()
	}
	var hops []string
	for _, v := range r.Header.Values("X-Forwarded-For") {
		hops = append(hops, strings.Split(v, ",")...)
	}
	for i := len(hops) - 1; i >= 0; i-- {
		a, err := netip.ParseAddr(strings.TrimSpace(hops[i]))
		if err != nil {
			break
		}
		if a = a.Unmap(); !inTrusted(a) {
			return a.String()
		}
	}
	return peer.String()
}

// ParseTrustedProxies reads "127.0.0.1,10.0.0.0/8" (addresses or CIDR prefixes).
func ParseTrustedProxies(v string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, f := range strings.Split(v, ",") {
		if f = strings.TrimSpace(f); f == "" {
			continue
		}
		if strings.Contains(f, "/") {
			p, err := netip.ParsePrefix(f)
			if err != nil {
				return nil, err
			}
			out = append(out, p.Masked())
			continue
		}
		a, err := netip.ParseAddr(f)
		if err != nil {
			return nil, err
		}
		out = append(out, netip.PrefixFrom(a.Unmap(), a.Unmap().BitLen()))
	}
	return out, nil
}

// limiter allows per attempts per key and total attempts overall in each window.
type limiter struct {
	per, total int
	window     time.Duration
	now        func() time.Time

	mu     sync.Mutex
	start  time.Time
	counts map[string]int
	all    int
}

func newLimiter(per, total int, window time.Duration, now func() time.Time) *limiter {
	return &limiter{per: per, total: total, window: window, now: now, counts: map[string]int{}}
}

func (l *limiter) allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if now.Sub(l.start) > l.window {
		l.start, l.all, l.counts = now, 0, map[string]int{}
	}
	// One noisy address uses up its own budget, not the server's: only its allowed attempts count towards total.
	l.counts[key]++
	if l.counts[key] > l.per {
		return false
	}
	l.all++
	return l.all <= l.total
}
