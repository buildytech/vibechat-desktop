// Package providers is Settings > Agents > Pi > Providers (ADR 0026): the owner adds, tests, changes and removes the
// model providers of the Pi contour after install. It edits contour.json (the old file kept as contour.json.prev) and
// stores each key in the server's own credentials folder (0600); a key is written, never read back. The contour
// policy is enforced here and again when the server loads the file: the ru contour takes ru providers only. Changes
// take effect on Apply, which restarts the server (systemd brings it back).
package providers

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/buildytech/vibechat-desktop/internal/privfile"
	"github.com/buildytech/vibechat-desktop/server/internal/codingagent/pi"
	"github.com/buildytech/vibechat-desktop/server/internal/contour"
	"github.com/buildytech/vibechat-desktop/server/internal/credentials"
	"github.com/buildytech/vibechat-desktop/server/internal/providergw"
)

// Kinds of a provider.
const (
	KindOpenAI   = "openai"
	KindGigaChat = "gigachat"
)

// Preset is a provider the editor offers with its fixed parts filled in. Custom has no base URL and no jurisdiction:
// the owner gives them.
type Preset struct {
	ID           string              `json:"id"`
	Label        string              `json:"label"`
	Kind         string              `json:"kind"`
	BaseURL      string              `json:"baseUrl"`
	Jurisdiction string              `json:"jurisdiction"`
	KeyEnv       string              `json:"keyEnv"`
	Headers      map[string]string   `json:"-"`
	Quirks       contour.QuirkConfig `json:"-"`
	// Allowed says whether the contour's policy takes this preset; Reason says why not.
	Allowed bool   `json:"allowed"`
	Reason  string `json:"reason,omitempty"`
}

// Presets: Sber GigaChat (its OAuth with a scope, the Russian Trusted Root CA built in), Cloud.ru Foundation Models,
// OpenRouter, xAI and any OpenAI-compatible endpoint.
var Presets = []Preset{
	{ID: "gigachat", Label: "Sber GigaChat", Kind: KindGigaChat, BaseURL: providergw.GigaChatBaseURL, Jurisdiction: "ru", KeyEnv: contour.EnvGigaChatKey},
	{ID: "cloudru", Label: "Cloud.ru Foundation Models", Kind: KindOpenAI, BaseURL: "https://foundation-models.api.cloud.ru/v1", Jurisdiction: "ru", KeyEnv: "VIBECHAT_CLOUDRU_KEY",
		Quirks: contour.QuirkConfig{EchoFields: []string{"tool_state_id"}}},
	{ID: "openrouter", Label: "OpenRouter", Kind: KindOpenAI, BaseURL: "https://openrouter.ai/api/v1", Jurisdiction: "global", KeyEnv: "VIBECHAT_OPENROUTER_KEY",
		Headers: map[string]string{"X-Title": "VibeChat"}},
	{ID: "xai", Label: "xAI Grok", Kind: KindOpenAI, BaseURL: "https://api.x.ai/v1", Jurisdiction: "us", KeyEnv: "VIBECHAT_XAI_KEY"},
	{ID: "custom", Label: "OpenAI-compatible (custom base URL)", Kind: KindOpenAI},
}

func presetByID(id string) (Preset, bool) {
	for _, p := range Presets {
		if p.ID == id {
			return p, true
		}
	}
	return Preset{}, false
}

// Jurisdictions a provider may declare.
var Jurisdictions = []string{"ru", "eu", "us", "global"}

// Policy is the contour's rule for providers: Allowed nil takes any jurisdiction.
type Policy struct {
	Contour string   `json:"contour"`
	Allowed []string `json:"allowed,omitempty"`
	Reason  string   `json:"reason,omitempty"`
}

// PolicyOf the contour: ru keeps data in Russia, so its providers are of the ru jurisdiction.
func PolicyOf(c contour.Config) Policy {
	p := Policy{Contour: c.Contour}
	if c.Contour == "ru" {
		p.Allowed = []string{"ru"}
		p.Reason = "The RU contour keeps code and data in Russia: only providers of the ru jurisdiction (Sber GigaChat, Cloud.ru, Yandex AI Studio, a Russian OpenAI-compatible endpoint)."
	}
	return p
}

// Check answers why a jurisdiction is refused ("" = allowed).
func (p Policy) Check(jurisdiction string) string {
	if !slices.Contains(Jurisdictions, jurisdiction) {
		return fmt.Sprintf("jurisdiction %q is not one of %s", jurisdiction, strings.Join(Jurisdictions, ", "))
	}
	if p.Allowed != nil && !slices.Contains(p.Allowed, jurisdiction) {
		return fmt.Sprintf("a provider of the %s jurisdiction is outside the %s contour. %s", jurisdiction, p.Contour, p.Reason)
	}
	return ""
}

