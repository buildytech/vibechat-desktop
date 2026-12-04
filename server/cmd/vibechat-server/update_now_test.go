package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestUpdateNowRequest(t *testing.T) {
	p := paths{data: t.TempDir()}
	u := newServerUpdate(p)
	u.current = "0.2.18"
	u.interval = time.Hour
	frozen := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	u.now = func() time.Time { return frozen }

	st, code, err := u.Request()
	if err != nil || code != 200 || st.State != "requested" || st.Current != "0.2.18" {
		t.Fatalf("request: %+v %d %v", st, code, err)
	}
	raw, err := os.ReadFile(p.updateRequestFile())
	if err != nil || !isUpdateRequest(raw) {
		t.Fatalf("request file %q %v", raw, err)
	}
	st2, code, err := u.Request()
	if code != 409 || err == nil || st2.State != "requested" {
		t.Fatalf("busy: %+v %d %v", st2, code, err)
	}

	// After a finished update, a second request too soon is 429; after the interval it is accepted.
	done := st
	done.State, done.FinishedAt = "up_to_date", frozen.UnixMilli()
	if err := writeUpdateStatus(p.updateStatusFile(), done); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(p.updateRequestFile())
	st3, code, err := u.Request()
	if code != 429 || err == nil {
		t.Fatalf("rate: %+v %d %v", st3, code, err)
	}
	u.now = func() time.Time { return frozen.Add(time.Hour + time.Second) }
	st4, code, err := u.Request()
	if err != nil || code != 200 || st4.State != "requested" {
		t.Fatalf("after interval: %+v %d %v", st4, code, err)
	}

	idle, err := newServerUpdate(paths{data: t.TempDir()}).Status()
	if err != nil || idle.State != "idle" {
		t.Fatalf("idle: %+v %v", idle, err)
	}
}

func TestUpdaterWritesStatus(t *testing.T) {
	deb := []byte("!<arch>\nfake deb")
	sum := sha256.Sum256(deb)
	srv := fakeGitHub(t, "v0.2.18", deb, hex.EncodeToString(sum[:]))
	file := filepath.Join(t.TempDir(), "update-status.json")
	var got []byte
	u := &updater{api: srv.URL, download: srv.URL, repo: "o/r", client: srv.Client(), current: "0.2.18", out: io.Discard,
		statusPath: file, install: func(string) error { t.Fatal("installed"); return nil }}
	if err := u.run(context.Background(), false); err != errUpToDate {
		t.Fatalf("run: %v", err)
	}
	st, err := loadUpdateStatus(file)
	if err != nil || st.State != "up_to_date" || st.Current != "0.2.18" || !strings.Contains(st.Latest, "0.2.18") || st.FinishedAt == 0 {
		t.Fatalf("status: %+v %v", st, err)
	}
	_ = got
}

func TestUpdateNowUnitInThePackage(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	unit := filepath.Join(root, "build", "linux", "server", "vibechat-update-now.path")
	raw, err := os.ReadFile(unit)
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	if !strings.Contains(s, "PathExists=/var/lib/vibechat/update-request") || !strings.Contains(s, "Unit=vibechat-update.service") {
		t.Fatalf("path unit:\n%s", s)
	}
	svc, _ := os.ReadFile(filepath.Join(root, "build", "linux", "server", "vibechat-update.service"))
	if !strings.Contains(string(svc), "ExecStartPre=-/bin/rm -f /var/lib/vibechat/update-request") || !strings.Contains(string(svc), "ExecStart=/usr/bin/vibechat-server update") {
		t.Fatalf("update service:\n%s", svc)
	}
	post, _ := os.ReadFile(filepath.Join(root, "build", "linux", "server", "postinstall.sh"))
	if !strings.Contains(string(post), "vibechat-update-now.path") || !strings.Contains(string(post), "ensure-rust") {
		t.Fatalf("postinstall:\n%s", post)
	}
}
