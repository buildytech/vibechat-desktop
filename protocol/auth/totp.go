package auth

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/buildytech/vibechat-desktop/internal/privfile"
	"rsc.io/qr"
)

// TOTP (RFC 6238: SHA-1, 6 digits, 30 s, one step of clock drift) is the optional second factor of the browser
// sign-in form. The secret is kept in <data>/auth/totp.json (0600) because the server must compute the codes; the
// recovery codes are kept only as SHA-256 hashes and each works once. The secret and the recovery codes are shown
// once, when the owner turns the factor on, and never logged. The desktop app's ticket flow (Bearer host token over
// the SSH tunnel) is not affected: the SSH key is its second factor.

const (
	totpPeriod    = 30
	totpDigits    = 6
	recoveryCount = 10
	pendingTTL    = 10 * time.Minute
	totpIssuer    = "VibeChat"
)

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

type totpFile struct {
	Secret   string   `json:"secret"`   // base32
	Recovery []string `json:"recovery"` // hex sha256 of unused recovery codes
	LastStep int64    `json:"lastStep"` // the last accepted step (no replay)
}

type totpStore struct {
	path string

	mu         sync.Mutex
	f          *totpFile // nil = off
	pending    string    // a secret being set up
	pendingExp time.Time
}

// UseTOTPFile turns on the optional second factor's storage at path (<data>/auth/totp.json). The factor is active
// only once the owner enables it (the file exists).
func (a *TokenAuth) UseTOTPFile(path string) error {
	t := &totpStore{path: path}
	raw, err := privfile.Read(path)
	switch {
	case err == nil:
		var f totpFile
		if err := json.Unmarshal(raw, &f); err != nil || f.Secret == "" {
			return fmt.Errorf("%s is not a TOTP file", path)
		}
		t.f = &f
	case errors.Is(err, os.ErrNotExist):
	default:
		return err
	}
	a.totp = t
	return nil
}

// TOTPEnabled reports whether the sign-in form asks for a one-time code.
func (a *TokenAuth) TOTPEnabled() bool {
	if a.totp == nil {
		return false
	}
	a.totp.mu.Lock()
	defer a.totp.mu.Unlock()
	return a.totp.f != nil
}

func (a *TokenAuth) totpStatus() map[string]any {
	if a.totp == nil {
		return map[string]any{"available": false, "enabled": false}
	}
	a.totp.mu.Lock()
	defer a.totp.mu.Unlock()
	if a.totp.f == nil {
		return map[string]any{"available": true, "enabled": false}
	}
	return map[string]any{"available": true, "enabled": true, "recoveryLeft": len(a.totp.f.Recovery)}
}

// totpCode is the code of secret at step.
func totpCode(secret []byte, step int64) string {
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(step))
	m := hmac.New(sha1.New, secret)
	m.Write(msg[:])
	h := m.Sum(nil)
	off := h[len(h)-1] & 0x0f
	v := binary.BigEndian.Uint32(h[off:off+4]) & 0x7fffffff
	return fmt.Sprintf("%06d", v%1000000)
}

// matchStep answers the step (now-1..now+1) whose code is code, or -1.
func matchStep(secretB32, code string, now time.Time) int64 {
	secret, err := b32.DecodeString(secretB32)
	if err != nil || len(code) != totpDigits {
		return -1
	}
	cur := now.Unix() / totpPeriod
	found := int64(-1)
	for d := int64(-1); d <= 1; d++ {
		if subtle.ConstantTimeCompare([]byte(totpCode(secret, cur+d)), []byte(code)) == 1 {
			found = cur + d
		}
	}
	return found
}

func normCode(c string) string {
	return strings.ToLower(strings.NewReplacer(" ", "", "-", "").Replace(strings.TrimSpace(c)))
}

func hashRecovery(c string) string {
	s := sha256.Sum256([]byte(normCode(c)))
	return hex.EncodeToString(s[:])
}

// check accepts a current TOTP code (each step once) or an unused recovery code (then spent). Changes are saved.
func (t *totpStore) check(code string, now time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.f == nil {
		return true
	}
	c := normCode(code)
	if c == "" {
		return false
	}
	if step := matchStep(t.f.Secret, c, now); step >= 0 {
		if step <= t.f.LastStep {
			return false
		}
		t.f.LastStep = step
		_ = t.saveLocked()
		return true
	}
	h := hashRecovery(c)
	for i, r := range t.f.Recovery {
		if subtle.ConstantTimeCompare([]byte(r), []byte(h)) == 1 {
			t.f.Recovery = append(t.f.Recovery[:i:i], t.f.Recovery[i+1:]...)
			_ = t.saveLocked()
			return true
		}
	}
	return false
}

