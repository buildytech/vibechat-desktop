package remote

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/buildytech/vibechat-desktop/internal/privfile"
)

// Saved servers (ADR 0023). Single-server mode keeps <data>/remote.json exactly as before 0.2.44 (one Target, the
// token in the keychain item CredHostToken). Multi-server mode keeps <data>/servers.json: a list of Targets with a
// stable random id and a label, the token of each in its own keychain item host-token:<id>. One connection at a time
// in both. The mode is <data>/desktop.json (multiServer); without that file the app's default (on since 0.2.44).
const (
	remoteFileName   = "remote.json"
	serversFileName  = "servers.json"
	settingsFileName = "desktop.json"
	// tokenItemPrefix + id is the keychain item of a saved server's host token in multi-server mode.
	tokenItemPrefix = "host-token:"
)

// ErrTooManyServers: single-server mode keeps one server; the others must be forgotten first.
var ErrTooManyServers = errors.New("more than one server is saved: forget all but one before turning multi-server mode off")

// TargetStore is where the saved servers live. Manager reaches them only through it.
type TargetStore interface {
	// Multi: several servers (servers.json); false: one (remote.json).
	Multi() bool
	// List answers copies of the saved servers in order.
	List() []Target
	// Get answers a copy of the server with id (single: the one server, id ignored), or nil.
	Get(id string) *Target
	// Save stores t (single: replaces the one server; multi: by t.ID, added when new). A server saved active makes
	// every other one inactive (one connection at a time).
	Save(t *Target) error
	// Remove forgets the server with id (single: the one server).
	Remove(id string) error
	// Active is a copy of the selected server (the one shown and resumed at start), or nil.
	Active() *Target
	// SetActive selects the server with id ("" none). Single: nothing to do.
	SetActive(id string) error
	// TokenName is the keychain item of the server's host token.
	TokenName(id string) string
}

// singleStore is remote.json, byte for byte as before 0.2.44 (ID and Label are never written).
type singleStore struct{ file string }

func openSingle(dir string) (*singleStore, error) {
	s := &singleStore{file: filepath.Join(dir, remoteFileName)}
	if _, err := loadTarget(s.file); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *singleStore) Multi() bool { return false }

func (s *singleStore) List() []Target {
	if t := s.Active(); t != nil {
		return []Target{*t}
	}
	return nil
}

func (s *singleStore) Get(string) *Target { return s.Active() }

func (s *singleStore) Save(t *Target) error {
	cp := *t
	cp.ID, cp.Label = "", ""
	return saveTarget(s.file, &cp)
}

func (s *singleStore) Remove(string) error { return removeTarget(s.file) }

func (s *singleStore) Active() *Target {
	t, _ := loadTarget(s.file)
	return t
}

func (s *singleStore) SetActive(string) error { return nil }

func (s *singleStore) TokenName(string) string { return CredHostToken }

// serversDoc is servers.json (0600, no secrets).
type serversDoc struct {
	Version int      `json:"version"`
	Current string   `json:"current,omitempty"`
	Servers []Target `json:"servers"`
}

// multiStore is servers.json.
type multiStore struct {
	file string
	mu   sync.Mutex
	doc  serversDoc
}

var idRe = regexp.MustCompile(`^[0-9a-f]{16}$`)

// newServerID is 16 random hex digits (the keychain item host-token:<id>).
func newServerID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err) // crypto/rand does not fail on supported systems
	}
	return hex.EncodeToString(b[:])
}

func loadMulti(dir string) (*multiStore, error) {
	s := &multiStore{file: filepath.Join(dir, serversFileName), doc: serversDoc{Version: 1}}
	raw, err := privfile.Read(s.file)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	var d serversDoc
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil, fmt.Errorf("%s: %w", s.file, err)
	}
	seen := map[string]bool{}
	for _, t := range d.Servers {
		if !idRe.MatchString(t.ID) || seen[t.ID] || t.Address == "" || t.User == "" {
			continue // a hand-edited or damaged entry: never a keychain item name from it
		}
		seen[t.ID] = true
		s.doc.Servers = append(s.doc.Servers, t)
	}
	if seen[d.Current] {
		s.doc.Current = d.Current
	}
	return s, nil
}

