package remote

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newTestManager(t *testing.T, dir string, creds Creds, multi bool) *Manager {
	t.Helper()
	m, err := New(Options{DataDir: dir, Creds: creds, AppVersion: "0.2.44", AppProtocol: 1, MinServerProtocol: 1,
		Prefix: "/runtime/v1", SessionPath: "/auth/session", TicketParam: "ticket", MultiServerDefault: multi, Log: func(s string) { t.Log(s) }})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func readJSON(t *testing.T, path string, v any) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, v); err != nil {
		t.Fatal(err)
	}
}

// TestSingleStoreIsRemoteJSON: single-server mode writes remote.json byte for byte as before 0.2.44 (no id, no
// label, the same keys), and nothing else in the data folder.
func TestSingleStoreIsRemoteJSON(t *testing.T) {
	dir := t.TempDir()
	st, err := openSingle(dir)
	if err != nil {
		t.Fatal(err)
	}
	tgt := Target{ID: "0123456789abcdef", Label: "EU", Address: "srv.example:2222", User: "vibechat-tunnel", HostKey: "ssh-ed25519 AAAA", Active: true, ProxyPort: 41234}
	if err := st.Save(&tgt); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(filepath.Join(dir, remoteFileName))
	// What 0.2.43's saveTarget wrote for the same server.
	want, _ := json.MarshalIndent(struct {
		Address   string `json:"address"`
		User      string `json:"user"`
		HostKey   string `json:"hostKey,omitempty"`
		Active    bool   `json:"active"`
		ProxyPort int    `json:"proxyPort,omitempty"`
	}{tgt.Address, tgt.User, tgt.HostKey, tgt.Active, tgt.ProxyPort}, "", "  ")
	if !bytes.Equal(got, want) {
		t.Fatalf("remote.json\n%s\nwant\n%s", got, want)
	}
	if st.TokenName("anything") != CredHostToken || st.Multi() {
		t.Fatal("single store token item / mode")
	}
	if a := st.Active(); a == nil || a.ID != "" || a.Address != tgt.Address {
		t.Fatalf("active %+v", a)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("data folder: %v", entries)
	}
	if err := st.Remove(""); err != nil || st.Active() != nil {
		t.Fatal("remove")
	}
}