func (t *totpStore) saveLocked() error {
	if t.f == nil {
		if err := os.Remove(t.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	raw, err := json.Marshal(t.f)
	if err != nil {
		return err
	}
	return privfile.Write(t.path, raw)
}

func randomRecovery() string {
	b := make([]byte, 10)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	s := strings.ToLower(b32.EncodeToString(b)) // 16 chars
	return s[:4] + "-" + s[4:8] + "-" + s[8:12] + "-" + s[12:16]
}

// qrSVG draws text as an SVG QR code (black modules on white, 4-module quiet zone).
func qrSVG(text string) string {
	c, err := qr.Encode(text, qr.M)
	if err != nil {
		return ""
	}
	n := c.Size + 8
	var b bytes.Buffer
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" shape-rendering="crispEdges"><rect width="%d" height="%d" fill="#fff"/><path fill="#000" d="`, n, n, n, n)
	for y := 0; y < c.Size; y++ {
		for x := 0; x < c.Size; x++ {
			if c.Black(x, y) {
				fmt.Fprintf(&b, "M%d %dh1v1h-1z", x+4, y+4)
			}
		}
	}
	b.WriteString(`"/></svg>`)
	return b.String()
}

func readCode(r *http.Request) string {
	var body struct {
		Code string `json:"code"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body)
	return body.Code
}

// totpRoutes: POST /auth/totp/setup (a new secret, shown once, not active yet), POST /auth/totp/enable {code} (proves
// the app has it; answers the recovery codes once), POST /auth/totp/disable {code} (a current code or a recovery code).
// All of them sit behind the auth middleware.
func (a *TokenAuth) totpRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/auth/totp/setup", func(w http.ResponseWriter, r *http.Request) {
		if !jsonPost(w, r) {
			return
		}
		t := a.totp
		if t == nil {
			writeError(w, http.StatusNotFound, "two-factor sign-in is not available on this server")
			return
		}
		t.mu.Lock()
		defer t.mu.Unlock()
		if t.f != nil {
			writeError(w, http.StatusConflict, "two-factor sign-in is already on: turn it off first")
			return
		}
		sec := make([]byte, 20)
		if _, err := rand.Read(sec); err != nil {
			writeError(w, http.StatusInternalServerError, "no randomness")
			return
		}
		t.pending, t.pendingExp = b32.EncodeToString(sec), a.now().Add(pendingTTL)
		label := totpIssuer + ":" + "owner@" + strings.Split(r.Host, ":")[0]
		uri := "otpauth://totp/" + url.PathEscape(label) + "?" + url.Values{
			"secret": {t.pending}, "issuer": {totpIssuer}, "algorithm": {"SHA1"}, "digits": {"6"}, "period": {"30"},
		}.Encode()
		writeJSON(w, http.StatusOK, map[string]any{"secret": t.pending, "otpauthUri": uri, "qrSvg": qrSVG(uri), "expiresInSeconds": int(pendingTTL / time.Second)})
	})
	mux.HandleFunc("/auth/totp/enable", func(w http.ResponseWriter, r *http.Request) {
		if !jsonPost(w, r) {
			return
		}
		t := a.totp
		if t == nil {
			writeError(w, http.StatusNotFound, "two-factor sign-in is not available on this server")
			return
		}
		code := normCode(readCode(r))
		t.mu.Lock()
		defer t.mu.Unlock()
		now := a.now()
		if t.pending == "" || now.After(t.pendingExp) {
			writeError(w, http.StatusConflict, "start the setup again")
			return
		}
		step := matchStep(t.pending, code, now)
		if step < 0 {
			writeError(w, http.StatusBadRequest, "wrong code: check the clock of the phone")
			return
		}
		codes := make([]string, recoveryCount)
		hashes := make([]string, recoveryCount)
		for i := range codes {
			codes[i] = randomRecovery()
			hashes[i] = hashRecovery(codes[i])
		}
		t.f = &totpFile{Secret: t.pending, Recovery: hashes, LastStep: step}
		t.pending = ""
		if err := t.saveLocked(); err != nil {
			t.f = nil
			writeError(w, http.StatusInternalServerError, "could not save the second factor")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"enabled": true, "recoveryCodes": codes})
	})
	mux.HandleFunc("/auth/totp/disable", func(w http.ResponseWriter, r *http.Request) {
		if !jsonPost(w, r) {
			return
		}
		t := a.totp
		if t == nil || !a.TOTPEnabled() {
			writeError(w, http.StatusConflict, "two-factor sign-in is off")
			return
		}
		if !t.check(readCode(r), a.now()) {
			writeError(w, http.StatusBadRequest, "wrong code")
			return
		}
		t.mu.Lock()
		t.f = nil
		err := t.saveLocked()
		t.mu.Unlock()
		if err != nil {
			writeError(w, http.StatusInternalServerError, "could not remove the second factor")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"enabled": false})
	})
}