// Model is one model of a provider as the editor shows it.
type Model struct {
	ID            string `json:"id"`
	Label         string `json:"label"`
	Upstream      string `json:"upstream"`
	ContextWindow int    `json:"contextWindow,omitempty"`
	MaxTokens     int    `json:"maxTokens,omitempty"`
}

// Provider is one provider of the contour: never its key, only whether one is stored.
type Provider struct {
	ID           string   `json:"id"`
	Label        string   `json:"label"`
	Kind         string   `json:"kind"`
	BaseURL      string   `json:"baseUrl"`
	Jurisdiction string   `json:"jurisdiction,omitempty"`
	Scope        string   `json:"scope,omitempty"`
	KeyEnv       string   `json:"keyEnv"`
	KeySet       bool     `json:"keySet"`
	Default      bool     `json:"default"`
	Models       []Model  `json:"models"`
	Hosts        []string `json:"hosts"`
	// Blocked is the policy's reason when the file holds a provider the contour does not take.
	Blocked string `json:"blocked,omitempty"`
}

// State is GET /me/agents/pi/providers.
type State struct {
	Editable bool   `json:"editable"`
	Reason   string `json:"reason,omitempty"`
	Policy   Policy `json:"policy"`
	// Pending: the saved file differs from the one the server runs; Apply restarts it.
	Pending   bool       `json:"pending"`
	Providers []Provider `json:"providers"`
	Default   struct {
		Provider string `json:"provider"`
		Model    string `json:"model"`
	} `json:"default"`
	Presets []Preset `json:"presets"`
	Scopes  []string `json:"scopes"`
}

// Error is a refusal with the HTTP status the host answers (400 input, 409 policy or state).
type Error struct {
	Status  int
	Message string
}

func (e *Error) Error() string { return e.Message }

func bad(format string, a ...any) error {
	return &Error{Status: 400, Message: fmt.Sprintf(format, a...)}
}
func refused(format string, a ...any) error {
	return &Error{Status: 409, Message: fmt.Sprintf(format, a...)}
}

// Editor edits one contour file and the credentials folder of the server.
type Editor struct {
	// File is contour.json; CredDir the folder the server writes keys to (credentials.DataDir).
	File    string
	CredDir string
	// Creds is the server's key store: a saved key is used from the next call, a removed one is dropped.
	Creds *credentials.Store
	// Own makes a written file the data folder's (ownership like the data folder; nil = as written).
	Own func(path string) error
	// Restart ends the server so systemd starts it again with the saved contour (Apply).
	Restart func()

	mu      sync.Mutex
	running []byte // the file the server started with
}

// New reads the file the server runs now (Pending compares against it).
func New(file, credDir string, creds *credentials.Store, own func(string) error, restart func()) *Editor {
	raw, _ := os.ReadFile(file)
	return &Editor{File: file, CredDir: credDir, Creds: creds, Own: own, Restart: restart, running: raw}
}

var scopes = []string{"GIGACHAT_API_PERS", "GIGACHAT_API_B2B", "GIGACHAT_API_CORP"}

func (e *Editor) load() (contour.Config, []byte, error) {
	raw, err := os.ReadFile(e.File)
	if errors.Is(err, os.ErrNotExist) {
		return contour.Config{}, nil, nil
	}
	if err != nil {
		return contour.Config{}, nil, err
	}
	c, err := contour.Parse(raw, filepath.Base(e.File))
	return c, raw, err
}

// editable says why this contour cannot be edited here ("" = it can).
func editable(c contour.Config, raw []byte) string {
	switch {
	case raw == nil:
		return "This server has no Pi contour. Apply an edition with Pi first (Settings > Server > Edition)."
	case !c.UsesPi():
		return "Pi is not in this server's edition. Apply an edition with Pi first (Settings > Server > Edition)."
	case c.Provider == "yandex" || c.Yandex != nil:
		return "This contour uses the Yandex preset block; edit contour.json, or apply an edition with Yandex AI Studio as an OpenAI-compatible provider."
	}
	return ""
}

// State answers the providers, the policy and the presets.
func (e *Editor) State() (State, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	c, raw, err := e.load()
	if err != nil {
		return State{}, err
	}
	return e.state(c, raw), nil
}

