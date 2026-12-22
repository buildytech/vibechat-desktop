package remote

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"
)

const testSessionCookie = "vibechat_session"

type fakeTokenAuth struct {
	token    string
	mu       sync.Mutex
	tickets  map[string]time.Time
	sessions map[string]time.Time
}

func newFakeTokenAuth(tok string) *fakeTokenAuth {
	return &fakeTokenAuth{
		token:    tok,
		tickets:  map[string]time.Time{},
		sessions: map[string]time.Time{},
	}
}

func fakeRandID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func (a *fakeTokenAuth) bearer(r *http.Request) bool {
	got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return ok && subtle.ConstantTimeCompare([]byte(got), []byte(a.token)) == 1
}

func (a *fakeTokenAuth) IssueTicket(r *http.Request) (string, time.Time, error) {
	if !a.bearer(r) {
		return "", time.Time{}, errors.New("unauthorized")
	}
	id := fakeRandID()
	exp := time.Now().Add(time.Minute)
	a.mu.Lock()
	a.tickets[id] = exp
	a.mu.Unlock()
	return id, exp, nil
}

func (a *fakeTokenAuth) SessionHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tk := r.URL.Query().Get(TicketParam)
		a.mu.Lock()
		exp, ok := a.tickets[tk]
		if ok {
			delete(a.tickets, tk)
		}
		var sid string
		if ok && time.Now().Before(exp) {
			sid = fakeRandID()
			a.sessions[sid] = time.Now().Add(12 * time.Hour)
		}
		a.mu.Unlock()
		if sid == "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		http.SetCookie(w, &http.Cookie{
			Name:     testSessionCookie,
			Value:    sid,
			Path:     "/",
			HttpOnly: true,
			SameSite: http.SameSiteStrictMode,
		})
		w.Header().Set("content-type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(SignedInPage(r.URL.Query().Get(NextParam))))
	})
}

func (a *fakeTokenAuth) middleware(apiPrefix string, public func(*http.Request) bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !LoopbackHost(r.Host) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if public != nil && public(r) {
			next.ServeHTTP(w, r)
			return
		}
		if a.bearer(r) {
			next.ServeHTTP(w, r)
			return
		}
		if c, err := r.Cookie(testSessionCookie); err == nil {
			a.mu.Lock()
			exp, ok := a.sessions[c.Value]
			a.mu.Unlock()
			if ok && time.Now().Before(exp) {
				next.ServeHTTP(w, r)
				return
			}
		}
		if r.URL.Path == apiPrefix || strings.HasPrefix(r.URL.Path, apiPrefix+"/") {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
	})
}
