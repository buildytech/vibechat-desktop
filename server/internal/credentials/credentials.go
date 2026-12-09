// Package credentials holds the provider keys of the Pi contour (VIBECHAT_<NAME>_KEY) in this process's memory only.
//
// They are read once at start from files, one per name: systemd's $CREDENTIALS_DIRECTORY (LoadCredential=, where the
// service manager supports it) and then /etc/vibechat/credentials (root-owned folder, each file 0600 owned by the
// service user; the Incus/LXC drop-in clears LoadCredential= inside containers, so this folder is the default there).
// A key never goes into the process environment: /proc/<pid>/environ of the server, every child it starts and every
// environment snapshot stay free of it. An environment variable of the same name (the old EnvironmentFile=pi.env
// setup) still works, but it is removed from the environment at start and reported, so `vibechat-server credentials
// import` can move it into a file.
package credentials

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/buildytech/vibechat-desktop/internal/privfile"
)

// Dir is the default credentials folder of the packaged server.
const Dir = "/etc/vibechat/credentials"

// NameRe is the form of a provider key name (the keyEnv of contour.json / edition.json).
var NameRe = regexp.MustCompile(`^VIBECHAT_[A-Z0-9_]{1,48}_KEY$`)

// Store is the loaded keys; Getenv answers them first and the process environment for every other name.
type Store struct {
	mu     sync.RWMutex
	keys   map[string]string
	source map[string]string // name -> "credentials" | "environment (legacy)"
}

// Load reads every VIBECHAT_*_KEY file of dirs (first wins), then moves every VIBECHAT_*_KEY variable still in the
// environment into the store and unsets it. Files that are not private are refused with an error in problems (the
// key is then not used); a missing folder is not a problem.
func Load(dirs ...string) (*Store, []string) {
	s := &Store{keys: map[string]string{}, source: map[string]string{}}
	var problems []string
	for _, dir := range dirs {
		if dir == "" {
			continue
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				problems = append(problems, fmt.Sprintf("credentials %s: %v", dir, err))
			}
			continue
		}
		for _, e := range entries {
			name := e.Name()
			if !NameRe.MatchString(name) || e.IsDir() {
				continue
			}
			if _, ok := s.keys[name]; ok {
				continue
			}
			raw, err := privfile.Read(filepath.Join(dir, name))
			if err != nil {
				problems = append(problems, fmt.Sprintf("credential %s not used: %v", name, err))
				continue
			}
			if v := strings.TrimSpace(string(raw)); v != "" {
				s.keys[name], s.source[name] = v, "credentials"
			}
		}
	}
	for _, kv := range os.Environ() {
		name, v, _ := strings.Cut(kv, "=")
		if !NameRe.MatchString(name) {
			continue
		}
		_ = os.Unsetenv(name)
		if _, ok := s.keys[name]; ok || strings.TrimSpace(v) == "" {
			continue
		}
		s.keys[name], s.source[name] = strings.TrimSpace(v), "environment (legacy)"
		problems = append(problems, fmt.Sprintf("credential %s came from the environment (EnvironmentFile): move it with `sudo vibechat-server credentials import <file>`", name))
	}
	return s, problems
}

// Getenv answers a loaded key by name, else the process environment (never a VIBECHAT_*_KEY from there: Load
// already moved those).
func (s *Store) Getenv(name string) string {
	if s != nil {
		s.mu.RLock()
		v, ok := s.keys[name]
		s.mu.RUnlock()
		if ok {
			return v
		}
	}
	if NameRe.MatchString(name) {
		return ""
	}
	return os.Getenv(name)
}

// Describe lists the loaded names and where each came from (never a value).
func (s *Store) Describe() string {
	if s == nil || len(s.keys) == 0 {
		return "none"
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []string
	for n := range s.keys {
		out = append(out, n+" ("+s.source[n]+")")
	}
	sort.Strings(out)
	return strings.Join(out, ", ")
}

// DataDir is the credentials folder inside the server's data folder (<data>/secrets/credentials): the one the server
// itself writes (Settings > Agents > Providers, `edition apply`), since the service cannot write /etc.
func DataDir(data string) string { return filepath.Join(data, "secrets", "credentials") }

// Dirs are the folders Load reads on this machine, first wins: $CREDENTIALS_DIRECTORY, the data folder's
// (DataDir; skipped when data is ""), then Dir.
func Dirs(data string) []string {
	out := []string{os.Getenv("CREDENTIALS_DIRECTORY")}
	if data != "" {
		out = append(out, DataDir(data))
	}
	return append(out, Dir)
}

// Set replaces (value != "") or drops (value == "") one key in memory: the provider uses it from the next call. The
// file is the caller's (Write).
func (s *Store) Set(name, value, source string) {
	if s == nil || !NameRe.MatchString(name) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.keys == nil {
		s.keys, s.source = map[string]string{}, map[string]string{}
	}
	if v := strings.TrimSpace(value); v != "" {
		s.keys[name], s.source[name] = v, source
		return
	}
	delete(s.keys, name)
	delete(s.source, name)
}

// Has reports whether a key of that name is loaded (never its value).
func (s *Store) Has(name string) bool {
	if s == nil {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, ok := s.keys[name]
	return ok
}

// ParseEnvFile reads NAME=value lines of an EnvironmentFile (comments, blank lines, `export ` and quotes allowed) and
// answers the VIBECHAT_*_KEY ones.
func ParseEnvFile(raw []byte) (map[string]string, error) {
	out := map[string]string{}
	for i, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		name, v, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("line %d is not NAME=value", i+1)
		}
		name = strings.TrimSpace(name)
		v = strings.TrimSpace(v)
		if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
			v = v[1 : len(v)-1]
		}
		if NameRe.MatchString(name) && v != "" {
			out[name] = v
		}
	}
	return out, nil
}

// Write stores one key as dir/name (0600, owned by uid/gid when they are >= 0), atomically.
func Write(dir, name, value string, uid, gid int) error {
	if !NameRe.MatchString(name) {
		return fmt.Errorf("%q is not VIBECHAT_<NAME>_KEY", name)
	}
	path := filepath.Join(dir, name)
	if err := privfile.Write(path, []byte(value+"\n")); err != nil {
		return err
	}
	if uid >= 0 {
		if err := os.Chown(path, uid, gid); err != nil {
			return err
		}
	}
	return nil
}
