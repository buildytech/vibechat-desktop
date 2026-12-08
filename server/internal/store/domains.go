package store

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

// A project's custom domain and its published (production) site (ADR 0020) live in domains.json beside state.json, by
// project id. The file holds no secret: the verification token is meant to be published in DNS.

// Domain states.
const (
	DomainPending  = "pending"
	DomainVerified = "verified"
	DomainError    = "error"
)

// Domain is a project's custom domain (one per project on the Regular license; an apex also answers on www).
type Domain struct {
	// Host is the lower-case ASCII (punycode) name, no trailing dot.
	Host string `json:"host"`
	// Token is the value of the TXT record _buildy-verify.<host> = "buildy-verify=<token>".
	Token  string `json:"token"`
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
	// Fails counts DNS checks in a row that failed after the domain was verified (it falls back to error after a few).
	Fails      int    `json:"fails,omitempty"`
	CreatedAt  string `json:"createdAt"`
	CheckedAt  string `json:"checkedAt,omitempty"`
	VerifiedAt string `json:"verifiedAt,omitempty"`
}

// Site is a project's published production site: Published is the owner's intent (Publish / Unpublish); the host
// starts a published site again after a restart.
type Site struct {
	Published   bool   `json:"published"`
	Host        string `json:"host,omitempty"`
	PublishedAt string `json:"publishedAt,omitempty"`
}

type domainsFile struct {
	Domains map[string]Domain `json:"domains"`
	Sites   map[string]Site   `json:"sites"`
}

func (s *Store) domainsPath() string { return filepath.Join(s.dir, "domains.json") }

func (s *Store) loadDomains() (domainsFile, error) {
	f := domainsFile{Domains: map[string]Domain{}, Sites: map[string]Site{}}
	raw, err := os.ReadFile(s.domainsPath())
	if errors.Is(err, os.ErrNotExist) {
		return f, nil
	}
	if err != nil {
		return f, err
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		return f, err
	}
	if f.Domains == nil {
		f.Domains = map[string]Domain{}
	}
	if f.Sites == nil {
		f.Sites = map[string]Site{}
	}
	return f, nil
}

func (s *Store) saveDomains(f domainsFile) error {
	raw, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.domainsPath() + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.domainsPath())
}

// Domains answers every project's domain and site (empty maps when the file cannot be read).
func (s *Store) Domains() (map[string]Domain, map[string]Site) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.loadDomains()
	if err != nil {
		return map[string]Domain{}, map[string]Site{}
	}
	return f.Domains, f.Sites
}

// PutDomain stores the project's domain.
func (s *Store) PutDomain(projectID string, d Domain) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.projectLocked(projectID); !ok {
		return ErrNotFound
	}
	f, err := s.loadDomains()
	if err != nil {
		return err
	}
	f.Domains[projectID] = d
	return s.saveDomains(f)
}

// PutSite stores the project's site record (not published and no host removes it).
func (s *Store) PutSite(projectID string, site Site) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.loadDomains()
	if err != nil {
		return err
	}
	if !site.Published && site.Host == "" {
		delete(f.Sites, projectID)
	} else {
		f.Sites[projectID] = site
	}
	return s.saveDomains(f)
}

// DropDomain removes the project's domain and site record (no record, no change).
func (s *Store) DropDomain(projectID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.loadDomains()
	if err != nil {
		return err
	}
	_, a := f.Domains[projectID]
	_, b := f.Sites[projectID]
	if !a && !b {
		return nil
	}
	delete(f.Domains, projectID)
	delete(f.Sites, projectID)
	return s.saveDomains(f)
}
