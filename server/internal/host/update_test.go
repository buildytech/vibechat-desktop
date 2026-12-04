package host

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
)

type fakeUpdate struct {
	st   UpdateStatus
	code int
	err  error
}

func (f *fakeUpdate) Request() (UpdateStatus, int, error) { return f.st, f.code, f.err }
func (f *fakeUpdate) Status() (UpdateStatus, error)       { return f.st, f.err }

func updateHost(t *testing.T, u Updater, bearer func(*http.Request) bool) *Host {
	t.Helper()
	return New(Options{Seam: pinnedSeam(t), Version: "0.2.18", Updater: u, Bearer: bearer})
}

func TestUpdateRoutes(t *testing.T) {
	bearer := func(r *http.Request) bool { return r.Header.Get("Authorization") == "Bearer tok" }
	upd := &fakeUpdate{st: UpdateStatus{State: "requested", Current: "0.2.18", At: "2026-12-04T12:00:00Z"}, code: 200}
	h := updateHost(t, upd, bearer)

	if rec := diagCall(h, "POST", "/host/update", "", nil); rec.Code != 401 {
		t.Fatalf("no bearer: %d %s", rec.Code, rec.Body)
	}
	rec := diagCall(h, "POST", "/host/update", "{}", map[string]string{"Authorization": "Bearer tok"})
	var st UpdateStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil || rec.Code != 200 || st.State != "requested" {
		t.Fatalf("start: %d %s", rec.Code, rec.Body)
	}
	if rec := diagCall(h, "POST", "/host/update?tag=v1", "{}", map[string]string{"Authorization": "Bearer tok"}); rec.Code != 400 {
		t.Fatalf("query: %d", rec.Code)
	}
	if rec := diagCall(h, "POST", "/host/update", `{"tag":"v1"}`, map[string]string{"Authorization": "Bearer tok"}); rec.Code != 400 {
		t.Fatalf("body: %d", rec.Code)
	}
	upd.st = UpdateStatus{State: "up_to_date", Current: "0.2.18", Latest: "v0.2.18", At: "t"}
	rec = diagCall(h, "GET", "/host/update/status", "", map[string]string{"Authorization": "Bearer tok"})
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"state":"up_to_date"`) {
		t.Fatalf("status: %d %s", rec.Code, rec.Body)
	}
	upd.code, upd.err, upd.st = 429, errors.New("wait"), UpdateStatus{State: "up_to_date", Error: "wait", At: "t"}
	if rec := diagCall(h, "POST", "/host/update", "", map[string]string{"Authorization": "Bearer tok"}); rec.Code != 429 {
		t.Fatalf("rate: %d %s", rec.Code, rec.Body)
	}
	if rec := diagCall(updateHost(t, nil, nil), "GET", "/host/update/status", "", nil); rec.Code != 501 {
		t.Fatalf("no updater: %d", rec.Code)
	}
}