// TestMultiStore: entries by id, one active at a time, the selection, a reload, 0600, damaged entries skipped.
func TestMultiStore(t *testing.T) {
	dir := t.TempDir()
	ms, err := loadMulti(dir)
	if err != nil {
		t.Fatal(err)
	}
	a := Target{ID: newServerID(), Label: "A", Address: "a.example", User: "vibechat-tunnel", Active: true, ProxyPort: 40001}
	b := Target{ID: newServerID(), Label: "B", Address: "b.example", User: "vibechat-tunnel", ProxyPort: 40002}
	if a.ID == b.ID || !idRe.MatchString(a.ID) {
		t.Fatalf("ids %q %q", a.ID, b.ID)
	}
	if err := ms.Save(&Target{Address: "x"}); err == nil {
		t.Fatal("an entry without an id was saved")
	}
	for _, e := range []*Target{&a, &b} {
		if err := ms.Save(e); err != nil {
			t.Fatal(err)
		}
	}
	if err := ms.SetActive(b.ID); err != nil || ms.Active().ID != b.ID {
		t.Fatal("set active")
	}
	if err := ms.SetActive("ffffffffffffffff"); err == nil {
		t.Fatal("selected an unknown server")
	}
	b.Active = true
	_ = ms.Save(&b)
	if ms.Get(a.ID).Active || !ms.Get(b.ID).Active {
		t.Fatal("two active servers")
	}
	if ms.TokenName(a.ID) != "host-token:"+a.ID {
		t.Fatal(ms.TokenName(a.ID))
	}
	if st, _ := os.Stat(filepath.Join(dir, serversFileName)); os.PathSeparator == '/' && st.Mode().Perm() != 0o600 {
		t.Fatalf("servers.json mode %v", st.Mode())
	}
	// A hand-edited file: entries without a valid id or address are dropped, never used as keychain names.
	var doc serversDoc
	readJSON(t, filepath.Join(dir, serversFileName), &doc)
	doc.Servers = append(doc.Servers, Target{ID: "../../evil", Address: "e", User: "u"}, Target{ID: newServerID()})
	raw, _ := json.Marshal(doc)
	if err := os.WriteFile(filepath.Join(dir, serversFileName), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	re, err := loadMulti(dir)
	if err != nil {
		t.Fatal(err)
	}
	if l := re.List(); len(l) != 2 || l[0].Label != "A" || re.Active().ID != b.ID {
		t.Fatalf("reload %+v", l)
	}
	if err := re.Remove(b.ID); err != nil || re.Active() != nil || len(re.List()) != 1 {
		t.Fatal("remove the selected server")
	}
}

func seedSingle(t *testing.T, dir string, creds Creds) Target {
	t.Helper()
	tgt := Target{Address: "203.0.113.5", User: "vibechat-tunnel", HostKey: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOld", Active: true, ProxyPort: 41001}
	if err := saveTarget(filepath.Join(dir, remoteFileName), &tgt); err != nil {
		t.Fatal(err)
	}
	if err := creds.Set(CredHostToken, "tok-old"); err != nil {
		t.Fatal(err)
	}
	return tgt
}

// TestMigrationToMulti: the first start of 0.2.44 (multi by default) moves remote.json into servers.json and the token
// to host-token:<id>, then removes the old file and item; a second start changes nothing.
func TestMigrationToMulti(t *testing.T) {
	dir, creds := t.TempDir(), &MemCreds{}
	old := seedSingle(t, dir, creds)
	m := newTestManager(t, dir, creds, true)
	list := m.Servers()
	if !list.MultiServer || len(list.Servers) != 1 {
		t.Fatalf("servers %+v", list)
	}
	e := list.Servers[0]
	if e.Address != old.Address || e.User != old.User || !e.TokenSaved || !e.Current || e.HostKeyFingerprint != fingerprint(old.HostKey) {
		t.Fatalf("entry %+v", e)
	}
	if tok, _ := creds.Get("host-token:" + e.ID); tok != "tok-old" {
		t.Fatal("token not moved")
	}
	if _, err := creds.Get(CredHostToken); !errors.Is(err, ErrNoCred) {
		t.Fatal("old token item left")
	}
	if exists(filepath.Join(dir, remoteFileName)) {
		t.Fatal("remote.json left")
	}
	var doc serversDoc
	readJSON(t, filepath.Join(dir, serversFileName), &doc)
	if doc.Current != e.ID || !doc.Servers[0].Active || doc.Servers[0].ProxyPort != old.ProxyPort || doc.Servers[0].HostKey != old.HostKey {
		t.Fatalf("servers.json %+v", doc)
	}
	if c := m.Connection(); c.Target == nil || c.Target.ID != e.ID || !c.Target.TokenSaved {
		t.Fatalf("connection target %+v", c.Target)
	}
	before, _ := os.ReadFile(filepath.Join(dir, serversFileName))
	m2 := newTestManager(t, dir, creds, true)
	after, _ := os.ReadFile(filepath.Join(dir, serversFileName))
	if !bytes.Equal(before, after) || m2.Servers().Servers[0].ID != e.ID {
		t.Fatal("a second start changed servers.json")
	}
}

// TestMigrationCrashMidway: a crash after the new data was written (both files and both token items exist) or a locked
// keychain leaves a working setup, and the next start finishes the move with the same id and one entry.
func TestMigrationCrashMidway(t *testing.T) {
	dir, creds := t.TempDir(), &MemCreds{}
	seedSingle(t, dir, creds)
	ms, e, err := toMultiData(dir, creds) // the crash: no cleanup
	if err != nil || e == nil || len(ms.List()) != 1 {
		t.Fatalf("first half: %v %+v", err, e)
	}
	if !exists(filepath.Join(dir, remoteFileName)) {
		t.Fatal("remote.json removed before the move finished")
	}
	m := newTestManager(t, dir, creds, true)
	list := m.Servers().Servers
	if len(list) != 1 || list[0].ID != e.ID || !list[0].TokenSaved {
		t.Fatalf("after the crash: %+v", list)
	}
	if exists(filepath.Join(dir, remoteFileName)) {
		t.Fatal("remote.json left after the next start")
	}
	if _, err := creds.Get(CredHostToken); !errors.Is(err, ErrNoCred) {
		t.Fatal("old token item left")
	}

	// A locked keychain: servers.json gets the entry, remote.json and the old item stay, the next start finishes.
	dir2, creds2 := t.TempDir(), &MemCreds{}
	seedSingle(t, dir2, creds2)
	creds2.Fail = errors.New("keychain locked")
	m = newTestManager(t, dir2, creds2, true)
	if !exists(filepath.Join(dir2, remoteFileName)) {
		t.Fatal("remote.json removed although the token could not move")
	}
	creds2.Fail = nil
	if tok, _ := creds2.Get(CredHostToken); tok != "tok-old" {
		t.Fatal("old token lost")
	}
	m = newTestManager(t, dir2, creds2, true)
	list = m.Servers().Servers
	if len(list) != 1 || exists(filepath.Join(dir2, remoteFileName)) {
		t.Fatalf("after the keychain came back: %+v", list)
	}
	if tok, _ := creds2.Get("host-token:" + list[0].ID); tok != "tok-old" {
		t.Fatal("token not moved after the keychain came back")
	}
}

// TestToggleOff: refused with two servers (nothing changes, 409 on the route); with one server it goes back to
// remote.json and CredHostToken, the mode is saved and survives a start with the multi default.
func TestToggleOff(t *testing.T) {
	dir, creds := t.TempDir(), &MemCreds{}
	m := newTestManager(t, dir, creds, true)
	ms := m.store.(*multiStore)
	a := Target{ID: newServerID(), Label: "A", Address: "a.example", User: "vibechat-tunnel", HostKey: "ssh-ed25519 AAAA", ProxyPort: 40001}
	b := Target{ID: newServerID(), Label: "B", Address: "b.example", User: "vibechat-tunnel", ProxyPort: 40002}
	_ = ms.Save(&a)
	_ = ms.Save(&b)
	_ = creds.Set(ms.TokenName(a.ID), "tok-a")
	_ = creds.Set(ms.TokenName(b.ID), "tok-b")
	before, _ := os.ReadFile(filepath.Join(dir, serversFileName))
	if _, err := m.SetMultiServer(false); !errors.Is(err, ErrTooManyServers) {
		t.Fatalf("turning off with two servers: %v", err)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("PUT", "/runtime/v1/desktop/servers/mode", strings.NewReader(`{"multiServer":false}`))
	req.Header.Set("Content-Type", "application/json")
	m.Middleware(http.NotFoundHandler()).ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "forget all but one") {
		t.Fatalf("route: %d %s", rec.Code, rec.Body)
	}
	after, _ := os.ReadFile(filepath.Join(dir, serversFileName))
	if !bytes.Equal(before, after) || exists(filepath.Join(dir, remoteFileName)) || !m.MultiServer() {
		t.Fatal("a refused toggle changed something")
	}

	m.DisconnectServer(b.ID, true) // forget B (not the selected one)
	if _, err := creds.Get(ms.TokenName(b.ID)); !errors.Is(err, ErrNoCred) {
		t.Fatal("B's token left")
	}
	if tok, _ := creds.Get(ms.TokenName(a.ID)); tok != "tok-a" {
		t.Fatal("forgetting B touched A's token")
	}
	out, err := m.SetMultiServer(false)
	if err != nil || out.MultiServer || len(out.Servers) != 1 || out.Servers[0].ID != "" {
		t.Fatalf("off: %v %+v", err, out)
	}
	var tgt map[string]any
	readJSON(t, filepath.Join(dir, remoteFileName), &tgt)
	if _, has := tgt["id"]; has || tgt["address"] != "a.example" {
		t.Fatalf("remote.json %v", tgt)
	}
	if _, has := tgt["label"]; has {
		t.Fatal("label in remote.json")
	}
	if tok, _ := creds.Get(CredHostToken); tok != "tok-a" {
		t.Fatal("token not moved back")
	}
	if _, err := creds.Get(ms.TokenName(a.ID)); !errors.Is(err, ErrNoCred) {
		t.Fatal("id token item left")
	}
	if exists(filepath.Join(dir, serversFileName)) {
		t.Fatal("servers.json left")
	}
	m2 := newTestManager(t, dir, creds, true) // the app's default is multi; the saved mode wins
	if m2.MultiServer() || m2.Connection().Target == nil || !m2.Connection().Target.TokenSaved {
		t.Fatalf("after a restart: multi=%v %+v", m2.MultiServer(), m2.Connection().Target)
	}
	// And on again: the same server becomes the one entry.
	out, err = m2.SetMultiServer(true)
	if err != nil || !out.MultiServer || len(out.Servers) != 1 || !out.Servers[0].TokenSaved || out.Servers[0].Label != "a.example" {
		t.Fatalf("on again: %v %+v", err, out)
	}
}

// TestToggleOffCrashMidway: a crash after remote.json was written but before the mode was saved is finished by the
// next start in multi mode (the same entry, no duplicate); after the mode was saved, by the next start in single mode.
func TestToggleOffCrashMidway(t *testing.T) {
	dir, creds := t.TempDir(), &MemCreds{}
	m := newTestManager(t, dir, creds, true)
	ms := m.store.(*multiStore)
	a := Target{ID: newServerID(), Address: "a.example", User: "vibechat-tunnel"}
	_ = ms.Save(&a)
	_ = creds.Set(ms.TokenName(a.ID), "tok-a")
	if _, err := toSingleData(dir, creds, ms, false); err != nil { // crash before saveMode
		t.Fatal(err)
	}
	m = newTestManager(t, dir, creds, true)
	if l := m.Servers().Servers; len(l) != 1 || l[0].ID != a.ID || exists(filepath.Join(dir, remoteFileName)) {
		t.Fatalf("multi after the crash: %+v", l)
	}
	ms = m.store.(*multiStore)
	if _, err := toSingleData(dir, creds, ms, false); err != nil {
		t.Fatal(err)
	}
	if err := saveMode(dir, false); err != nil { // crash after saveMode, before cleanup
		t.Fatal(err)
	}
	m = newTestManager(t, dir, creds, true)
	if m.MultiServer() || exists(filepath.Join(dir, serversFileName)) {
		t.Fatal("single after the crash: servers.json left")
	}
	if tok, _ := creds.Get(CredHostToken); tok != "tok-a" {
		t.Fatal("token lost")
	}
}

// TestServersRoutesOnlyFromTheApp: the list and the toggle answer the app's own origin only; capabilities say so.
func TestServersRoutesOnlyFromTheApp(t *testing.T) {
	m := newTestManager(t, t.TempDir(), &MemCreds{}, true)
	h := m.Middleware(http.NotFoundHandler())
	do := func(method, path, origin, ctype, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if ctype != "" {
			req.Header.Set("Content-Type", ctype)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	if rec := do("GET", "/runtime/v1/desktop/servers", "", "", ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"multiServer":true`) {
		t.Fatalf("list: %d %s", rec.Code, rec.Body)
	}
	for _, o := range []string{"wails://wails", "http://wails.localhost"} {
		if rec := do("GET", "/runtime/v1/desktop/servers", o, "", ""); rec.Code != 200 {
			t.Fatalf("app origin %s: %d", o, rec.Code)
		}
	}
	for _, o := range []string{"http://127.0.0.1:41001", "http://abc.preview.localhost:18121", "null"} {
		if rec := do("GET", "/runtime/v1/desktop/servers", o, "", ""); rec.Code != 403 {
			t.Fatalf("foreign origin %s: %d", o, rec.Code)
		}
		if rec := do("PUT", "/runtime/v1/desktop/servers/mode", o, "application/json", `{"multiServer":false}`); rec.Code != 403 {
			t.Fatalf("toggle from %s: %d", o, rec.Code)
		}
		if rec := do("PUT", "/runtime/v1/desktop/connection", o, "application/json", `{"address":"x.example","user":"u","label":"X"}`); rec.Code != 403 {
			t.Fatalf("named connect from %s: %d", o, rec.Code)
		}
		if rec := do("DELETE", "/runtime/v1/desktop/connection?forget=1&id=0123456789abcdef", o, "", ""); rec.Code != 403 {
			t.Fatalf("forget by id from %s: %d", o, rec.Code)
		}
	}
	if rec := do("PUT", "/runtime/v1/desktop/servers/mode", "", "text/plain", `{"multiServer":false}`); rec.Code != 415 {
		t.Fatalf("toggle without JSON: %d", rec.Code)
	}
	var caps Capabilities
	rec := do("GET", "/runtime/v1/desktop/capabilities", "", "", "")
	if json.Unmarshal(rec.Body.Bytes(), &caps) != nil || !caps.MultiServer || !caps.ManageServers {
		t.Fatalf("capabilities %d %s", rec.Code, rec.Body)
	}
}

func TestCheckLabel(t *testing.T) {
	for _, ok := range []string{"EU stand", "IT Garage (RU)", "srv-2.example", "\u0418\u0422 \u0413\u0430\u0440\u0430\u0436"} {
		if err := checkLabel(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"", " lead", "trail ", "<script>", "a\nb", strings.Repeat("x", 65), "-dash"} {
		if checkLabel(bad) == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// TestSingleModeUnchanged: with the toggle off the app behaves as before 0.2.44: remote.json with the same keys, the
// token in CredHostToken, no servers.json or desktop.json written, no id or label accepted, and the proxy may still
// connect to the saved server again. (The rest of this package's tests run in single-server mode too.)
func TestSingleModeUnchanged(t *testing.T) {
	r := newRig(t, 1)
	if c := r.connect(testToken); c.Problem != nil || c.Target.ID != "" || c.Target.Label != "" {
		t.Fatalf("connect: %+v %+v", c.Problem, c.Target)
	}
	_ = r.navigated()
	var raw map[string]any
	readJSON(t, filepath.Join(r.data, remoteFileName), &raw)
	keys := []string{}
	for k := range raw {
		keys = append(keys, k)
	}
	if len(raw) != 5 || raw["address"] == nil || raw["user"] == nil || raw["hostKey"] == nil || raw["active"] != true || raw["proxyPort"] == nil {
		t.Fatalf("remote.json keys %v", keys)
	}
	if exists(filepath.Join(r.data, serversFileName)) || exists(filepath.Join(r.data, settingsFileName)) {
		t.Fatal("single-server mode wrote servers.json or desktop.json")
	}
	if tok, _ := r.creds.Get(CredHostToken); tok != testToken {
		t.Fatal("token item")
	}
	ctx := context.Background()
	if c := r.m.Connect(ctx, ConnectInput{Address: r.sshd.addr(), User: "vibechat-tunnel", Label: "X"}); c.Problem == nil || c.Problem.Code != ProblemBadInput {
		t.Fatalf("a label in single-server mode: %+v", c.Problem)
	}
	s := r.m.Servers()
	if s.MultiServer || len(s.Servers) != 1 || s.Servers[0].ID != "" {
		t.Fatalf("servers %+v", s)
	}
	if !r.m.proxyConnectAllowed(ConnectInput{Address: "other.example", User: "u"}) {
		t.Fatal("single-server mode: the proxy's connect is as before")
	}
}
