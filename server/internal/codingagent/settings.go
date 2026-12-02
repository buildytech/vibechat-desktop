package codingagent

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

// Settings are the owner's choices in Settings > Agents, kept per server: which of the registered (edition-allowed)
// runtimes are on, which one new chats get, and the models hidden from the chat's menu. They hold no secret.
type Settings struct {
	Enabled      []string `json:"enabled"`
	Default      string   `json:"default"`
	HiddenModels []string `json:"hiddenModels"`
}

// Settings is the current state.
func (r *Registry) Settings() Settings {
	if r == nil {
		return Settings{Enabled: []string{}, HiddenModels: []string{}}
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := Settings{Enabled: []string{}, Default: r.def, HiddenModels: []string{}}
	for id := range r.byRuntime {
		if r.enabled[id] {
			out.Enabled = append(out.Enabled, id)
		}
	}
	for id := range r.hidden {
		out.HiddenModels = append(out.HiddenModels, id)
	}
	sort.Strings(out.Enabled)
	sort.Strings(out.HiddenModels)
	return out
}

// Configure applies the owner's choice: at least one runtime on, every one of them registered, the default among them.
// Nothing changes when it returns an error.
func (r *Registry) Configure(s Settings) error {
	if r == nil {
		return errors.New("no agent runtime")
	}
	on := map[string]bool{}
	for _, id := range s.Enabled {
		if r.byRuntime[id] == nil {
			return fmt.Errorf("runtime %q is not part of this edition", id)
		}
		on[id] = true
	}
	if len(on) == 0 {
		return errors.New("enable at least one agent")
	}
	if !on[s.Default] {
		return errors.New("the default agent must be one of the enabled agents")
	}
	hidden := map[string]bool{}
	for _, id := range s.HiddenModels {
		if id != "" {
			hidden[id] = true
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.enabled, r.def, r.hidden = on, s.Default, hidden
	return nil
}

// Enabled reports whether the owner has the runtime on (an unregistered runtime never is).
func (r *Registry) Enabled(runtime string) bool {
	if r == nil || r.byRuntime[runtime] == nil {
		return false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.enabled[runtime]
}

// Hidden reports whether the owner hid the model from the menu.
func (r *Registry) Hidden(modelID string) bool {
	if r == nil {
		return false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.hidden[modelID]
}

// LoadSettings reads the settings file; a missing file is not an error (ok = false).
func LoadSettings(path string) (s Settings, ok bool, err error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return Settings{}, false, nil
	}
	if err != nil {
		return Settings{}, false, err
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		return Settings{}, false, fmt.Errorf("%s: %w", path, err)
	}
	return s, true, nil
}

// SaveSettings writes the settings file atomically.
func SaveSettings(path string, s Settings) error {
	raw, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Restore applies a stored Settings to a fresh registry, dropping what this edition no longer allows; the registry
// keeps its own choice when nothing usable is left.
func (r *Registry) Restore(s Settings) {
	var on []string
	for _, id := range s.Enabled {
		if r.byRuntime[id] != nil {
			on = append(on, id)
		}
	}
	def := s.Default
	if len(on) == 0 {
		return
	}
	found := false
	for _, id := range on {
		found = found || id == def
	}
	if !found {
		def = on[0]
	}
	_ = r.Configure(Settings{Enabled: on, Default: def, HiddenModels: s.HiddenModels})
}