func (e *Editor) state(c contour.Config, raw []byte) State {
	s := State{Policy: PolicyOf(c), Scopes: scopes, Providers: []Provider{}}
	s.Reason = editable(c, raw)
	s.Editable = s.Reason == ""
	s.Pending = raw != nil && !bytes.Equal(raw, e.running)
	for _, p := range Presets {
		if p.ID != "custom" {
			if why := s.Policy.Check(p.Jurisdiction); why != "" {
				p.Reason = why
			}
		}
		p.Allowed = p.Reason == ""
		s.Presets = append(s.Presets, p)
	}
	if !s.Editable && raw == nil {
		return s
	}
	ids := c.ProviderIDs()
	for i, id := range ids {
		var p Provider
		if id == contour.GigaChatID && c.GigaChat != nil {
			g := c.GigaChat
			p = Provider{ID: id, Label: "Sber GigaChat", Kind: KindGigaChat, BaseURL: firstNonEmpty(g.BaseURL, providergw.GigaChatBaseURL),
				Jurisdiction: "ru", Scope: g.Scope, KeyEnv: contour.EnvGigaChatKey, Models: models(g.Models)}
		} else if o := openAIByID(c, id); o != nil {
			p = Provider{ID: id, Label: firstNonEmpty(o.Label, id), Kind: KindOpenAI, BaseURL: o.BaseURL, Jurisdiction: o.Jurisdiction,
				KeyEnv: o.KeyEnv, Models: models(o.Models)}
		} else {
			continue
		}
		p.KeySet = p.KeyEnv != "" && e.Creds.Has(p.KeyEnv)
		p.Default = i == 0
		p.Hosts = hostsOf(p.Kind, p.BaseURL)
		if p.Jurisdiction != "" {
			if why := s.Policy.Check(p.Jurisdiction); why != "" {
				p.Blocked = why
			}
		}
		if p.Default && len(p.Models) > 0 {
			s.Default.Provider, s.Default.Model = p.ID, p.Models[0].ID
		}
		s.Providers = append(s.Providers, p)
	}
	return s
}

func models(ms []pi.ModelEntry) []Model {
	out := make([]Model, 0, len(ms))
	for _, m := range ms {
		out = append(out, Model{ID: m.ID, Label: m.Label, Upstream: firstNonEmpty(m.Upstream, m.ID), ContextWindow: m.ContextWindow, MaxTokens: m.MaxTokens})
	}
	return out
}

func openAIByID(c contour.Config, id string) *contour.OpenAIConfig {
	for _, o := range c.OpenAI {
		if o != nil && o.ID == id {
			return o
		}
	}
	return nil
}

func firstNonEmpty(xs ...string) string {
	for _, x := range xs {
		if x != "" {
			return x
		}
	}
	return ""
}

// hostsOf are the egress lines a provider needs: its API host (host:port off 443) and, for GigaChat, the OAuth host.
func hostsOf(kind, base string) []string {
	var out []string
	if u, err := url.Parse(base); err == nil && u.Hostname() != "" {
		h := strings.ToLower(u.Hostname())
		if p := u.Port(); p != "" && p != "443" {
			h += ":" + p
		}
		out = append(out, h)
	}
	if kind == KindGigaChat {
		if u, err := url.Parse(providergw.GigaChatOAuthURL); err == nil {
			out = append(out, u.Hostname()+":"+firstNonEmpty(u.Port(), "443"))
		}
	}
	return out
}

// HostsOf is hostsOf for the Studio's preview of a provider not saved yet.
func HostsOf(kind, base string) []string { return hostsOf(kind, base) }

// SaveInput is PUT /me/agents/pi/providers/:id. Key nil keeps the stored key; "" is refused (remove the provider
// instead). Models are the upstream model names the owner picked from Test (or typed); the first is the provider's
// default model.
type SaveInput struct {
	ID           string      `json:"-"`
	Preset       string      `json:"preset"`
	Label        string      `json:"label"`
	BaseURL      string      `json:"baseUrl"`
	Jurisdiction string      `json:"jurisdiction"`
	Scope        string      `json:"scope"`
	Key          *string     `json:"key"`
	Models       []ModelPick `json:"models"`
	MakeDefault  bool        `json:"makeDefault"`
}

// ModelPick is one model the owner chose; ContextWindow and MaxTokens default to 131072 and 8192.
type ModelPick struct {
	Upstream      string `json:"upstream"`
	Label         string `json:"label"`
	ContextWindow int    `json:"contextWindow"`
	MaxTokens     int    `json:"maxTokens"`
}

