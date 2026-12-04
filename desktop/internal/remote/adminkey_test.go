package remote

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

// TestAdminVault: the private key is age-encrypted on disk (0600, no PEM in the clear), its age identity is in the
// keychain (not the tunnel key's item), ensure keeps an existing key, and without the identity nothing opens.
func TestAdminVault(t *testing.T) {
	creds := &MemCreds{}
	v := adminVault{dir: filepath.Join(t.TempDir(), "admin-keys"), creds: creds}
	m, err := v.ensure("203.0.113.5", AdminSourceWizard)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(m.PublicKey, "ssh-ed25519 ") || !strings.HasSuffix(m.PublicKey, " vibechat-admin") || m.Source != AdminSourceWizard {
		t.Fatalf("meta %+v", m)
	}
	kf, mf := v.paths("203.0.113.5")
	for _, f := range []string{kf, mf} {
		st, err := os.Stat(f)
		if err != nil {
			t.Fatal(err)
		}
		if runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 {
			t.Errorf("%s is %v", f, st.Mode().Perm())
		}
	}
	sealed, _ := os.ReadFile(kf)
	if !strings.HasPrefix(string(sealed), "age-encryption.org/v1") || strings.Contains(string(sealed), "PRIVATE KEY") {
		t.Fatalf("the key file is not sealed: %.40q", sealed)
	}
	if id, err := creds.Get(CredAdminVault); err != nil || !strings.HasPrefix(id, "AGE-SECRET-KEY-1") {
		t.Fatalf("vault identity: %v", err)
	}
	if _, err := creds.Get(CredSSHKey); err == nil {
		t.Fatal("the vault touched the tunnel key's item")
	}
	s, err := v.signer("203.0.113.5")
	if err != nil || adminLine(s.PublicKey()) != m.PublicKey {
		t.Fatalf("signer: %v", err)
	}
	again, err := v.ensure("203.0.113.5", AdminSourceAdded)
	if err != nil || again.PublicKey != m.PublicKey || again.Source != AdminSourceWizard {
		t.Fatalf("ensure replaced the key: %+v %v", again, err)
	}
	other, _ := v.ensure("[2001:db8::1]:2222", AdminSourceAdded)
	if other.PublicKey == m.PublicKey {
		t.Fatal("two servers share a key")
	}
	_ = creds.Delete(CredAdminVault)
	if _, err := v.privatePEM("203.0.113.5"); err == nil || !strings.Contains(err.Error(), "keychain") {
		t.Fatalf("opened without the identity: %v", err)
	}
	if again, err := v.ensure("203.0.113.5", AdminSourceAdded); err != nil || again.PublicKey != m.PublicKey {
		t.Fatalf("a missing identity replaced the key: %v", err)
	}
	if got := serverFileName("[2001:DB8::1]:2222"); got != "_2001_db8__1__2222" {
		t.Errorf("file name %q", got)
	}
}

