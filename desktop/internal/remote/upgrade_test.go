package remote

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func TestConnectDetectsLegacyVibechatServer(t *testing.T) {
	legacy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/host/hello":
			w.WriteHeader(http.StatusUnauthorized)
		case "/runtime/v1/host/hello":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"protocol":1,"serverVersion":"0.2.47"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer legacy.Close()

	d := startSSHD(t, "127.0.0.1:0", newHostKey(t), map[string]string{ServerAPI: strings.TrimPrefix(legacy.URL, "http://")})
	m, err := New(Options{
		DataDir: t.TempDir(), Creds: &MemCreds{},
		AppVersion: "0.3.1", AppProtocol: 1, MinServerProtocol: 1,
		Prefix: APIPrefix, SessionPath: SessionPath, TicketParam: TicketParam,
	})
	if err != nil {
		t.Fatal(err)
	}
	pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(m.Connection().SSHPublicKey))
	if err != nil {
		t.Fatal(err)
	}
	d.authorize(pub)

	conn := m.Connect(context.Background(), ConnectInput{Address: d.addr(), User: "vibechat-tunnel", Token: "tok123"})
	if conn.Problem == nil {
		t.Fatal("expected problem when connecting to legacy vibechat-server")
	}
	if conn.Problem.Code != ProblemServerOld {
		t.Fatalf("problem code = %q, want %q (msg: %s)", conn.Problem.Code, ProblemServerOld, conn.Problem.Message)
	}
	if !strings.Contains(conn.Problem.Message, "legacy vibechat-server") {
		t.Fatalf("problem message = %q, expected mention of legacy vibechat-server", conn.Problem.Message)
	}
}

func TestConnectDetectsIncompatibleServer(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer other.Close()

	d := startSSHD(t, "127.0.0.1:0", newHostKey(t), map[string]string{ServerAPI: strings.TrimPrefix(other.URL, "http://")})
	m, err := New(Options{
		DataDir: t.TempDir(), Creds: &MemCreds{},
		AppVersion: "0.3.1", AppProtocol: 1, MinServerProtocol: 1,
		Prefix: APIPrefix, SessionPath: SessionPath, TicketParam: TicketParam,
	})
	if err != nil {
		t.Fatal(err)
	}
	pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(m.Connection().SSHPublicKey))
	if err != nil {
		t.Fatal(err)
	}
	d.authorize(pub)

	conn := m.Connect(context.Background(), ConnectInput{Address: d.addr(), User: "vibechat-tunnel", Token: "tok123"})
	if conn.Problem == nil {
		t.Fatal("expected problem")
	}
	if conn.Problem.Code != ProblemServerOld {
		t.Fatalf("problem code = %q, want %q", conn.Problem.Code, ProblemServerOld)
	}
	if !strings.Contains(conn.Problem.Message, "incompatible server") {
		t.Fatalf("problem message = %q, expected mention of incompatible server", conn.Problem.Message)
	}
}

func TestUpgradeHTTPAndEndToEndOverSSH(t *testing.T) {
	upgraded := false
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/host/hello":
			if !upgraded {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"protocol":1,"serverVersion":"0.1.1","minClientProtocol":1,"instanceId":"inst_1"}`))
		case "/v1/auth/ticket":
			if r.Header.Get("Authorization") != "Bearer fsec_upgraded" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ticket":"tkt_ok"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer apiSrv.Close()

	d := startSSHD(t, "127.0.0.1:0", newHostKey(t), map[string]string{ServerAPI: strings.TrimPrefix(apiSrv.URL, "http://")})
	d.password = "rootpass"
	d.exec = func(cmd string, _ []byte) (string, string, uint32) {
		if strings.Contains(cmd, "# vibechat-step:server:upgrade") {
			upgraded = true
			return "", "", 0
		}
		if strings.Contains(cmd, "# vibechat-step:token:upgrade-check") {
			return "", "", 3
		}
		if strings.Contains(cmd, "# vibechat-step:token:upgrade-apply") {
			return "id=tok_1 label=desktop scopes=*\ntoken=fsec_upgraded\n", "", 0
		}
		return "", "", 0
	}

	m, err := New(Options{
		DataDir: t.TempDir(), Creds: &MemCreds{},
		AppVersion: "0.3.1", AppProtocol: 1, MinServerProtocol: 1,
		Prefix: APIPrefix, SessionPath: SessionPath, TicketParam: TicketParam,
		Provision: ProvisionOptions{
			DebURL:  "https://example.test/factory-server-linux-amd64.deb",
			SumsURL: "https://example.test/SHA256SUMS",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(m.Connection().SSHPublicKey))
	if err != nil {
		t.Fatal(err)
	}
	d.authorize(pub)

	h := m.Middleware(http.NotFoundHandler())
	// GET /v1/desktop/upgrade -> idle
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, m.UpgradePath(), nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET upgrade status = %d", rec.Code)
	}
	var u Upgrade
	if err := json.NewDecoder(rec.Body).Decode(&u); err != nil || u.State != "idle" || len(u.Steps) != 4 {
		t.Fatalf("unexpected idle upgrade: %+v err=%v", u, err)
	}

	// POST /v1/desktop/upgrade -> starts and finishes
	body, _ := json.Marshal(UpgradeInput{Address: d.addr(), Password: "rootpass"})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, m.UpgradePath(), bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST upgrade status = %d: %s", rec.Code, rec.Body.String())
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		u = m.Upgrade()
		if u.State == "done" || u.State == "failed" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if u.State != "done" {
		t.Fatalf("upgrade state = %q, problem = %+v", u.State, u.Problem)
	}
	if u.ServerVersion != "0.1.1" {
		t.Fatalf("serverVersion = %q, want 0.1.1", u.ServerVersion)
	}
}