var (
	idRe       = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	modelBadRe = regexp.MustCompile(`[^a-z0-9._-]+`)
)

// modelID is a menu id from a provider's model name: lower case, [a-z0-9._-], unique in the provider.
func modelID(upstream string, taken map[string]bool) string {
	s := strings.ToLower(strings.TrimSpace(upstream))
	if i := strings.LastIndex(s, "/"); i >= 0 && i < len(s)-1 {
		s = s[i+1:]
	}
	s = strings.Trim(modelBadRe.ReplaceAllString(s, "-"), "-._")
	if s == "" || !(s[0] >= 'a' && s[0] <= 'z' || s[0] >= '0' && s[0] <= '9') {
		s = "m-" + s
	}
	if len(s) > 60 {
		s = s[:60]
	}
	id := s
	for n := 2; taken[id]; n++ {
		id = fmt.Sprintf("%s-%d", s, n)
	}
	taken[id] = true
	return id
}

// keyEnvFor is the key name of a provider id: VIBECHAT_<ID>_KEY.
func keyEnvFor(id string) string {
	return "VIBECHAT_" + strings.ToUpper(strings.ReplaceAll(id, "-", "_")) + "_KEY"
}

// Save adds or changes one provider and stores its key.
func (e *Editor) Save(in SaveInput) (State, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	c, raw, err := e.load()
	if err != nil {
		return State{}, err
	}
	if why := editable(c, raw); why != "" {
		return State{}, refused("%s", why)
	}
	pol := PolicyOf(c)
	pre, ok := presetByID(in.Preset)
	if !ok {
		return State{}, bad("unknown preset %q", in.Preset)
	}
	if !idRe.MatchString(in.ID) {
		return State{}, bad("the provider id is a-z, 0-9 and -, starting with a letter (up to 32)")
	}
	if pre.Kind == KindGigaChat && in.ID != contour.GigaChatID {
		return State{}, bad("the GigaChat provider's id is %s", contour.GigaChatID)
	}
	if pre.Kind != KindGigaChat && in.ID == contour.GigaChatID {
		return State{}, bad("the id %s is GigaChat's", contour.GigaChatID)
	}
	jur := pre.Jurisdiction
	base := pre.BaseURL
	if pre.ID == "custom" {
		jur, base = in.Jurisdiction, strings.TrimRight(strings.TrimSpace(in.BaseURL), "/")
		if u, err := url.Parse(base); err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
			return State{}, bad("the base URL is https://host/... up to /chat/completions (for example https://api.example.ru/v1)")
		}
	} else if in.BaseURL != "" && strings.TrimRight(in.BaseURL, "/") != pre.BaseURL {
		return State{}, bad("the %s preset has a fixed base URL; choose Custom for another", pre.Label)
	}
	if why := pol.Check(jur); why != "" {
		return State{}, refused("%s", why)
	}
	if len(in.Models) == 0 {
		return State{}, bad("pick at least one model (Test lists the provider's models)")
	}
	if len(in.Models) > 200 {
		return State{}, bad("at most 200 models per provider")
	}
	label := strings.TrimSpace(in.Label)
	if label == "" {
		label = pre.Label
	}
	if len([]rune(label)) > 80 {
		return State{}, bad("the label is up to 80 characters")
	}
	keyEnv := pre.KeyEnv
	if keyEnv == "" {
		keyEnv = keyEnvFor(in.ID)
	}
	if o := openAIByID(c, in.ID); o != nil && o.KeyEnv != "" {
		keyEnv = o.KeyEnv // an existing provider keeps its key name
	}
	if !credentials.NameRe.MatchString(keyEnv) {
		return State{}, bad("the key name %s is not VIBECHAT_<NAME>_KEY", keyEnv)
	}
	if in.Key != nil {
		k := strings.TrimSpace(*in.Key)
		if k == "" {
			return State{}, bad("the key is empty; leave the field untouched to keep the stored key")
		}
		if len(k) > 8192 || strings.ContainsAny(k, "\r\n") {
			return State{}, bad("the key is one line of up to 8192 characters")
		}
	} else if !e.Creds.Has(keyEnv) {
		return State{}, bad("enter the provider's key")
	}

	// Models: keep what the file says about a model the owner picked again.
	var old []pi.ModelEntry
	if pre.Kind == KindGigaChat && c.GigaChat != nil {
		old = c.GigaChat.Models
	} else if o := openAIByID(c, in.ID); o != nil {
		old = o.Models
	}
	byUp := map[string]pi.ModelEntry{}
	for _, m := range old {
		byUp[firstNonEmpty(m.Upstream, m.ID)] = m
	}
	taken := map[string]bool{} // model ids are unique across the providers
	if c.GigaChat != nil && in.ID != contour.GigaChatID {
		for _, m := range c.GigaChat.Models {
			taken[m.ID] = true
		}
	}
	for _, o := range c.OpenAI {
		if o.ID != in.ID {
			for _, m := range o.Models {
				taken[m.ID] = true
			}
		}
	}
	for _, m := range in.Models {
		if prev, ok := byUp[strings.TrimSpace(m.Upstream)]; ok {
			taken[prev.ID] = true
		}
	}
	var ms []pi.ModelEntry
	seen := map[string]bool{}
	for _, m := range in.Models {
		up := strings.TrimSpace(m.Upstream)
		if up == "" || len(up) > 200 || strings.ContainsAny(up, " \t\r\n") {
			return State{}, bad("model %q: a provider's model name, without spaces", m.Upstream)
		}
		if seen[up] {
			continue
		}
		seen[up] = true
		if prev, ok := byUp[up]; ok {
			if l := strings.TrimSpace(m.Label); l != "" {
				prev.Label = l
			}
			ms = append(ms, prev)
			continue
		}
		cw, mt := m.ContextWindow, m.MaxTokens
		if cw <= 0 {
			cw = 131072
		}
		if mt <= 0 {
			mt = 8192
		}
		ms = append(ms, pi.ModelEntry{ID: modelID(up, taken), Label: firstNonEmpty(strings.TrimSpace(m.Label), up), Upstream: up, ContextWindow: cw, MaxTokens: mt})
	}

	next := c
	next.OpenAI = append(contour.OpenAIList(nil), c.OpenAI...)
	if pre.Kind == KindGigaChat {
		if !slices.Contains(scopes, in.Scope) {
			return State{}, bad("the GigaChat scope is one of %s", strings.Join(scopes, ", "))
		}
		g := &contour.GigaChatConfig{Scope: in.Scope, Models: ms}
		if c.GigaChat != nil {
			g.CAFile, g.BaseURL, g.OAuthURL = c.GigaChat.CAFile, c.GigaChat.BaseURL, c.GigaChat.OAuthURL
		}
		next.GigaChat = g
		if next.Provider == "" {
			next.Provider = KindGigaChat
		}
	} else {
		blk := openAIByID(c, in.ID)
		var o contour.OpenAIConfig
		if blk != nil {
			o = *blk
		} else {
			o = contour.OpenAIConfig{ID: in.ID, Headers: pre.Headers, Quirks: pre.Quirks}
		}
		o.Label, o.BaseURL, o.KeyEnv, o.NoKey, o.Jurisdiction, o.Models = label, base, keyEnv, false, jur, ms
		if blk == nil {
			next.OpenAI = append(next.OpenAI, &o)
		} else {
			for i, b := range next.OpenAI {
				if b.ID == in.ID {
					next.OpenAI[i] = &o
				}
			}
		}
		if next.Provider == "" {
			next.Provider = KindOpenAI
		}
	}
	if in.MakeDefault {
		next = makeDefault(next, in.ID, "")
	}
	if err := e.write(raw, next); err != nil {
		return State{}, err
	}
	if in.Key != nil {
		if err := e.storeKey(keyEnv, strings.TrimSpace(*in.Key)); err != nil {
			return State{}, err
		}
	}
	nc, nraw, err := e.load()
	if err != nil {
		return State{}, err
	}
	return e.state(nc, nraw), nil
}

