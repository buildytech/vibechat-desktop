package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/buildytech/vibechat-desktop/internal/appid"
	"github.com/buildytech/vibechat-desktop/server/internal/host"
)

// update-request / update-status.json live in the data folder (writable by the service user). A systemd path unit
// starts the root vibechat-update.service when the request file appears (ADR 0007). No arguments are taken from it.
const (
	updateRequestName  = "update-request"
	updateStatusName   = "update-status.json"
	updateRequestBody  = "now\n"
	updateStuckAfter   = 20 * time.Minute
	updateTriggerGrace = 20 * time.Second
)

// updateMinInterval is how long to refuse a new request after the previous one (tests shorten it).
var updateMinInterval = 5 * time.Minute

func (p paths) updateRequestFile() string { return filepath.Join(p.data, updateRequestName) }
func (p paths) updateStatusFile() string  { return filepath.Join(p.data, updateStatusName) }

func loadUpdateStatus(path string) (host.UpdateStatus, error) {
	var st host.UpdateStatus
	raw, err := os.ReadFile(path)
	if err != nil {
		return st, err
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		return st, err
	}
	return st, nil
}

func writeUpdateStatus(path string, st host.UpdateStatus) error {
	if st.At == "" {
		st.At = time.Now().UTC().Format(time.RFC3339)
	}
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	// Truncate an existing file so a root updater keeps the service user's ownership when the request wrote it first.
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	_, err = f.Write(append(raw, '\n'))
	cerr := f.Close()
	if err != nil {
		return err
	}
	chownLikeDir(path, filepath.Dir(path))
	return cerr
}

func (u *updater) writeStatus(st host.UpdateStatus) {
	if u.statusPath == "" {
		return
	}
	if prev, err := loadUpdateStatus(u.statusPath); err == nil {
		if st.RequestedAt == 0 {
			st.RequestedAt = prev.RequestedAt
		}
		if st.StartedAt == 0 {
			st.StartedAt = prev.StartedAt
		}
		if st.Current == "" {
			st.Current = prev.Current
		}
	}
	if st.Current == "" {
		st.Current = u.current
	}
	_ = writeUpdateStatus(u.statusPath, st)
}

// serverUpdate is host.Updater: the service user writes the request file; root's updater (the path unit) does the rest.
type serverUpdate struct {
	p        paths
	current  string
	now      func() time.Time
	interval time.Duration
}

func newServerUpdate(p paths) *serverUpdate {
	return &serverUpdate{p: p, current: appid.Version, now: time.Now, interval: updateMinInterval}
}

func (u *serverUpdate) milli() int64 { return u.now().UnixMilli() }

func (u *serverUpdate) load() host.UpdateStatus {
	st, err := loadUpdateStatus(u.p.updateStatusFile())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return host.UpdateStatus{State: "failed", Current: u.current, Error: err.Error(), At: u.now().UTC().Format(time.RFC3339)}
	}
	return st
}

func (u *serverUpdate) Status() (host.UpdateStatus, error) {
	st := u.load()
	if st.At == "" && st.State == "" {
		st = host.UpdateStatus{State: "idle", Current: u.current, At: u.now().UTC().Format(time.RFC3339)}
		return st, nil
	}
	if st.State == "requested" && st.RequestedAt > 0 && u.now().Sub(time.UnixMilli(st.RequestedAt)) > updateTriggerGrace {
		if _, err := os.Stat(u.p.updateRequestFile()); err == nil {
			st.Error = "the update did not start; enable the trigger (sudo systemctl enable --now vibechat-update-now.path) or run sudo vibechat-server update"
		}
	}
	return st, nil
}

func (u *serverUpdate) Request() (host.UpdateStatus, int, error) {
	st := u.load()
	age := func(ms int64) time.Duration {
		if ms <= 0 {
			return 0
		}
		return u.now().Sub(time.UnixMilli(ms))
	}
	busy := st.State == "requested" || st.State == "running"
	if busy {
		start := st.StartedAt
		if start == 0 {
			start = st.RequestedAt
		}
		if age(start) < updateStuckAfter {
			if st.Error == "" {
				st.Error = "an update is already running"
			}
			st.At = u.now().UTC().Format(time.RFC3339)
			return st, 409, errors.New(st.Error)
		}
	}
	if st.State != "failed" && st.RequestedAt > 0 && age(st.RequestedAt) < u.interval {
		st.Error = fmt.Sprintf("wait a few minutes before asking again (last request was %s ago)", age(st.RequestedAt).Round(time.Second))
		st.At = u.now().UTC().Format(time.RFC3339)
		return st, 429, errors.New(st.Error)
	}
	next := host.UpdateStatus{State: "requested", Current: u.current, RequestedAt: u.milli()}
	if err := writeUpdateStatus(u.p.updateStatusFile(), next); err != nil {
		return next, 500, err
	}
	if err := os.WriteFile(u.p.updateRequestFile(), []byte(updateRequestBody), 0o600); err != nil {
		next.State, next.Error = "failed", err.Error()
		_ = writeUpdateStatus(u.p.updateStatusFile(), next)
		return next, 500, err
	}
	return next, 200, nil
}

// used by tests: the request file must only ever contain this marker (no client arguments).
func isUpdateRequest(raw []byte) bool {
	return strings.TrimSpace(string(raw)) == strings.TrimSpace(updateRequestBody)
}
