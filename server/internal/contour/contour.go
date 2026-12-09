// Package contour is the server's jurisdiction contour (ADR 0002): which coding-agent runtime serves it and, for Pi,
// which model provider. EU and US servers run the Cursor SDK (no contour file needed); an RU server runs Pi with
// GigaChat or Yandex AI Studio. The config holds no secret: the provider keys come from the server's environment
// (VIBECHAT_YANDEX_API_KEY, VIBECHAT_GIGACHAT_AUTH_KEY) and are read per request by the host-side provider gateway.
package contour

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"

	"github.com/buildytech/vibechat-desktop/server/internal/codingagent"
	"github.com/buildytech/vibechat-desktop/server/internal/codingagent/pi"
	"github.com/buildytech/vibechat-desktop/server/internal/providergw"
)

// Environment variables of the provider credentials and of the config file.
const (
	EnvYandexKey   = "VIBECHAT_YANDEX_API_KEY"
	EnvGigaChatKey = "VIBECHAT_GIGACHAT_AUTH_KEY"
	EnvFile        = "VIBECHAT_CONTOUR_FILE"
	EnvPiDir       = "VIBECHAT_PI_DIR"
	EnvPiNode      = "VIBECHAT_PI_NODE"
)

// Config is contour.json.
type Config struct {
	// Contour is a label for logs and doctor ("ru", "eu", "us").
	Contour string `json:"contour,omitempty"`
	// Runtime serves new chats until the owner picks another default in Settings: "cursor-sdk" (default) or "pi".
	// Existing chats keep the runtime they started with.
	Runtime string `json:"runtime,omitempty"`
	// Runtimes are all the runtimes this server may run (the edition's list); the owner enables them in Settings.
	// Empty means just Runtime. Additive: a contour without it behaves as before.
	Runtimes []string        `json:"runtimes,omitempty"`
	Provider string          `json:"provider,omitempty"` // pi: "yandex", "gigachat" or "openai" (any OpenAI-compatible endpoint)
	Pi       PiConfig        `json:"pi,omitempty"`
	Yandex   *YandexConfig   `json:"yandex,omitempty"`
	GigaChat *GigaChatConfig `json:"gigachat,omitempty"`
	// OpenAI is one provider block or a list of them; the first is the default, the menu follows the list.
	OpenAI OpenAIList `json:"openai,omitempty"`
}

// OpenAIList is the "openai" key: one block, or an array of blocks when the contour offers models of several
// OpenAI-compatible providers (Cloud.ru first, OpenRouter second).
type OpenAIList []*OpenAIConfig

func (l *OpenAIList) UnmarshalJSON(raw []byte) error {
	raw = bytes.TrimSpace(raw)
	if len(raw) > 0 && raw[0] == '[' {
		var many []*OpenAIConfig
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&many); err != nil {
			return err
		}
		*l = many
		return nil
	}
	var one OpenAIConfig
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&one); err != nil {
		return err
	}
	*l = OpenAIList{&one}
	return nil
}