// makeDefault puts a provider first (and a model first in it, when model != "").
func makeDefault(c contour.Config, id, model string) contour.Config {
	if id == contour.GigaChatID && c.GigaChat != nil {
		c.Provider = KindGigaChat
		if model != "" {
			c.GigaChat.Models = modelFirst(c.GigaChat.Models, model)
		}
		return c
	}
	for i, o := range c.OpenAI {
		if o.ID == id {
			list := append(contour.OpenAIList{o}, append(append(contour.OpenAIList(nil), c.OpenAI[:i]...), c.OpenAI[i+1:]...)...)
			c.OpenAI = list
			c.Provider = KindOpenAI
			if model != "" {
				o.Models = modelFirst(o.Models, model)
			}
		}
	}
	return c
}

func modelFirst(ms []pi.ModelEntry, id string) []pi.ModelEntry {
	for i, m := range ms {
		if m.ID == id {
			out := append([]pi.ModelEntry{m}, append(append([]pi.ModelEntry(nil), ms[:i]...), ms[i+1:]...)...)
			return out
		}
	}
	return ms
}

// SetDefault makes a provider and one of its models the default of new chats ("" model: its first model).
func (e *Editor) SetDefault(provider, model string) (State, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	c, raw, err := e.load()
	if err != nil {
		return State{}, err
	}
	if why := editable(c, raw); why != "" {
		return State{}, refused("%s", why)
	}
	found := false
	for _, p := range e.state(c, raw).Providers {
		if p.ID == provider {
			if model == "" && len(p.Models) > 0 {
				model = p.Models[0].ID
			}
			for _, m := range p.Models {
				found = found || m.ID == model
			}
		}
	}
	if !found {
		return State{}, bad("no model %s/%s", provider, model)
	}
	if err := e.write(raw, makeDefault(c, provider, model)); err != nil {
		return State{}, err
	}
	nc, nraw, err := e.load()
	if err != nil {
		return State{}, err
	}
	return e.state(nc, nraw), nil
}

