package harness

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// Store keeps the host side of the harness of every project under one folder:
//
//	<dir>/<project>/system/<path>   the system-level files
//	<dir>/<project>/meta.json       which project files are private (gitignored by the host)
//
// Paths are CleanPath'd before they reach the disk and every write goes through os.Root, so nothing leaves the
// project's folder.
type Store struct {
	dir string
	mu  sync.Mutex
}

// NewStore answers a store in dir ("" = no system level: every call answers ErrNoStore).
func NewStore(dir string) *Store { return &Store{dir: dir} }

var ErrNoStore = errors.New("this host keeps no system-level harness files")

// Meta is the host's bookkeeping of a project's harness.
type Meta struct {
	Private []string `json:"private"`
}

func validID(id string) bool {
	if id == "" || len(id) > 128 {
		return false
	}
	for _, r := range id {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

func (s *Store) projectDir(id string) (string, error) {
	if s == nil || s.dir == "" {
		return "", ErrNoStore
	}
	if !validID(id) {
		return "", errors.New("invalid project id")
	}
	return filepath.Join(s.dir, id), nil
}

func (s *Store) root(id string, sub string, create bool) (*os.Root, error) {
	d, err := s.projectDir(id)
	if err != nil {
		return nil, err
	}
	d = filepath.Join(d, sub)
	if create {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, err
		}
	}
	return os.OpenRoot(d)
}

// Available reports a store with a folder.
func (s *Store) Available() bool { return s != nil && s.dir != "" }

// ReadSystem answers a system file's content.
func (s *Store) ReadSystem(id, p string) (string, error) {
	p, _, err := CleanPath(p)
	if err != nil {
		return "", err
	}
	r, err := s.root(id, "system", false)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", fs.ErrNotExist
		}
		return "", err
	}
	defer r.Close()
	b, err := r.ReadFile(p)
	return string(b), err
}

// WriteSystem stores a system file.
func (s *Store) WriteSystem(id, p, content string) error {
	p, _, err := CleanPath(p)
	if err != nil {
		return err
	}
	if len(content) > MaxBytes {
		return errors.New("the file is too large")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.root(id, "system", true)
	if err != nil {
		return err
	}
	defer r.Close()
	if dir := filepath.Dir(filepath.FromSlash(p)); dir != "." {
		if err := r.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	tmp := filepath.FromSlash(p) + ".tmp"
	if err := r.WriteFile(tmp, []byte(content), 0o600); err != nil {
		return err
	}
	return r.Rename(tmp, filepath.FromSlash(p))
}

// DeleteSystem removes a system file (missing is fine).
func (s *Store) DeleteSystem(id, p string) error {
	p, _, err := CleanPath(p)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.root(id, "system", false)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	defer r.Close()
	if err := r.Remove(filepath.FromSlash(p)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// SystemFiles lists the stored system files (paths that are not harness paths are skipped).
func (s *Store) SystemFiles(id string) ([]File, error) {
	d, err := s.projectDir(id)
	if err != nil {
		return nil, err
	}
	base := filepath.Join(d, "system")
	var out []File
	err = filepath.WalkDir(base, func(full string, de fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return fs.SkipAll
			}
			return nil
		}
		if de.IsDir() || de.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		rel, rerr := filepath.Rel(base, full)
		if rerr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if _, _, cerr := CleanPath(rel); cerr != nil || strings.HasSuffix(rel, ".tmp") {
			return nil
		}
		info, ierr := de.Info()
		if ierr != nil || info.Size() > MaxBytes {
			return nil
		}
		b, rerr2 := os.ReadFile(full)
		if rerr2 != nil {
			return nil
		}
		out = append(out, File{Path: rel, Level: LevelSystem, Content: string(b)})
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, err
}

// Meta answers the project's bookkeeping (empty when there is none).
func (s *Store) Meta(id string) (Meta, error) {
	var m Meta
	d, err := s.projectDir(id)
	if err != nil {
		return m, err
	}
	b, err := os.ReadFile(filepath.Join(d, "meta.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return m, nil
	}
	if err != nil {
		return m, err
	}
	_ = json.Unmarshal(b, &m)
	return m, nil
}

// SetPrivate marks a project file private (on) or not (off).
func (s *Store) SetPrivate(id, p string, on bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, err := s.projectDir(id)
	if err != nil {
		return err
	}
	m := Meta{}
	if b, err := os.ReadFile(filepath.Join(d, "meta.json")); err == nil {
		_ = json.Unmarshal(b, &m)
	}
	var keep []string
	for _, q := range m.Private {
		if q != p {
			keep = append(keep, q)
		}
	}
	if on {
		keep = append(keep, p)
	}
	sort.Strings(keep)
	m.Private = keep
	if err := os.MkdirAll(d, 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(m, "", "  ")
	tmp := filepath.Join(d, "meta.json.tmp")
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(d, "meta.json"))
}

// IsPrivate reports a project file the host keeps private.
func (m Meta) IsPrivate(p string) bool {
	for _, q := range m.Private {
		if q == p {
			return true
		}
	}
	return false
}

// RemoveProject drops everything the store keeps for a project (the project was deleted).
func (s *Store) RemoveProject(id string) error {
	d, err := s.projectDir(id)
	if err != nil {
		return err
	}
	return os.RemoveAll(d)
}