// OpenAIConfig is any OpenAI-compatible provider (gpt-oss-120b on a Russian cloud, a vLLM gateway, ...) described by
// data: a new provider is one block here, no code. The key is the environment variable named by keyEnv.
type OpenAIConfig struct {
	// ID is the provider id of the Studio's model menu ("gptoss" gives "gptoss/<model id>"): [a-z][a-z0-9-]*.
	ID    string `json:"id"`
	Label string `json:"label,omitempty"` // "gpt-oss-120b (Selectel)"
	// BaseURL is the endpoint up to /chat/completions: https://host/v1.
	BaseURL string `json:"baseUrl"`
	// KeyEnv names the environment variable with the API key: VIBECHAT_<NAME>_KEY. Empty with noKey: a keyless endpoint.
	KeyEnv string `json:"keyEnv,omitempty"`
	NoKey  bool   `json:"noKey,omitempty"`
	// Auth says how the key is presented (default "Authorization: Bearer <key>"; scheme "none" = the bare key).
	Auth *AuthConfig `json:"auth,omitempty"`
	// Headers are fixed extra headers (no secrets).
	Headers map[string]string `json:"headers,omitempty"`
	// Quirks are the provider's known deviations the gateway irons out.
	Quirks QuirkConfig `json:"quirks,omitempty"`
	// Body presets request fields the provider takes beyond the OpenAI ones, e.g. {"provider":{"sort":"price"}}. A field
	// the agent's request already has wins; model, messages, tools, stream and the token limits cannot be preset.
	Body map[string]json.RawMessage `json:"body,omitempty"`
	// Compat overrides single keys of Pi's models.json compat block (supportsDeveloperRole, maxTokensField, ...).
	Compat map[string]any `json:"compat,omitempty"`
	// CAFile is an extra CA bundle (PEM) for a provider behind a private or Russian trusted root.
	CAFile string `json:"caFile,omitempty"`
	// Jurisdiction is where the provider processes requests (ru, eu, us, global; from the edition or the Providers
	// editor). The ru contour refuses any other than ru; empty is not checked (files written before 0.2.47).
	Jurisdiction string          `json:"jurisdiction,omitempty"`
	Models       []pi.ModelEntry `json:"models"`
}

// AuthConfig is the credential header of an OpenAI-compatible provider.
type AuthConfig struct {
	Header string `json:"header,omitempty"` // default Authorization
	Scheme string `json:"scheme,omitempty"` // default Bearer; Api-Key; none
}

// QuirkConfig lists the provider deviations the gateway handles.
type QuirkConfig struct {
	// UniqueToolCallIds: the provider answers tool calls with a non-unique id (Yandex: the function name); the gateway
	// makes them unique and maps them back.
	UniqueToolCallIds bool `json:"uniqueToolCallIds,omitempty"`
	// EchoFields lists message fields outside the OpenAI format that the provider returns with a tool call and wants
	// back on the next request (Cloud.ru GigaChat: ["tool_state_id"]). The gateway carries them inside the tool-call ids.
	EchoFields []string `json:"echoFields,omitempty"`
}

// PiConfig locates the runtime: the Node binary and the folder fetch-pi installed Pi into.
type PiConfig struct {
	Node string `json:"node,omitempty"` // "" = VIBECHAT_PI_NODE, else node on PATH
	Dir  string `json:"dir,omitempty"`  // "" = VIBECHAT_PI_DIR
}

// YandexConfig is Yandex AI Studio (OpenAI-compatible, pass-through).
type YandexConfig struct {
	// FolderID is the Yandex Cloud folder (sent as OpenAI-Project; "{folder}" in a model's upstream name).
	FolderID string `json:"folderId"`
	BaseURL  string `json:"baseUrl,omitempty"`
	// KeepLogging does not send x-data-logging-enabled: false (provider-side request logging stays on).
	KeepLogging bool            `json:"keepLogging,omitempty"`
	Models      []pi.ModelEntry `json:"models"`
}

// GigaChatConfig is GigaChat (translated: tools <-> functions).
type GigaChatConfig struct {
	Scope    string          `json:"scope"`            // GIGACHAT_API_PERS, GIGACHAT_API_B2B, GIGACHAT_API_CORP
	CAFile   string          `json:"caFile,omitempty"` // the Russian trusted root CA bundle (PEM)
	BaseURL  string          `json:"baseUrl,omitempty"`
	OAuthURL string          `json:"oauthUrl,omitempty"`
	Models   []pi.ModelEntry `json:"models"`
}

var (
	folderPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	providerID    = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	keyEnvName    = regexp.MustCompile(`^VIBECHAT_[A-Z0-9_]{1,48}_KEY$`)
	scopes        = map[string]bool{"GIGACHAT_API_PERS": true, "GIGACHAT_API_B2B": true, "GIGACHAT_API_CORP": true}
)

// Load reads the contour file. A missing file is not an error: it is the default contour (Cursor SDK, as before).
// The file is strict: unknown fields (a key typed into it, a typo) are errors, never ignored.
func Load(path string) (Config, error) {
	if path == "" {
		return Config{}, nil
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return Config{}, nil
	}
	if err != nil {
		return Config{}, err
	}
	return Parse(raw, path)
}

