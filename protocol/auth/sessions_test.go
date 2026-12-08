package auth

import (
	"encoding/base32"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func loginReq(tok, code, remote, xff string) *http.Request {
	form := "token=" + tok
	if code != "" {
		form += "&code=" + code
	}
	r := httptest.NewRequest(http.MethodPost, "http://studio.example.com/auth/login", strings.NewReader(form))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.RemoteAddr = remote
	if xff != "" {
		r.Header.Set("X-Forwarded-For", xff)
	}
	return r
}

func TestClientIPTrustsForwardedForOnlyFromTheEdge(t *testing.T) {
	trusted, err := ParseTrustedProxies("127.0.0.1, 10.0.0.0/8")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct{ remote, xff, want string }{
		{"203.0.113.9:5000", "1.2.3.4", "203.0.113.9"},            // not from the edge: the header is ignored
		{"127.0.0.1:5000", "1.2.3.4", "1.2.3.4"},                  // from the edge
		{"127.0.0.1:5000", "6.6.6.6, 1.2.3.4", "1.2.3.4"},         // the client's own claim (left) is not believed
		{"127.0.0.1:5000", "1.2.3.4, 10.1.1.1", "1.2.3.4"},        // a trusted hop in between is skipped
		{"127.0.0.1:5000", "", "127.0.0.1"},                       // no header
		{"127.0.0.1:5000", "garbage", "127.0.0.1"},                // not an address
		{"[::ffff:127.0.0.1]:5000", "2001:db8::1", "2001:db8::1"}, // v4-mapped peer
	}
	for _, c := range cases {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = c.remote
		if c.xff != "" {
			r.Header.Set("X-Forwarded-For", c.xff)
		}
		if got := ClientIP(r, trusted); got != c.want {
			t.Errorf("%s / %q: %s, want %s", c.remote, c.xff, got, c.want)
		}
	}
	if _, err := ParseTrustedProxies("not-an-ip"); err == nil {
		t.Fatal("bad proxy list accepted")
	}
}

func TestLoginLimitIsPerClient(t *testing.T) {
	a := NewTokenAuth("secret-token")
	trusted, _ := ParseTrustedProxies("127.0.0.1")
	h := a.LoginHandlerOpts(LoginOptions{Hosts: []string{"studio.example.com"}, TrustedProxies: trusted})
	post := func(tok, xff string) int {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, loginReq(tok, "", "127.0.0.1:4000", xff))
		return w.Code
	}
	for i := 0; i < 5; i++ {
		post("wrong", "198.51.100.7")
	}
	if c := post("secret-token", "198.51.100.7"); c != http.StatusTooManyRequests {
		t.Fatalf("the noisy client is not limited: %d", c)
	}
	// a spoofed left-most entry does not buy a fresh budget
	if c := post("secret-token", "9.9.9.9, 198.51.100.7"); c != http.StatusTooManyRequests {
		t.Fatalf("spoofed X-Forwarded-For escaped the limit: %d", c)
	}
	if c := post("secret-token", "203.0.113.20"); c != http.StatusOK {
		t.Fatalf("another client is locked out by the noisy one: %d", c)
	}
	// Many noisy addresses (a small botnet) do not lock the owner out either.
	for n := 0; n < 10; n++ {
		for i := 0; i < 5; i++ {
			post("wrong", fmt.Sprintf("198.51.100.%d", 100+n))
		}
	}
	if c := post("secret-token", "203.0.113.21"); c != http.StatusOK {
		t.Fatalf("ten noisy clients locked the owner out: %d", c)
	}
}

func TestSessionCookieIsSecureBehindTLS(t *testing.T) {
	a := NewTokenAuth("tok")
	r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/runtime/v1/auth/ticket", nil)
	r.Header.Set("Authorization", "Bearer tok")
	tk, _, err := a.IssueTicket(r)
	if err != nil {
		t.Fatal(err)
	}
	get := httptest.NewRequest(http.MethodGet, "http://127.0.0.1"+SessionPath+"?ticket="+tk, nil)
	get.Header.Set("X-Forwarded-Proto", "https")
	w := httptest.NewRecorder()
	a.SessionHandler().ServeHTTP(w, get)
	cs := w.Result().Cookies()
	if len(cs) != 1 || !cs[0].Secure || !cs[0].HttpOnly || cs[0].SameSite != http.SameSiteStrictMode {
		t.Fatalf("cookie over https: %+v", cs)
	}
	tk2, _, _ := a.IssueTicket(r)
	w = httptest.NewRecorder()
	a.SessionHandler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "http://127.0.0.1"+SessionPath+"?ticket="+tk2, nil))
	if cs := w.Result().Cookies(); len(cs) != 1 || cs[0].Secure {
		t.Fatalf("plain loopback tunnel must keep a non-Secure cookie: %+v", cs)
	}
}

func sessionOf(t *testing.T, a *TokenAuth) *http.Cookie {
	t.Helper()
	return &http.Cookie{Name: SessionCookie, Value: a.openSession()}
}

