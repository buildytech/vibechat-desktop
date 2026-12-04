package host

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

type fakeDiag struct{ fail bool }

func (f fakeDiag) Logs(_ context.Context, n int) (string, string, error) {
	if f.fail {
		return "", "", errors.New("journal gone")
	}
	return strings.Repeat("line\n", 2)[:9] + " n=" + itoaTest(n), "journal", nil
}
func (fakeDiag) Doctor(context.Context) (string, bool, error) { return "FAIL sandbox nope", false, nil }
func (fakeDiag) Report(context.Context) ([]byte, string, error) {
	return []byte("PK\x05\x06"), "vibechat-report-x.zip", nil
}

func itoaTest(n int) string { b, _ := json.Marshal(n); return string(b) }

func diagHost(t *testing.T, d Diagnostics, bearer func(*http.Request) bool, keyFile string) *Host {
	t.Helper()
	return New(Options{Seam: pinnedSeam(t), Version: "0.2.18", Diagnostics: d, Bearer: bearer, AdminKeyFile: keyFile})
}

func diagCall(h *Host, method, path, body string, hdr map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/runtime/v1"+path, strings.NewReader(body))
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestDiagnosticsRoutes(t *testing.T) {
	h := diagHost(t, fakeDiag{}, nil, "")
	rec := diagCall(h, "GET", "/host/diagnostics/logs?lines=99999", "", nil)
	var d HostDiagnostics
	if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil || rec.Code != 200 || d.Kind != "logs" || d.Source != "journal" || !strings.HasSuffix(d.Text, "n=2000") || d.At == "" {
		t.Fatalf("logs: %d %s", rec.Code, rec.Body)
	}
	rec = diagCall(h, "GET", "/host/diagnostics/doctor", "", nil)
	if !strings.Contains(rec.Body.String(), `"ok":false`) || !strings.Contains(rec.Body.String(), `"kind":"doctor"`) {
		t.Fatalf("doctor: %s", rec.Body)
	}
	rec = diagCall(h, "GET", "/host/diagnostics/report", "", nil)
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "application/zip" || !strings.Contains(rec.Header().Get("Content-Disposition"), "vibechat-report-x.zip") {
		t.Fatalf("report: %d %v", rec.Code, rec.Header())
	}
	if rec := diagCall(diagHost(t, fakeDiag{fail: true}, nil, ""), "GET", "/host/diagnostics/logs", "", nil); rec.Code != 500 || !strings.Contains(rec.Body.String(), "journal gone") {
		t.Fatalf("failing logs: %d %s", rec.Code, rec.Body)
	}
	if rec := diagCall(diagHost(t, nil, nil, ""), "GET", "/host/diagnostics/doctor", "", nil); rec.Code != 501 {
		t.Fatalf("no diagnostics: %d", rec.Code)
	}
}

func TestAdminKeyHandoff(t *testing.T) {
	file := filepath.Join(t.TempDir(), "admin-key.pub")
	bearer := func(r *http.Request) bool { return r.Header.Get("Authorization") == "Bearer tok" }
	h := diagHost(t, nil, bearer, file)
	pubRaw, _, _ := ed25519.GenerateKey(rand.Reader)
	pub, _ := ssh.NewPublicKey(pubRaw)
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub))) + " vibechat-admin"
	body, _ := json.Marshal(map[string]string{"publicKey": line})

	if rec := diagCall(h, "PUT", "/host/admin-key", string(body), nil); rec.Code != 401 {
		t.Fatalf("no bearer: %d", rec.Code)
	}
	rec := diagCall(h, "PUT", "/host/admin-key", string(body), map[string]string{"Authorization": "Bearer tok"})
	var out AdminKeyHandoff
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	sum := sha256.Sum256([]byte(line + "\n"))
	if rec.Code != 200 || out.Path != file || out.SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("handoff: %d %s", rec.Code, rec.Body)
	}
	if raw, _ := os.ReadFile(file); string(raw) != line+"\n" {
		t.Fatalf("file %q", raw)
	}
	for _, bad := range []string{
		"ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABAQC vibechat-admin",
		line + "\nPermitRootLogin yes",
		`command="sh" ` + line,
		"",
	} {
		b, _ := json.Marshal(map[string]string{"publicKey": bad})
		if rec := diagCall(h, "PUT", "/host/admin-key", string(b), map[string]string{"Authorization": "Bearer tok"}); rec.Code != 400 {
			t.Errorf("%q: %d", bad, rec.Code)
		}
	}
	if rec := diagCall(diagHost(t, nil, nil, ""), "PUT", "/host/admin-key", string(body), nil); rec.Code != 501 {
		t.Fatalf("no handoff: %d", rec.Code)
	}
}