// Remove drops a provider and its stored key (when no other provider uses the same key name). The last provider
// stays: Pi needs one.
func (e *Editor) Remove(id string) (State, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	c, raw, err := e.load()
	if err != nil {
		return State{}, err
	}
	if why := editable(c, raw); why != "" {
		return State{}, refused("%s", why)
	}
	ids := c.ProviderIDs()
	if !slices.Contains(ids, id) {
		return State{}, &Error{Status: 404, Message: "no provider " + id}
	}
	if len(ids) == 1 {
		return State{}, refused("Pi needs at least one provider: add another before removing %s", id)
	}
	next := c
	var keyEnv string
	if id == contour.GigaChatID && c.GigaChat != nil {
		next.GigaChat, keyEnv = nil, contour.EnvGigaChatKey
		next.Provider = KindOpenAI
	} else {
		next.OpenAI = nil
		for _, o := range c.OpenAI {
			if o.ID == id {
				keyEnv = o.KeyEnv
				continue
			}
			next.OpenAI = append(next.OpenAI, o)
		}
		if len(next.OpenAI) == 0 {
			next.Provider = KindGigaChat
		}
	}
	if err := e.write(raw, next); err != nil {
		return State{}, err
	}
	used := false
	for _, o := range next.OpenAI {
		used = used || o.KeyEnv == keyEnv
	}
	if keyEnv != "" && !used && !(keyEnv == contour.EnvGigaChatKey && next.GigaChat != nil) {
		if err := os.Remove(filepath.Join(e.CredDir, keyEnv)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return State{}, err
		}
		e.Creds.Set(keyEnv, "", "")
	}
	nc, nraw, err := e.load()
	if err != nil {
		return State{}, err
	}
	return e.state(nc, nraw), nil
}

// write validates the new contour (the same Parse the server runs at start) and replaces the file, the old one kept
// as contour.json.prev.
func (e *Editor) write(old []byte, c contour.Config) error {
	raw, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	if _, err := contour.Parse(raw, "contour.json"); err != nil {
		return bad("%v", err)
	}
	if old != nil && !bytes.Equal(old, raw) {
		if err := privfile.Write(e.File+".prev", old); err != nil {
			return err
		}
		e.own(e.File + ".prev")
	}
	if err := privfile.Write(e.File, raw); err != nil {
		return err
	}
	e.own(e.File)
	return nil
}

func (e *Editor) own(path string) {
	if e.Own != nil {
		_ = e.Own(path)
	}
}

func (e *Editor) storeKey(name, value string) error {
	if err := os.MkdirAll(e.CredDir, 0o700); err != nil {
		return err
	}
	if err := credentials.Write(e.CredDir, name, value, -1, -1); err != nil {
		return err
	}
	path := filepath.Join(e.CredDir, name)
	e.own(path)
	e.Creds.Set(name, value, path)
	return nil
}

// Apply restarts the server when the saved contour differs from the running one; false = nothing to apply.
func (e *Editor) Apply() (bool, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	raw, err := os.ReadFile(e.File)
	if err != nil {
		return false, err
	}
	if bytes.Equal(raw, e.running) {
		return false, nil
	}
	if _, err := contour.Parse(raw, "contour.json"); err != nil {
		return false, refused("%v", err)
	}
	if e.Restart == nil {
		return false, refused("this server cannot restart itself; restart it to apply the providers")
	}
	e.Restart()
	return true, nil
}
