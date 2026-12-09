package remote

import (
	"context"
	"errors"
	mrand "math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// fakeHost is one test server: its sshd (own host key), its vibechat-server with its own host token, its preview
// gateway port.
type fakeHost struct {
	sshd    *testSSHD
	token   string
	preview int
}

func newFakeHost(t *testing.T, token string) *fakeHost {
	t.Helper()
	preview := quietPort(t)
	previewS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(token)) }))
	t.Cleanup(previewS.Close)
	api := fakeServerWithToken(t, token, 1, preview, false)
	sshd := startSSHD(t, "127.0.0.1:0", newHostKey(t), map[string]string{
		ServerAPI:                            strings.TrimPrefix(api.URL, "http://"),
		"127.0.0.1:" + strconv.Itoa(preview): strings.TrimPrefix(previewS.URL, "http://"),
	})
	return &fakeHost{sshd: sshd, token: token, preview: preview}
}

// quietPort is a free port below the ephemeral range (20000-29999): no later listen on port 0 (a test server, a window
// port) can be given it before the app forwards it, as a server's fixed preview port.
func quietPort(t *testing.T) int {
	t.Helper()
	for range 200 {
		p := 20000 + mrand.IntN(10000)
		ln, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(p))
		if err != nil {
			continue
		}
		_ = ln.Close()
		return p
	}
	t.Fatal("no free port in 20000-29999")
	return 0
}

func listening(port int) bool {
	c, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(port), 300*time.Millisecond)
	if err != nil {
		return false
	}
	_ = c.Close()
	return true
}

func originOf(t *testing.T, u string) string {
	t.Helper()
	i := strings.Index(u, "/auth/")
	if !strings.HasPrefix(u, "http://127.0.0.1:") || i < 0 {
		t.Fatalf("window URL %q", u)
	}
	return u[:i]
}

func portOf(origin string) int {
	p, _ := strconv.Atoi(origin[strings.LastIndex(origin, ":")+1:])
	return p
}