// Parse validates a contour document (name is for messages).
func Parse(raw []byte, name string) (Config, error) {
	var c Config
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return Config{}, fmt.Errorf("%s: %v (the file holds no keys; provider keys are environment variables)", name, err)
	}
	if err := c.Validate(); err != nil {
		return Config{}, fmt.Errorf("%s: %v", name, err)
	}
	return c, nil
}

// RuntimeID is the default runtime of new chats (before the owner's choice in Settings).
func (c Config) RuntimeID() string {
	if c.Runtime == "" {
		if len(c.Runtimes) > 0 {
			return c.Runtimes[0]
		}
		return codingagent.RuntimeCursorSDK
	}
	return c.Runtime
}

// Allowed lists the runtimes this server may run, the default first, without repeats.
func (c Config) Allowed() []string {
	out := []string{c.RuntimeID()}
	for _, r := range c.Runtimes {
		if r != out[0] {
			dup := false
			for _, o := range out {
				dup = dup || o == r
			}
			if !dup {
				out = append(out, r)
			}
		}
	}
	return out
}

// Allows reports whether the runtime may run on this server.
func (c Config) Allows(runtime string) bool {
	for _, r := range c.Allowed() {
		if r == runtime {
			return true
		}
	}
	return false
}

// UsesPi reports whether this contour may run Pi (and so needs a provider).
func (c Config) UsesPi() bool { return c.Allows(codingagent.RuntimePi) }

// Validate checks the config; it never touches the environment or the disk.
func (c Config) Validate() error {
	seen := map[string]bool{}
	for _, r := range c.Runtimes {
		if r != codingagent.RuntimeCursorSDK && r != codingagent.RuntimePi {
			return fmt.Errorf(`unknown runtime %q in "runtimes" (cursor-sdk or pi)`, r)
		}
		if seen[r] {
			return fmt.Errorf(`runtime %q is listed twice in "runtimes"`, r)
		}
		seen[r] = true
	}
	if c.Runtime != "" && c.Runtime != codingagent.RuntimeCursorSDK && c.Runtime != codingagent.RuntimePi {
		return fmt.Errorf(`unknown runtime %q (cursor-sdk or pi)`, c.Runtime)
	}
	if len(c.Runtimes) > 0 && !seen[c.RuntimeID()] {
		return fmt.Errorf(`default runtime %q is not in "runtimes"`, c.RuntimeID())
	}
	if !c.UsesPi() {
		if c.Provider != "" || c.Yandex != nil || c.GigaChat != nil || len(c.OpenAI) > 0 {
			return errors.New(`runtime "cursor-sdk" takes no provider: remove "provider", "yandex", "gigachat" and "openai", or allow runtime "pi"`)
		}
		return nil
	}
	switch c.Provider {
	case "yandex":
		y := c.Yandex
		if y == nil {
			return errors.New(`provider "yandex" needs a "yandex" block`)
		}
		if c.GigaChat != nil || len(c.OpenAI) > 0 {
			return errors.New(`one provider only: remove the other provider blocks (egress is opened for the chosen provider alone)`)
		}
		if !folderPattern.MatchString(y.FolderID) {
			return errors.New(`yandex.folderId is the Yandex Cloud folder id (letters, digits, - and _)`)
		}
		if err := checkURL("yandex.baseUrl", y.BaseURL); err != nil {
			return err
		}
		return pi.ValidateModels(y.Models)
	case "gigachat":
		g := c.GigaChat
		if g == nil {
			return errors.New(`provider "gigachat" needs a "gigachat" block`)
		}
		if c.Yandex != nil {
			return errors.New(`one provider only: remove the "yandex" block (GigaChat combines with "openai" blocks only)`)
		}
		if err := c.validateOpenAI(); err != nil {
			return err
		}
		if !scopes[g.Scope] {
			return errors.New(`gigachat.scope must be GIGACHAT_API_PERS, GIGACHAT_API_B2B or GIGACHAT_API_CORP`)
		}
		if err := checkURL("gigachat.baseUrl", g.BaseURL); err != nil {
			return err
		}
		if err := checkURL("gigachat.oauthUrl", g.OAuthURL); err != nil {
			return err
		}
		return pi.ValidateModels(g.Models)
	case "openai":
		if len(c.OpenAI) == 0 {
			return errors.New(`provider "openai" needs an "openai" block`)
		}
		if c.Yandex != nil {
			return errors.New(`one provider only: remove the "yandex" block (OpenAI-compatible blocks combine with "gigachat" only)`)
		}
		if err := c.validateOpenAI(); err != nil {
			return err
		}
		if g := c.GigaChat; g != nil {
			if !scopes[g.Scope] {
				return errors.New(`gigachat.scope must be GIGACHAT_API_PERS, GIGACHAT_API_B2B or GIGACHAT_API_CORP`)
			}
			if err := checkURL("gigachat.baseUrl", g.BaseURL); err != nil {
				return err
			}
			if err := checkURL("gigachat.oauthUrl", g.OAuthURL); err != nil {
				return err
			}
			return pi.ValidateModels(g.Models)
		}
		return nil
	case "":
		return errors.New(`runtime "pi" needs "provider": "yandex", "gigachat" or "openai"`)
	}
	return fmt.Errorf(`unknown provider %q (yandex, gigachat or openai)`, c.Provider)
}

