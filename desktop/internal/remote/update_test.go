package remote

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestUpdateNowFlow(t *testing.T) {
	r := newRig(t, 1)
	if conn := r.connect(testToken); conn.Problem != nil {
		t.Fatalf("connect: %+v", conn.Problem)
	}
	u := r.navigated()
	origin := u[:strings.Index(u, "/auth/")]
	c := browser(t)
	signIn(t, c, u, origin)
	base := origin + "/runtime/v1/desktop/update"

	code, out := getJSON(t, c, "GET", base, nil)
	if code != 200 || out["supported"] != true || out["state"] != "up_to_date" || out["command"] != UpdateCommand || out["serverVersion"] != "0.1.4" {
		t.Fatalf("status: %d %v", code, out)
	}
	code, out = postJSON(t, c, base, `{}`, nil)
	if code != 200 || out["state"] != "requested" || out["supported"] != true {
		t.Fatalf("start: %d %v", code, out)
	}
	if code, _ := postJSON(t, http.DefaultClient, base, `{}`, nil); code != 401 {
		t.Fatalf("no session: %d", code)
	}

	// Local mode (the start screen): 409, not connected.
	m, err := New(Options{DataDir: t.TempDir(), Creds: &MemCreds{}, Prefix: "/runtime/v1"})
	if err != nil {
		t.Fatal(err)
	}
	call := httpTestMiddleware(m)
	if code, body := call("POST", "/runtime/v1/desktop/update"); code != http.StatusConflict || !strings.Contains(body, "connect") {
		t.Fatalf("local: %d %s", code, body)
	}
}

func TestUpdateNowOldServer(t *testing.T) {
	// A server too old has no /host/update: the app shows the console command.
	r := newRig(t, 1)
	// Swap the fake for one without the update routes by pointing at a bare hello? Easier: call hostUpdate against 404
	// by shutting the route... newRig uses fakeServer which has the routes. Use a manager after connect and a
	// session method against a 404 URL by temporarily closing? Instead, hit a missing path through a stub session.
	if conn := r.connect(testToken); conn.Problem != nil {
		t.Fatalf("connect: %+v", conn.Problem)
	}
	r.m.mu.Lock()
	s := r.m.sess
	r.m.mu.Unlock()
	token, _ := r.m.o.Creds.Get(CredHostToken)
	u, code, err := s.hostUpdate(context.Background(), r.m.o.Prefix, strings.TrimSpace(token), http.MethodPost, "/host/update-missing")
	if err != nil || code != 404 || u.Supported || u.Command != UpdateCommand {
		t.Fatalf("old server: %+v %d %v", u, code, err)
	}
}

func TestUpdateJSONFields(t *testing.T) {
	raw, _ := json.Marshal(Update{Supported: true, Command: UpdateCommand, State: "idle"})
	if !strings.Contains(string(raw), `"supported":true`) || !strings.Contains(string(raw), `"command":`) {
		t.Fatalf("%s", raw)
	}
}