func (s *multiStore) write() error {
	if s.doc.Servers == nil {
		s.doc.Servers = []Target{}
	}
	raw, err := json.MarshalIndent(s.doc, "", "  ")
	if err != nil {
		return err
	}
	return privfile.Write(s.file, raw)
}

func (s *multiStore) Multi() bool { return true }

func (s *multiStore) List() []Target {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Target(nil), s.doc.Servers...)
}

func (s *multiStore) index(id string) int {
	for i, t := range s.doc.Servers {
		if t.ID == id {
			return i
		}
	}
	return -1
}

func (s *multiStore) Get(id string) *Target {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := s.index(id); i >= 0 {
		cp := s.doc.Servers[i]
		return &cp
	}
	return nil
}

// find answers a copy of the server with this address and user, or nil.
func (s *multiStore) find(address, user string) *Target {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, t := range s.doc.Servers {
		if t.Address == address && t.User == user {
			cp := t
			return &cp
		}
	}
	return nil
}

func (s *multiStore) Save(t *Target) error {
	if !idRe.MatchString(t.ID) {
		return fmt.Errorf("a saved server needs an id, got %q", t.ID)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if t.Active {
		for i := range s.doc.Servers {
			s.doc.Servers[i].Active = false
		}
	}
	if i := s.index(t.ID); i >= 0 {
		s.doc.Servers[i] = *t
	} else {
		s.doc.Servers = append(s.doc.Servers, *t)
	}
	return s.write()
}

func (s *multiStore) Remove(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.index(id)
	if i < 0 {
		return nil
	}
	s.doc.Servers = append(s.doc.Servers[:i], s.doc.Servers[i+1:]...)
	if s.doc.Current == id {
		s.doc.Current = ""
	}
	return s.write()
}

func (s *multiStore) Active() *Target {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := s.index(s.doc.Current); s.doc.Current != "" && i >= 0 {
		cp := s.doc.Servers[i]
		return &cp
	}
	return nil
}

func (s *multiStore) SetActive(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id != "" && s.index(id) < 0 {
		return fmt.Errorf("no saved server %q", id)
	}
	if s.doc.Current == id {
		return nil
	}
	s.doc.Current = id
	return s.write()
}

func (s *multiStore) TokenName(id string) string { return tokenItemPrefix + id }

// settings is <data>/desktop.json: the app's own switches (no secrets).
type settings struct {
	MultiServer *bool `json:"multiServer,omitempty"`
}

// loadMode answers whether multi-server mode is on (def when desktop.json does not say).
func loadMode(dir string, def bool) bool {
	raw, err := privfile.Read(filepath.Join(dir, settingsFileName))
	if err != nil {
		return def
	}
	var s settings
	if json.Unmarshal(raw, &s) != nil || s.MultiServer == nil {
		return def
	}
	return *s.MultiServer
}

func saveMode(dir string, on bool) error {
	raw, err := json.MarshalIndent(settings{MultiServer: &on}, "", "  ")
	if err != nil {
		return err
	}
	return privfile.Write(filepath.Join(dir, settingsFileName), raw)
}

// toMultiData is the first half of the move to multi-server mode, new data only: remote.json's server becomes an
// entry of servers.json (or is found there after a crash) and its token is copied to host-token:<id>. Nothing old is
// removed, so a crash at any point leaves the old setup working and the next start finishes the move.
func toMultiData(dir string, creds Creds) (*multiStore, *Target, error) {
	ms, err := loadMulti(dir)
	if err != nil {
		return nil, nil, err
	}
	old, err := loadTarget(filepath.Join(dir, remoteFileName))
	if err != nil || old == nil {
		return ms, nil, err
	}
	e := ms.find(old.Address, old.User)
	if e == nil {
		cp := *old
		cp.ID, cp.Label = newServerID(), ""
		if err := ms.Save(&cp); err != nil {
			return ms, nil, err
		}
		e = &cp
	}
	if err := ms.SetActive(e.ID); err != nil {
		return ms, nil, err
	}
	if err := copyToken(creds, CredHostToken, ms.TokenName(e.ID)); err != nil {
		return ms, e, err
	}
	return ms, e, nil
}

// toMultiCleanup is the second half: the old token item and remote.json go (after the mode was saved).
func toMultiCleanup(dir string, creds Creds) error {
	if err := creds.Delete(CredHostToken); err != nil {
		return err
	}
	return removeTarget(filepath.Join(dir, remoteFileName))
}

// toSingleData is the first half of the move back to single-server mode: refused with more than one server; the one
// server (if any) becomes remote.json and its token is copied to CredHostToken. With keep (a later start finishing a
// move) an existing remote.json is left as it is: it is newer than servers.json.
func toSingleData(dir string, creds Creds, ms *multiStore, keep bool) (*Target, error) {
	list := ms.List()
	if len(list) > 1 {
		return nil, ErrTooManyServers
	}
	if len(list) == 0 {
		return nil, nil
	}
	e := list[0]
	file := filepath.Join(dir, remoteFileName)
	cur, err := loadTarget(file)
	if err != nil {
		return nil, err
	}
	if cur == nil || !keep {
		t := e
		t.ID, t.Label = "", ""
		if err := saveTarget(file, &t); err != nil {
			return nil, err
		}
	}
	if err := copyToken(creds, ms.TokenName(e.ID), CredHostToken); err != nil {
		return &e, err
	}
	return &e, nil
}

// toSingleCleanup removes the id's token item and servers.json (after the mode was saved).
func toSingleCleanup(dir string, creds Creds, e *Target) error {
	if e != nil {
		if err := creds.Delete(tokenItemPrefix + e.ID); err != nil {
			return err
		}
	}
	if err := os.Remove(filepath.Join(dir, serversFileName)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// copyToken copies the keychain item from to to unless to already has a value (a finished earlier copy). A missing
// from is not an error (no token was saved).
func copyToken(creds Creds, from, to string) error {
	v, err := creds.Get(from)
	if errors.Is(err, ErrNoCred) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := creds.Get(to); err == nil {
		return nil
	} else if !errors.Is(err, ErrNoCred) {
		return err
	}
	return creds.Set(to, v)
}

// openStore opens the store of the saved mode and finishes a move a crash interrupted. A keychain that cannot be
// reached leaves the old files in place (logged) and the next start tries again.
func openStore(dir string, creds Creds, multi bool, log func(string)) (TargetStore, error) {
	if multi {
		ms, _, err := toMultiData(dir, creds)
		if ms == nil {
			return nil, err
		}
		if err == nil {
			err = toMultiCleanup(dir, creds)
		}
		if err != nil {
			log("remote: moving the saved server to servers.json: " + err.Error() + " (tried again at the next start)")
		}
		return ms, nil
	}
	if _, err := os.Stat(filepath.Join(dir, serversFileName)); err == nil {
		ms, err := loadMulti(dir)
		if err == nil {
			var e *Target
			if e, err = toSingleData(dir, creds, ms, true); err == nil {
				err = toSingleCleanup(dir, creds, e)
			}
		}
		if err != nil {
			log("remote: servers.json left in place in single-server mode: " + err.Error())
		}
	}
	return openSingle(dir)
}

// labelRe: a server's name is letters, digits, spaces and a few marks, 1-64 characters.
var labelRe = regexp.MustCompile(`^[\p{L}\p{N}][\p{L}\p{N} ._()#+/-]*$`)

func checkLabel(l string) error {
	if utf8.RuneCountInString(l) > 64 || !labelRe.MatchString(l) || strings.TrimSpace(l) != l {
		return fmt.Errorf("%q is not a server name (letters, digits, spaces and . _ ( ) # + / -, up to 64)", l)
	}
	return nil
}