// validateOpenAI checks the "openai" blocks and that every provider and model id is unique across all the providers
// (a "gigachat" block is the provider "gigachat").
func (c Config) validateOpenAI() error {
	ids, models := map[string]bool{}, map[string]string{}
	if c.GigaChat != nil {
		ids[GigaChatID] = true
		for _, m := range c.GigaChat.Models {
			models[m.ID] = GigaChatID
		}
	}
	for _, o := range c.OpenAI {
		if o == nil {
			return errors.New(`openai: an empty provider block`)
		}
		if err := o.validate(); err != nil {
			return err
		}
		if ids[o.ID] {
			if o.ID == GigaChatID {
				return errors.New(`openai.id "gigachat" is the id of the "gigachat" block: pick another id`)
			}
			return fmt.Errorf("openai.id %q is listed twice", o.ID)
		}
		ids[o.ID] = true
		if c.Contour == "ru" && o.Jurisdiction != "" && o.Jurisdiction != "ru" {
			return fmt.Errorf("openai %s: jurisdiction %q is outside the ru contour (providers of the ru jurisdiction only)", o.ID, o.Jurisdiction)
		}
		for _, m := range o.Models {
			if other, dup := models[m.ID]; dup {
				return fmt.Errorf("model id %q is in both %s and %s: ids are unique across the providers", m.ID, other, o.ID)
			}
			models[m.ID] = o.ID
		}
	}
	return nil
}

// GigaChatID is the provider id of the "gigachat" block in the model menu.
const GigaChatID = "gigachat"

func (o *OpenAIConfig) validate() error {
	if !providerID.MatchString(o.ID) {
		return errors.New(`openai.id: lower-case letters, digits and '-', starting with a letter`)
	}
	if o.BaseURL == "" {
		return errors.New(`openai.baseUrl is required (https://host/v1)`)
	}
	if err := checkURL("openai.baseUrl", o.BaseURL); err != nil {
		return err
	}
	switch {
	case o.NoKey && o.KeyEnv != "":
		return errors.New(`openai: "noKey" and "keyEnv" exclude each other`)
	case !o.NoKey && !keyEnvName.MatchString(o.KeyEnv):
		return errors.New(`openai.keyEnv names the environment variable of the key and must look like VIBECHAT_<NAME>_KEY`)
	}
	if o.Auth != nil {
		if err := providergw.ValidateAuth(o.Auth.Header, o.Auth.Scheme); err != nil {
			return fmt.Errorf("openai.auth: %v", err)
		}
		if o.NoKey {
			return errors.New(`openai: "auth" makes no sense with "noKey"`)
		}
	}
	if err := providergw.ValidateHeaders(o.Headers); err != nil {
		return fmt.Errorf("openai.headers: %v", err)
	}
	if err := providergw.ValidateEchoFields(o.Quirks.EchoFields); err != nil {
		return fmt.Errorf("openai.quirks: %v", err)
	}
	if err := providergw.ValidateExtraBody(o.Body); err != nil {
		return fmt.Errorf("openai.body: %v", err)
	}
	if err := pi.ValidateCompat(o.Compat); err != nil {
		return fmt.Errorf("openai.compat: %v", err)
	}
	return pi.ValidateModels(o.Models)
}