// TestSwitchServers: two servers in multi-server mode. Each keeps its own token item, host key pin and window port;
// switching tears the current session down (proxy and preview ports closed) before the next dial; forgetting one
// does not touch the other; a server's Studio cannot switch, add or forget servers through the proxy.
func TestSwitchServers(t *testing.T) {
	a, b := newFakeHost(t, "token-of-server-a-0123456789"), newFakeHost(t, "token-of-server-b-9876543210")
	creds := &MemCreds{}
	nav := make(chan string, 16)
	m, err := New(Options{DataDir: t.TempDir(), Creds: creds, AppVersion: "0.2.44", AppProtocol: 1, MinServerProtocol: 1,
		Prefix: "/runtime/v1", SessionPath: "/auth/session", TicketParam: "ticket", MultiServerDefault: true,
		Navigate: func(u string) { nav <- u }, Log: func(s string) { t.Log(s) }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	pub, _, _, _, _ := ssh.ParseAuthorizedKey([]byte(m.Connection().SSHPublicKey))
	a.sshd.authorize(pub)
	b.sshd.authorize(pub)
	next := func() string {
		select {
		case u := <-nav:
			return u
		case <-time.After(5 * time.Second):
			t.Fatal("the window was not navigated")
			return ""
		}
	}
	connect := func(in ConnectInput) Connection {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		return m.Connect(ctx, in)
	}

	// Add A, then B (new addresses with their tokens and names).
	ca := connect(ConnectInput{Address: a.sshd.addr(), User: "vibechat-tunnel", Token: a.token, Label: "Server A"})
	if ca.Problem != nil || ca.Mode != "remote" || ca.Target == nil || ca.Target.ID == "" || ca.Target.Label != "Server A" {
		t.Fatalf("connect A: %+v %+v", ca.Problem, ca.Target)
	}
	idA := ca.Target.ID
	originA := originOf(t, next())
	if !listening(a.preview) {
		t.Fatal("A's preview port is not forwarded")
	}
	c := browser(t)
	signIn(t, c, func() string {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		m.Open(ctx, "/")
		return next()
	}(), originA)

	// Through A's proxy (A's Studio): capabilities say it cannot manage servers; the list, the toggle, a new server,
	// a name and another id are refused.
	if code, body := getJSON(t, c, "GET", originA+"/runtime/v1/desktop/capabilities", nil); code != 200 || body["manageServers"] != false || body["multiServer"] != true {
		t.Fatalf("capabilities through the proxy: %d %v", code, body)
	}
	for _, p := range []string{"/runtime/v1/desktop/servers", "/runtime/v1/desktop/servers/mode"} {
		if code, _ := getJSON(t, c, "GET", originA+p, nil); code != 403 {
			t.Fatalf("%s through the proxy: %d", p, code)
		}
	}
	put := func(body string) int {
		req, _ := http.NewRequest("PUT", originA+"/runtime/v1/desktop/connection", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		res, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	if code := put(`{"address":"` + b.sshd.addr() + `","user":"vibechat-tunnel","token":"x"}`); code != 403 {
		t.Fatalf("a new server through the proxy: %d", code)
	}
	if code := put(`{"address":"` + a.sshd.addr() + `","user":"vibechat-tunnel","label":"renamed"}`); code != 403 {
		t.Fatalf("a name through the proxy: %d", code)
	}

	// The switch to B: the dial happens only after A's session is gone.
	var once sync.Once
	torn := make(chan bool, 1)
	m.dialHook = func() {
		once.Do(func() {
			m.mu.Lock()
			live := m.sess != nil
			m.mu.Unlock()
			torn <- !live && !listening(portOf(originA)) && !listening(a.preview)
		})
	}
	cb := connect(ConnectInput{Address: b.sshd.addr(), User: "vibechat-tunnel", Token: b.token, Label: "Server B"})
	if cb.Problem != nil || cb.Mode != "remote" || cb.Target.ID == idA {
		t.Fatalf("connect B: %+v %+v", cb.Problem, cb.Target)
	}
	if ok := <-torn; !ok {
		t.Fatal("A's session, window port or preview port was still up when B was dialled")
	}
	m.dialHook = nil
	idB := cb.Target.ID
	originB := originOf(t, next())
	if originB == originA {
		t.Fatal("A and B share a window origin")
	}
	if !listening(b.preview) || listening(a.preview) {
		t.Fatal("preview ports after the switch")
	}
	if code, _ := getJSON(t, c, "GET", originB+"/runtime/v1/desktop/connection", nil); code != 401 {
		t.Fatalf("A's session cookie works on B's origin: %d", code)
	}

	// Tokens: each in its own item.
	if tok, _ := creds.Get("host-token:" + idA); tok != a.token {
		t.Fatal("A's token item")
	}
	if tok, _ := creds.Get("host-token:" + idB); tok != b.token {
		t.Fatal("B's token item")
	}
	if _, err := creds.Get(CredHostToken); !errors.Is(err, ErrNoCred) {
		t.Fatal("the single-server item is used in multi-server mode")
	}
	list := m.Servers()
	if len(list.Servers) != 2 || list.Servers[0].Connected || !list.Servers[1].Connected || !list.Servers[1].Current {
		t.Fatalf("list %+v", list)
	}
	if m.store.Get(idA).Active || !m.store.Get(idB).Active {
		t.Fatal("more than one server resumed at start")
	}

	// Back to A by id, without a token: A's own token is used (B's would be refused by A), same window port.
	ca = connect(ConnectInput{ID: idA, Address: a.sshd.addr(), User: "vibechat-tunnel"})
	if ca.Problem != nil || ca.Target.ID != idA {
		t.Fatalf("switch back to A: %+v", ca.Problem)
	}
	if u := next(); originOf(t, u) != originA {
		t.Fatalf("A's window origin changed: %s, want %s", u, originA)
	}
	// Connect on the connected server again: a fresh ticket, no reconnect.
	m.dialHook = func() { t.Error("Connect on the live server dialled again") }
	if c2 := connect(ConnectInput{ID: idA, Address: a.sshd.addr(), User: "vibechat-tunnel"}); c2.Mode != "remote" {
		t.Fatalf("reopen: %+v", c2)
	}
	if u := next(); originOf(t, u) != originA {
		t.Fatalf("reopen URL %q", u)
	}
	m.dialHook = nil
	// An id with another server's address is refused.
	if c3 := connect(ConnectInput{ID: idB, Address: a.sshd.addr(), User: "vibechat-tunnel"}); c3.Problem == nil || c3.Problem.Code != ProblemBadInput {
		t.Fatalf("id/address mismatch: %+v", c3.Problem)
	}
	if ca = connect(ConnectInput{ID: idA, Address: a.sshd.addr(), User: "vibechat-tunnel", Token: a.token}); ca.Problem != nil {
		t.Fatal(ca.Problem)
	}
	_ = next()

	// Forget B while connected to A: A's session, entry and token stay.
	if c4 := m.DisconnectServer(idB, true); c4.Mode != "remote" || c4.Target.ID != idA {
		t.Fatalf("forget B: %+v", c4)
	}
	if _, err := creds.Get("host-token:" + idB); !errors.Is(err, ErrNoCred) {
		t.Fatal("B's token left after forget")
	}
	if tok, _ := creds.Get("host-token:" + idA); tok != a.token {
		t.Fatal("forgetting B touched A's token")
	}
	if !listening(portOf(originA)) || len(m.Servers().Servers) != 1 {
		t.Fatal("forgetting B touched A's session or entry")
	}

	// A's pin is A's own: an entry whose pin is another key is refused (host_key_changed), never re-pinned.
	m.Disconnect(false)
	_ = next()
	stored := m.store.Get(idA)
	stored.HostKey = marshalPin(b.sshd.hostKey.PublicKey())
	_ = m.store.Save(stored)
	if c5 := connect(ConnectInput{ID: idA, Address: a.sshd.addr(), User: "vibechat-tunnel"}); c5.Problem == nil || c5.Problem.Code != ProblemHostKeyChanged {
		t.Fatalf("changed host key: %+v", c5.Problem)
	}
	if m.store.Get(idA).HostKey != stored.HostKey {
		t.Fatal("the pin was replaced after a refused key")
	}
}

// TestMenuShowServers: File > Switch server closes the live session and shows the list; Add server the Add form.
func TestMenuShowServers(t *testing.T) {
	a := newFakeHost(t, "token-of-server-a-0123456789")
	nav := make(chan string, 8)
	m, err := New(Options{DataDir: t.TempDir(), Creds: &MemCreds{}, AppVersion: "0.2.44", AppProtocol: 1, MinServerProtocol: 1,
		Prefix: "/runtime/v1", SessionPath: "/auth/session", TicketParam: "ticket", MultiServerDefault: true,
		Navigate: func(u string) { nav <- u }, Log: func(s string) { t.Log(s) }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	pub, _, _, _, _ := ssh.ParseAuthorizedKey([]byte(m.Connection().SSHPublicKey))
	a.sshd.authorize(pub)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if c := m.Connect(ctx, ConnectInput{Address: a.sshd.addr(), User: "vibechat-tunnel", Token: a.token}); c.Problem != nil {
		t.Fatal(c.Problem)
	}
	<-nav
	m.ShowServers(false)
	if u := <-nav; u != "/?servers=list" {
		t.Fatalf("switch server: %q", u)
	}
	if c := m.Connection(); c.Mode != "local" || m.store.Active().Active {
		t.Fatalf("after Switch server: %+v", c)
	}
	m.ShowServers(true)
	if u := <-nav; u != "/?servers=add" {
		t.Fatalf("add server: %q", u)
	}
}