func jsonCall(t *testing.T, h http.Handler, method, path string, c *http.Cookie, body string) (int, map[string]any) {
	t.Helper()
	r := httptest.NewRequest(method, "http://127.0.0.1"+path, strings.NewReader(body))
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	if c != nil {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

// guarded is the server's shape: logout public, the other session routes behind the middleware.
func guarded(a *TokenAuth) http.Handler {
	mux := http.NewServeMux()
	a.SessionRoutes(mux, true)
	return Middleware(a, "/runtime/v1", func(r *http.Request) bool { return r.URL.Path == LogoutPath }, mux)
}

func TestLogoutAndRevokeAll(t *testing.T) {
	a := NewTokenAuth("tok")
	h := guarded(a)
	s1, s2, s3 := sessionOf(t, a), sessionOf(t, a), sessionOf(t, a)
	if code, out := jsonCall(t, h, "POST", LogoutPath, s1, ""); code != 200 || out["next"] != LoginPath {
		t.Fatalf("logout: %d %v", code, out)
	}
	if code, _ := jsonCall(t, h, "GET", StatusPath, s1, ""); code != 401 {
		t.Fatalf("a logged-out session still works: %d", code)
	}
	if code, _ := jsonCall(t, h, "GET", StatusPath, s2, ""); code != 200 {
		t.Fatalf("logout ended another session: %d", code)
	}
	// a cross-site form cannot end sessions
	r := httptest.NewRequest("POST", "http://127.0.0.1"+SessionsPath+"/revoke-all", strings.NewReader("x=1"))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.AddCookie(s2)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code == 200 {
		t.Fatal("a form post revoked the sessions")
	}
	if code, _ := jsonCall(t, h, "POST", SessionsPath+"/revoke-all", nil, ""); code != 401 {
		t.Fatalf("revoke-all without a session: %d", code)
	}
	if code, out := jsonCall(t, h, "POST", SessionsPath+"/revoke-all", s2, ""); code != 200 || out["revoked"].(float64) != 2 {
		t.Fatalf("revoke-all: %d %v", code, out)
	}
	for _, c := range []*http.Cookie{s2, s3} {
		if code, _ := jsonCall(t, h, "GET", StatusPath, c, ""); code != 401 {
			t.Fatalf("a session survived revoke-all: %d", code)
		}
	}
}

func TestTOTPSecondFactor(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "totp.json")
	a := NewTokenAuth("tok")
	clock := time.Unix(1_800_000_000, 0)
	a.now = func() time.Time { return clock }
	if err := a.UseTOTPFile(path); err != nil {
		t.Fatal(err)
	}
	h := guarded(a)
	s := sessionOf(t, a)
	if code, out := jsonCall(t, h, "GET", StatusPath, s, ""); code != 200 || out["totp"].(map[string]any)["enabled"] != false {
		t.Fatalf("status: %v", out)
	}
	code, setup := jsonCall(t, h, "POST", "/auth/totp/setup", s, "")
	if code != 200 || !strings.HasPrefix(setup["otpauthUri"].(string), "otpauth://totp/") || !strings.HasPrefix(setup["qrSvg"].(string), "<svg") {
		t.Fatalf("setup: %d %v", code, setup)
	}
	secret, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(setup["secret"].(string))
	if err != nil {
		t.Fatal(err)
	}
	if code, _ := jsonCall(t, h, "POST", "/auth/totp/enable", s, `{"code":"000000"}`); code != 400 && totpCode(secret, clock.Unix()/30) != "000000" {
		t.Fatalf("a wrong code enabled it: %d", code)
	}
	code, en := jsonCall(t, h, "POST", "/auth/totp/enable", s, `{"code":"`+totpCode(secret, clock.Unix()/30)+`"}`)
	if code != 200 {
		t.Fatalf("enable: %d %v", code, en)
	}
	recovery := en["recoveryCodes"].([]any)
	if len(recovery) != recoveryCount {
		t.Fatalf("recovery codes: %v", recovery)
	}
	raw, _ := os.ReadFile(path)
	if st, _ := os.Stat(path); runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 {
		t.Fatalf("totp.json mode %v", st.Mode())
	}
	for _, rc := range recovery {
		if strings.Contains(string(raw), rc.(string)) {
			t.Fatal("a recovery code is stored in plain text")
		}
	}

	login := a.LoginHandler(nil)
	try := func(code string) int {
		w := httptest.NewRecorder()
		login.ServeHTTP(w, loginReq("tok", code, "192.0.2.1:1", ""))
		return w.Code
	}
	page := httptest.NewRecorder()
	login.ServeHTTP(page, httptest.NewRequest("GET", "http://127.0.0.1/auth/login", nil))
	if !strings.Contains(page.Body.String(), `name="code"`) {
		t.Fatal("the sign-in form does not ask for the code")
	}
	if c := try(""); c != 401 {
		t.Fatalf("token alone signed in: %d", c)
	}
	clock = clock.Add(60 * time.Second)
	now := totpCode(secret, clock.Unix()/30)
	if c := try(now); c != 200 {
		t.Fatalf("token + code: %d", c)
	}
	if c := try(now); c != 401 {
		t.Fatalf("a code was accepted twice: %d", c)
	}
	if c := try(recovery[0].(string)); c != 200 {
		t.Fatalf("recovery code: %d", c)
	}
	if c := try(recovery[0].(string)); c != 401 {
		t.Fatalf("a recovery code was accepted twice: %d", c)
	}
	// a restart keeps the factor
	b := NewTokenAuth("tok")
	if err := b.UseTOTPFile(path); err != nil || !b.TOTPEnabled() {
		t.Fatalf("reload: %v", err)
	}
	if code, _ := jsonCall(t, h, "POST", "/auth/totp/disable", s, `{"code":"`+recovery[1].(string)+`"}`); code != 200 {
		t.Fatalf("disable: %d", code)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) || a.TOTPEnabled() {
		t.Fatal("still on after disable")
	}
}

func TestTOTPMatchesRFC6238(t *testing.T) {
	secret := []byte("12345678901234567890")
	for _, c := range []struct {
		t    int64
		want string
	}{{59, "287082"}, {1111111109, "081804"}, {1234567890, "005924"}, {2000000000, "279037"}} {
		if got := totpCode(secret, c.t/30); got != c.want {
			t.Errorf("T=%d: %s, want %s", c.t, got, c.want)
		}
	}
}