// ProviderName is the provider id of the model menu: the preset's name, or the id of the (first) "openai" block, the
// default provider.
func (c Config) ProviderName() string {
	if ids := c.ProviderIDs(); len(ids) > 0 {
		return ids[0]
	}
	return c.Provider
}

// multi: the menu has models of more than one provider (they carry their provider id).
func (c Config) multi() bool { return len(c.ProviderIDs()) > 1 }

// ProviderIDs are all the provider ids of the menu, default first.
func (c Config) ProviderIDs() []string {
	switch c.Provider {
	case "openai", "gigachat":
		ids := make([]string, 0, len(c.OpenAI)+1)
		if c.GigaChat != nil && c.Provider == "gigachat" {
			ids = append(ids, GigaChatID)
		}
		for _, o := range c.OpenAI {
			ids = append(ids, o.ID)
		}
		if c.GigaChat != nil && c.Provider == "openai" {
			ids = append(ids, GigaChatID)
		}
		return ids
	}
	return []string{c.Provider}
}

// Compat is the models.json compat overrides of the provider (a contour with several providers carries them per model).
func (c Config) Compat() map[string]any {
	if c.Provider == "openai" && len(c.OpenAI) == 1 && c.GigaChat == nil {
		return c.OpenAI[0].Compat
	}
	return nil
}

// checkURL: an override must be https (a loopback http URL is allowed for tests and local stubs).
func checkURL(field, raw string) error {
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return fmt.Errorf("%s: not a URL", field)
	}
	if u.Scheme == "https" {
		return nil
	}
	if u.Scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost") {
		return nil
	}
	return fmt.Errorf("%s must be https", field)
}

// Env is what Build needs from the process.
type Env struct {
	Getenv   func(string) string
	LookPath pi.LookPath
	DataDir  string
	Log      func(string)
	// WrapTransport (a test seam) wraps the HTTP transport of the OpenAI-compatible providers, e.g. to record bodies.
	WrapTransport func(http.RoundTripper) http.RoundTripper
}

// Provider builds the chosen provider with its credential read from the environment per call (nothing is stored).
func (c Config) BuildProvider(env Env) (providergw.Provider, []pi.ModelEntry, error) {
	getenv := env.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	switch c.Provider {
	case "yandex":
		y := c.Yandex
		client, err := providergw.NewClient(hostsOf(&providergw.Yandex{BaseURL: y.BaseURL}), "")
		if err != nil {
			return nil, nil, err
		}
		prov := &providergw.Yandex{BaseURL: y.BaseURL, FolderID: y.FolderID, KeepLogging: y.KeepLogging, Client: client,
			Key: func() string { return strings.TrimSpace(getenv(EnvYandexKey)) }}
		models, ids := resolve(y.Models, y.FolderID)
		return providergw.WithModels(prov, ids), models, nil
	case "gigachat", "openai":
		multi := c.multi()
		var parts []providergw.Part
		var all []pi.ModelEntry
		for _, id := range c.ProviderIDs() {
			var prov providergw.Provider
			var models []pi.ModelEntry
			var ids map[string]string
			if id == GigaChatID && c.GigaChat != nil {
				g := c.GigaChat
				p, err := g.build(getenv)
				if err != nil {
					return nil, nil, err
				}
				prov = p
				models, ids = resolve(g.Models, "")
				if multi {
					for i := range models {
						models[i].Provider = GigaChatID
					}
				}
			} else {
				o := c.openAIByID(id)
				p, err := o.build(getenv, env.WrapTransport)
				if err != nil {
					return nil, nil, err
				}
				prov = p
				models, ids = resolve(o.Models, "")
				for i := range models {
					models[i].Provider = o.ID
					if multi {
						models[i].Compat = o.Compat
					}
				}
			}
			if !multi {
				return providergw.WithModels(prov, ids), models, nil
			}
			parts = append(parts, providergw.Part{Provider: prov, Models: ids})
			all = append(all, models...)
		}
		routed, err := providergw.Route(parts...)
		if err != nil {
			return nil, nil, err
		}
		return routed, all, nil
	}
	return nil, nil, fmt.Errorf("unknown provider %q", c.Provider)
}