// TestAdminKeyFlow: an older server through the window: make a key (handed to the server with the Bearer token, the
// console line checks the app's own sha256), check it as root, export it after the OS says yes; on the start screen
// the state and the export still work and the report says "connect first".
func TestAdminKeyFlow(t *testing.T) {
	r := newRig(t, 1)
	dir := t.TempDir()
	var confirmed []string
	answer := true
	r.m.o.Confirm = func(title, message, ok string) (bool, error) {
		confirmed = append(confirmed, message)
		return answer, nil
	}
	choose := filepath.Join(dir, "root-key")
	r.m.o.SaveAs = func(name string) (string, error) {
		if !strings.HasPrefix(name, "vibechat-admin-") && !strings.HasSuffix(name, ".zip") {
			t.Errorf("save as %q", name)
		}
		return choose, nil
	}
	if conn := r.connect(testToken); conn.Problem != nil {
		t.Fatalf("connect: %+v", conn.Problem)
	}
	u := r.navigated()
	origin := u[:strings.Index(u, "/auth/")]
	c := browser(t)
	signIn(t, c, u, origin)
	base := origin + "/runtime/v1/desktop/admin-key"

	if code, out := getJSON(t, c, "GET", base, nil); code != 200 || out["state"] != "none" {
		t.Fatalf("state: %d %v", code, out)
	}
	if code, _ := postJSON(t, c, base+"/export", `{}`, nil); code != http.StatusConflict {
		t.Fatalf("export without a key: %d", code)
	}
	code, out := postJSON(t, c, base, `{}`, nil)
	if code != 200 || out["state"] != "added" || out["source"] != "added" {
		t.Fatalf("create: %d %v", code, out)
	}
	line := out["publicKey"].(string)
	cmd, _ := out["consoleCommand"].(string)
	if want := handoffSHA256(line)[:consoleSHAPrefix]; !strings.Contains(cmd, "grep -q ^"+want) ||
		!strings.Contains(cmd, "incus exec vibechat-owner -- cat /var/lib/vibechat/admin-key.pub") || !strings.Contains(cmd, ".ssh/authorized_keys") {
		t.Fatalf("console command %q", cmd)
	}
	// Root has not taken the key yet.
	r.sshd.exec = func(string, []byte) (string, string, uint32) { return "", "", 0 }
	if _, out := postJSON(t, c, base+"/check", `{}`, nil); out["state"] != "added" || out["problem"] == nil {
		t.Fatalf("check before install: %v", out)
	}
	pub, _, _, _, _ := ssh.ParseAuthorizedKey([]byte(line))
	r.sshd.authorize(pub)
	if code, out := postJSON(t, c, base+"/check", `{}`, nil); code != 200 || out["state"] != "ready" || out["checkedAt"] == nil || out["consoleCommand"] != nil {
		t.Fatalf("check: %d %v", code, out)
	}

	answer = false
	if code, out := postJSON(t, c, base+"/export", `{}`, nil); code != 200 || out["saved"] != false {
		t.Fatalf("declined export: %d %v", code, out)
	}
	if _, err := os.Stat(choose); err == nil {
		t.Fatal("a declined export wrote the key")
	}
	answer = true
	code, out = postJSON(t, c, base+"/export", `{}`, nil)
	if code != 200 || out["saved"] != true || out["file"] != choose || !strings.Contains(out["sshCommand"].(string), `ssh -i "`+choose+`" -p `) {
		t.Fatalf("export: %d %v", code, out)
	}
	raw, _ := os.ReadFile(choose)
	s, err := ssh.ParsePrivateKey(raw)
	if err != nil || adminLine(s.PublicKey()) != line {
		t.Fatalf("exported key: %v", err)
	}
	if st, _ := os.Stat(choose); runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 {
		t.Errorf("exported key is %v", st.Mode().Perm())
	}
	if len(confirmed) != 2 || !strings.Contains(confirmed[0], "as root") {
		t.Fatalf("confirmations %q", confirmed)
	}
	if code, _ := postJSON(t, http.DefaultClient, base+"/export", `{}`, nil); code != 401 {
		t.Fatalf("export without a session: %d", code)
	}
	if code, _ := postJSON(t, c, base+"/export", `{}`, map[string]string{"Origin": "http://evil.example"}); code != 403 {
		t.Fatalf("export from another origin: %d", code)
	}

	// The report through the tunnel.
	choose = filepath.Join(dir, "report.zip")
	if code, out := postJSON(t, c, origin+"/runtime/v1/desktop/report", `{}`, nil); code != 200 || out["saved"] != true {
		t.Fatalf("report: %d %v", code, out)
	}

	// The start screen (not connected): the key's state and export are the app's; the report needs the server.
	r.m.Disconnect(false)
	local := httpTestMiddleware(r.m)
	if code, body := local("GET", "/runtime/v1/desktop/admin-key"); code != 200 || !strings.Contains(body, `"state":"ready"`) {
		t.Fatalf("local state: %d %s", code, body)
	}
	if code, _ := local("POST", "/runtime/v1/desktop/admin-key"); code != http.StatusConflict {
		t.Fatalf("local create: %d", code)
	}
	if code, _ := local("POST", "/runtime/v1/desktop/report"); code != http.StatusConflict {
		t.Fatalf("local report: %d", code)
	}
}

func TestAdminSSHCommand(t *testing.T) {
	for addr, want := range map[string]string{
		"203.0.113.5":        `ssh -i "/k" root@203.0.113.5`,
		"203.0.113.5:22":     `ssh -i "/k" root@203.0.113.5`,
		"h.example:2222":     `ssh -i "/k" -p 2222 root@h.example`,
		"[2001:db8::1]:2200": `ssh -i "/k" -p 2200 root@2001:db8::1`,
	} {
		if got := adminSSHCommand(addr, "/k"); got != want {
			t.Errorf("%s: %s", addr, got)
		}
	}
	if got := consoleCommand("vibechat-owner", "/var/lib/vibechat/admin-key.pub", strings.Repeat("ab", 32)); got !=
		"cd /root; incus exec vibechat-owner -- cat /var/lib/vibechat/admin-key.pub >k; sha256sum k | grep -q ^abababababababab && mkdir -p .ssh && cat k >>.ssh/authorized_keys && echo OK; rm -f k" {
		t.Errorf("console %q", got)
	}
}

// httpTestMiddleware calls the app's own origin (Middleware) and answers the status and body.
func httpTestMiddleware(m *Manager) func(method, path string) (int, string) {
	h := m.Middleware(http.NotFoundHandler())
	return func(method, path string) (int, string) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader("{}")))
		return rec.Code, rec.Body.String()
	}
}
