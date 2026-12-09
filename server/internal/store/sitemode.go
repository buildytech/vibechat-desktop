package store

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

// The projects' site mode (ADR 0024) lives in sitemode.json beside state.json, by project id. It is kept apart from
// managed.json on purpose: a rollback to SQLite rewrites the managed record, the mode and the admin setting stay.
// A project without an entry is a full build with its admin panel on.

// Site modes (buildy.template.json "mode").
const (
	SiteModeFull     = "full"
	SiteModeHeadless = "headless"
)

// SiteMode is one project's build mode and admin panel setting.
type SiteMode struct {
	// Mode is SiteModeFull or SiteModeHeadless ("" reads as full), taken from the template at import.
	Mode string `json:"mode,omitempty"`
	// Preset is the template's preset at import (the fallback when the project names none in .env or the Makefile).
	Preset string `json:"preset,omitempty"`
	// AdminDisabled turns the panel of a full build off at run time (ADMIN_ENABLED=false for the preview and the
	// production site; a process restart, no rebuild). A headless build has no panel at all.
	AdminDisabled bool   `json:"adminDisabled,omitempty"`
	UpdatedAt     string `json:"updatedAt,omitempty"`
}

// Headless reports a headless build.
func (m SiteMode) Headless() bool { return m.Mode == SiteModeHeadless }

func (s *Store) siteModeFile() string { return filepath.Join(s.dir, "sitemode.json") }

func (s *Store) loadSiteModes() (map[string]SiteMode, error) {
	out := map[string]SiteMode{}
	raw, err := os.ReadFile(s.siteModeFile())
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

func (s *Store) saveSiteModes(m map[string]SiteMode) error {
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.siteModeFile() + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.siteModeFile())
}

// SiteMode answers the project's record (a full build with the panel on when it has none or the file cannot be read).
func (s *Store) SiteMode(projectID string) SiteMode {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, err := s.loadSiteModes()
	if err != nil {
		return SiteMode{Mode: SiteModeFull}
	}
	rec := m[projectID]
	if rec.Mode == "" {
		rec.Mode = SiteModeFull
	}
	return rec
}

// PutSiteMode stores the project's record (a full build with the panel on and no preset removes it).
func (s *Store) PutSiteMode(projectID string, rec SiteMode) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.projectLocked(projectID); !ok {
		return ErrNotFound
	}
	if rec.Mode != "" && rec.Mode != SiteModeFull && rec.Mode != SiteModeHeadless {
		return errors.New("the site mode is full or headless")
	}
	m, err := s.loadSiteModes()
	if err != nil {
		return err
	}
	if rec.Mode == SiteModeFull {
		rec.Mode = ""
	}
	if rec.Mode == "" && rec.Preset == "" && !rec.AdminDisabled {
		delete(m, projectID)
	} else {
		rec.UpdatedAt = Now()
		m[projectID] = rec
	}
	return s.saveSiteModes(m)
}

// dropSiteMode forgets a deleted project's record (callers hold s.mu).
func (s *Store) dropSiteMode(projectID string) {
	m, err := s.loadSiteModes()
	if err != nil {
		return
	}
	if _, ok := m[projectID]; ok {
		delete(m, projectID)
		_ = s.saveSiteModes(m)
	}
}
