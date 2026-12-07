package store

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

// The projects' managed-mode state (ADR 0017) lives in managed.json beside state.json, by project id. It never holds
// a database URL: the host keeps those in its secrets folder. A project without an entry is on SQLite (ManagedOff).

// Managed-mode states.
const (
	ManagedOff       = "off"
	ManagedSwitching = "switching"
	ManagedOn        = "on"
	ManagedFailed    = "failed"
)

// ManagedTable is one table's row count in the switch report.
type ManagedTable struct {
	Name string `json:"name"`
	Rows int64  `json:"rows"`
}

// Managed is one project's managed-mode record.
type Managed struct {
	State  string `json:"state"`
	Locale string `json:"locale,omitempty"`
	// Step is where a switch is (backup, provision, migrate, copy, verify, cutover) or where it failed.
	Step string `json:"step,omitempty"`
	// Error is the last failure (redacted), shown until the next switch.
	Error string `json:"error,omitempty"`
	// BackupID names the pre-switch SQLite backup (.vibechat/backups/<id>), the rollback source.
	BackupID string `json:"backupId,omitempty"`
	// Database is the database and role name (p_<id>), never its URL.
	Database   string         `json:"database,omitempty"`
	Tables     []ManagedTable `json:"tables,omitempty"`
	Rows       int64          `json:"rows,omitempty"`
	StartedAt  string         `json:"startedAt,omitempty"`
	SwitchedAt string         `json:"switchedAt,omitempty"`
	UpdatedAt  string         `json:"updatedAt,omitempty"`
	// Stopped is the owner's intent to keep the site down (Studio's Stop): a managed site that is on and not
	// stopped comes back by itself after a server restart or update, and on the first request that reaches it.
	Stopped bool `json:"stopped,omitempty"`
}

func (s *Store) managedFile() string { return filepath.Join(s.dir, "managed.json") }

func (s *Store) loadManaged() (map[string]Managed, error) {
	out := map[string]Managed{}
	raw, err := os.ReadFile(s.managedFile())
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Store) saveManaged(m map[string]Managed) error {
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.managedFile() + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.managedFile())
}

// Managed answers the project's record (State ManagedOff when it has none or the file cannot be read).
func (s *Store) Managed(projectID string) Managed {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, err := s.loadManaged()
	if err != nil {
		return Managed{State: ManagedOff}
	}
	rec, ok := m[projectID]
	if !ok || rec.State == "" {
		return Managed{State: ManagedOff}
	}
	return rec
}

// ManagedAll answers every project's record that is not off.
func (s *Store) ManagedAll() map[string]Managed {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, err := s.loadManaged()
	if err != nil {
		return map[string]Managed{}
	}
	return m
}

// PutManaged stores the project's record (ManagedOff without an error removes it).
func (s *Store) PutManaged(projectID string, rec Managed) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.projectLocked(projectID); !ok {
		return ErrNotFound
	}
	m, err := s.loadManaged()
	if err != nil {
		return err
	}
	rec.UpdatedAt = Now()
	if rec.State == ManagedOff && rec.Error == "" {
		delete(m, projectID)
	} else {
		m[projectID] = rec
	}
	return s.saveManaged(m)
}

// SetManagedStopped records whether the owner stopped a managed site (no record, no change).
func (s *Store) SetManagedStopped(projectID string, stopped bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, err := s.loadManaged()
	if err != nil {
		return err
	}
	rec, ok := m[projectID]
	if !ok || rec.Stopped == stopped {
		return nil
	}
	rec.Stopped = stopped
	m[projectID] = rec
	return s.saveManaged(m)
}

// dropManaged forgets a deleted project's record (callers hold s.mu).
func (s *Store) dropManaged(projectID string) {
	m, err := s.loadManaged()
	if err != nil {
		return
	}
	if _, ok := m[projectID]; ok {
		delete(m, projectID)
		_ = s.saveManaged(m)
	}
}