func (c Config) openAIByID(id string) *OpenAIConfig {
	for _, o := range c.OpenAI {
		if o.ID == id {
			return o
		}
	}
	return nil
}

// build is the GigaChat provider; an empty caFile is the built-in Russian Trusted Root CA (GigaChat's certificates
// chain to it).
func (g *GigaChatConfig) build(getenv func(string) string) (*providergw.GigaChat, error) {
	prov0 := &providergw.GigaChat{BaseURL: g.BaseURL, Tokens: &providergw.GigaTokens{URL: g.OAuthURL}}
	ca := g.CAFile
	if ca == "" {
		ca = providergw.BuiltinRussianCA
	}
	client, err := providergw.NewClient(prov0.Hosts(), ca)
	if err != nil {
		return nil, err
	}
	tokens := &providergw.GigaTokens{Scope: g.Scope, URL: g.OAuthURL, Client: client,
		AuthKey: func() string { return strings.TrimSpace(getenv(EnvGigaChatKey)) }}
	return &providergw.GigaChat{BaseURL: g.BaseURL, Tokens: tokens, Client: client}, nil
}

// build is the provider of one "openai" block, its credential read from the environment per call.
func (o *OpenAIConfig) build(getenv func(string) string, wrap func(http.RoundTripper) http.RoundTripper) (*providergw.OpenAICompat, error) {
	client, err := providergw.NewClient((&providergw.OpenAICompat{BaseURL: o.BaseURL}).Hosts(), o.CAFile)
	if err != nil {
		return nil, err
	}
	if wrap != nil {
		client.Transport = wrap(client.Transport)
	}
	prov := &providergw.OpenAICompat{ID: o.ID, BaseURL: o.BaseURL, NoKey: o.NoKey, Headers: o.Headers,
		UniqueToolCallIDs: o.Quirks.UniqueToolCallIds, EchoFields: o.Quirks.EchoFields, ExtraBody: o.Body, Client: client,
		Key: func() string { return strings.TrimSpace(getenv(o.KeyEnv)) }}
	if o.Auth != nil {
		prov.AuthHeader, prov.AuthScheme = o.Auth.Header, o.Auth.Scheme
	}
	return prov, nil
}

func hostsOf(p providergw.Provider) []string { return p.Hosts() }

// resolve fills the upstream names: "" = the id, "{folder}" = the Yandex folder.
func resolve(ms []pi.ModelEntry, folder string) ([]pi.ModelEntry, map[string]string) {
	out := make([]pi.ModelEntry, len(ms))
	ids := make(map[string]string, len(ms))
	for i, m := range ms {
		up := m.Upstream
		if up == "" {
			up = m.ID
		}
		up = strings.ReplaceAll(up, "{folder}", folder)
		m.Upstream = up
		out[i] = m
		ids[m.ID] = up
	}
	return out, ids
}

// EgressHosts are the hostnames the contour's agent traffic may reach: the chosen provider's, nothing else. The server
// opens exactly these in its network policy (`vibechat-server egress-domains`).
func (c Config) EgressHosts() ([]string, error) {
	if !c.UsesPi() {
		return nil, nil
	}
	prov, _, err := c.BuildProvider(Env{Getenv: func(string) string { return "" }})
	if err != nil {
		return nil, err
	}
	return prov.Hosts(), nil
}

