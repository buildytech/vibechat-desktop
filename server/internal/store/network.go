package store

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/buildytech/vibechat-desktop/server/internal/netpolicy"
)

// The projects' Network & tools settings (netpolicy, ADR 0015) live in network.json beside state.json, by project id.
// A project without an entry has netpolicy.Default().

func (s *Store) networkFile() string { return filepath.Join(s.dir, "network.json") }

func (s *Store) loadNetwork() (map[string]netpolicy.Policy, error) {
	out := map[string]netpolicy.Policy{}
	raw, err := os.ReadFile(s.networkFile())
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

func (s *Store) saveNetwork(m map[string]netpolicy.Policy) error {
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.networkFile() + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.networkFile())
}

// Network is the project's setting (the default when it has none). An unreadable file fails closed: the default,
// whose network is closed.
func (s *Store) Network(projectID string) netpolicy.Policy {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, err := s.loadNetwork()
	if err != nil {
		return netpolicy.Default()
	}
	p, ok := m[projectID]
	if !ok {
		return netpolicy.Default()
	}
	if n, err := netpolicy.Normalize(p); err == nil {
		return n
	}
	return netpolicy.Default()
}

// PutNetwork stores the project's setting (normalized; an invalid one is refused and nothing changes).
func (s *Store) PutNetwork(projectID string, p netpolicy.Policy) (netpolicy.Policy, error) {
	n, err := netpolicy.Normalize(p)
	if err != nil {
		return netpolicy.Policy{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.projectLocked(projectID); !ok {
		return netpolicy.Policy{}, ErrNotFound
	}
	m, err := s.loadNetwork()
	if err != nil {
		return netpolicy.Policy{}, err
	}
	m[projectID] = n
	return n, s.saveNetwork(m)
}

// dropNetwork forgets a deleted project's setting (callers hold s.mu).
func (s *Store) dropNetwork(projectID string) {
	m, err := s.loadNetwork()
	if err != nil {
		return
	}
	if _, ok := m[projectID]; ok {
		delete(m, projectID)
		_ = s.saveNetwork(m)
	}
}

func (s *Store) projectLocked(id string) (Project, bool) {
	for _, p := range s.st.Projects {
		if p.ID == id {
			return p, true
		}
	}
	return Project{}, false
}