// EgressTargets are EgressHosts with the port when it is not 443 ("ngw.devices.sberbank.ru:9443", GigaChat's OAuth):
// the lines of the host's egress allowlist (`vibechat-server egress-domains`).
func (c Config) EgressTargets() ([]string, error) {
	hosts, err := c.EgressHosts()
	if err != nil || len(hosts) == 0 {
		return hosts, err
	}
	ports := map[string]string{}
	add := func(raw string) {
		if u, err := url.Parse(raw); err == nil && u.Hostname() != "" && u.Port() != "" && u.Port() != "443" {
			ports[u.Hostname()] = u.Port()
		}
	}
	if g := c.GigaChat; g != nil {
		add(firstNonEmpty(g.BaseURL, providergw.GigaChatBaseURL))
		add(firstNonEmpty(g.OAuthURL, providergw.GigaChatOAuthURL))
	}
	for _, o := range c.OpenAI {
		add(o.BaseURL)
	}
	if y := c.Yandex; y != nil {
		add(y.BaseURL)
	}
	out := make([]string, 0, len(hosts))
	for _, h := range hosts {
		if p, ok := ports[h]; ok {
			out = append(out, h+":"+p)
		} else {
			out = append(out, h)
		}
	}
	return out, nil
}

// ProviderKeySet answers, per provider id of the menu, whether its credential is set in the environment (a provider
// that needs no key always is). It reads the environment per call, nothing is stored.
func (c Config) ProviderKeySet(getenv func(string) string) func(provider string) bool {
	if getenv == nil {
		getenv = os.Getenv
	}
	set := func(name string) bool { return strings.TrimSpace(getenv(name)) != "" }
	return func(provider string) bool {
		switch c.Provider {
		case "yandex":
			return set(EnvYandexKey)
		case "gigachat", "openai":
			if provider == GigaChatID && c.GigaChat != nil {
				return set(EnvGigaChatKey)
			}
			for _, o := range c.OpenAI {
				if o.ID == provider {
					return o.NoKey || set(o.KeyEnv)
				}
			}
		}
		return false
	}
}

// Build is the Pi adapter of this contour. A broken config is an error (the server does not start); a missing Node,
// Pi, bwrap or key is not: the adapter reports it through Ready and the agent stays off.
func Build(c Config, env Env) (*pi.Adapter, error) {
	if !c.UsesPi() {
		return nil, errors.New("this contour does not run Pi")
	}
	if err := c.Validate(); err != nil {
		return nil, err
	}
	getenv := env.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	prov, models, err := c.BuildProvider(env)
	if err != nil {
		return nil, err
	}
	node, dir := c.Pi.Node, c.Pi.Dir
	if node == "" {
		node = getenv(EnvPiNode)
	}
	if dir == "" {
		dir = getenv(EnvPiDir)
	}
	install, locErr := pi.Locate(pi.PinnedLock(), node, dir, env.LookPath)
	label := "Pi · " + map[string]string{"yandex": "Yandex AI Studio", "gigachat": "GigaChat"}[c.Provider]
	if c.Provider == "openai" || (c.Provider == "gigachat" && len(c.OpenAI) > 0) {
		names := make([]string, 0, len(c.OpenAI)+1)
		for _, id := range c.ProviderIDs() {
			if id == GigaChatID && c.GigaChat != nil {
				names = append(names, "GigaChat")
			} else if o := c.openAIByID(id); o != nil {
				names = append(names, firstNonEmpty(o.Label, o.ID))
			}
		}
		label = "Pi · " + strings.Join(names, " · ")
	}
	return pi.New(pi.Options{
		Label: label, Provider: c.ProviderName(), Compat: c.Compat(), DataDir: env.DataDir, Install: install, LocateErr: locErr,
		Gateway: providergw.New(prov, env.Log), Models: models, Log: env.Log, ProviderKey: c.ProviderKeySet(getenv),
	}), nil
}

func firstNonEmpty(xs ...string) string {
	for _, x := range xs {
		if x != "" {
			return x
		}
	}
	return ""
}
