package host

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os/exec"
	"sync"
	"time"

	"github.com/buildytech/vibechat-desktop/server/internal/codingagent"
	"github.com/buildytech/vibechat-desktop/server/internal/providers"
	"github.com/buildytech/vibechat-desktop/server/internal/store"
	"github.com/buildytech/vibechat-desktop/server/internal/templates"
)

// Capabilities is HostCapabilities of the seam (studio packages/agent-contract/src/host.ts).
type Capabilities struct {
	Seam         string `json:"seam"`
	Version      string `json:"version"`
	LocalFolder  bool   `json:"local_folder"`
	Worktrees    bool   `json:"worktrees"`
	PreviewLocal bool   `json:"preview_local"`
	AgentSandbox bool   `json:"agent_sandbox"`
	// AgentUnsandboxed: the agent runs without its runtime's sandbox (Cursor SDK on Windows); the Studio shows a warning.
	AgentUnsandboxed bool `json:"agent_unsandboxed"`
	Templates        bool `json:"templates"`
}

// Options configure a Host.
type Options struct {
	Seam    Seam
	Version string
	Store   *store.Store
	// Agents are the coding-agent runtimes of this server; the default one serves new chats (the owner's choice in
	// Settings > Agents, else its contour config).
	Agents *codingagent.Registry
	// AgentSettingsFile keeps the owner's Settings > Agents choices ("" = not persisted).
	AgentSettingsFile string
	Templates         []templates.Profile
	ProjectsDir       string
	// WorktreesDir holds per-session git worktrees (outside the project folder); "" turns worktrees off.
	WorktreesDir string
	// Preview runs dev servers; nil turns the preview off.
	Preview Preview
	// LookPath finds tools (exec.LookPath unless a test sets it).
	LookPath func(string) (string, error)
	// Log receives host diagnostics (never keys).
	Log func(string)

	// InstanceID is the stable id of this install in GET /host/hello ("" in the desktop app: it answers with "local").
	InstanceID string
	// PreviewPort is the preview gateway's port in hello (vibechat-server; 0 = per-project ports, the desktop app).
	PreviewPort int
	// Tickets mints window sign-in tickets (vibechat-server's auth.TokenAuth); nil = no auth (the in-process Wails
	// host), and POST /auth/ticket answers 404.
	Tickets TicketIssuer
	// Diagnostics answers GET /host/diagnostics/* (vibechat-server); nil = 501.
	Diagnostics Diagnostics
	// AdminKeyFile is where PUT /host/admin-key keeps the desktop app's admin key line, Bearer tells whether a request
	// carries the host token itself (ADR 0006); either unset = 501.
	AdminKeyFile string
	Bearer       func(*http.Request) bool
	// Updater is the on-demand official update (ADR 0007); nil = 501.
	Updater Updater
	// Managed is BuildY managed mode (ADR 0017): the PostgreSQL cluster of vibechat-server; nil = off (the routes
	// answer that it is not available).
	Managed *ManagedOptions
	// Sites is custom domains and published sites (ADR 0020, vibechat-server with a public gateway); nil = off.
	Sites *SitesOptions
	// Git is git accounts and repository binding (ADR 0021, vibechat-server); nil = off.
	Git *GitOptions
	// Providers is Settings > Agents > Pi > Providers (ADR 0026, vibechat-server); nil = the routes answer 404.
	Providers *providers.Editor
}

// TicketIssuer is auth.TokenAuth's ticket side.
type TicketIssuer interface {
	IssueTicket(r *http.Request) (string, time.Time, error)
}

// Hello is HostHello of the seam (studio packages/agent-contract/src/host.ts).
type Hello struct {
	Seam              string       `json:"seam"`
	ServerVersion     string       `json:"serverVersion"`
	InstanceID        string       `json:"instanceId"`
	Protocol          int          `json:"protocol"`
	MinClientProtocol int          `json:"minClientProtocol"`
	PreviewPort       int          `json:"previewPort,omitempty"`
	Capabilities      Capabilities `json:"capabilities"`
}

// Host is the seam of one desktop app.
type Host struct {
	opts   Options
	router *Router
	bus    *Bus
	mu     sync.Mutex
	// agentsMu orders the changes of Settings > Agents.
	agentsMu sync.Mutex
	runs     map[string]*activeRun // by session id
	setup    map[string]*projectSetup
	progress map[string]*setupProgress // what an open ZIP import is doing, by project id
	// fsMu has one lock per project for the editor's file operations (fsops.go).
	fsMu sync.Map
	// managed is the managed-mode switches in flight (managed.go).
	managed managedState
	// sites is the publishes in flight (domains.go).
	sites sitesState
	git   gitState
}

// New builds the host and registers the routes this build implements.
func New(opts Options) *Host {
	if opts.LookPath == nil {
		opts.LookPath = exec.LookPath
	}
	if opts.Log == nil {
		opts.Log = func(string) {}
	}
	h := &Host{opts: opts, router: NewRouter(opts.Seam), bus: NewBus(), runs: map[string]*activeRun{}, setup: map[string]*projectSetup{}, progress: map[string]*setupProgress{}}
	h.router.Handle("GET /host/capabilities", h.capabilities)
	h.router.Handle("GET /host/hello", h.hello)
	h.router.Handle("POST /auth/ticket", h.ticket)
	h.registerDiagnostics()
	h.registerUpdate()
	if opts.Store == nil {
		return h
	}
	h.registerAccount()
	h.registerAgentSettings()
	h.registerProviders()
	h.registerProjects()
	h.registerFiles()
	h.registerAgent()
	h.registerPreview()
	h.registerPreviewData()
	h.registerNetwork()
	h.registerSiteMode()
	h.registerManaged()
	h.registerDomains()
	h.registerGit()
	h.registerVariables()
	return h
}

// ServeHTTP answers /runtime/v1/*.
func (h *Host) ServeHTTP(w http.ResponseWriter, r *http.Request) { h.router.ServeHTTP(w, r) }

// Router exposes the route table (tests list what is still missing).
func (h *Host) Router() *Router { return h.router }

func (h *Host) hasTool(name string) bool {
	_, err := h.opts.LookPath(name)
	return err == nil
}

// Capabilities answers what this host can do now.
func (h *Host) Capabilities() Capabilities {
	c := Capabilities{Seam: h.opts.Seam.Seam, Version: h.opts.Version}
	if h.opts.Store == nil {
		return c
	}
	c.LocalFolder = true
	c.Templates = len(h.opts.Templates) > 0 && h.hasTool("git")
	c.Worktrees = h.opts.WorktreesDir != "" && h.hasTool("git")
	c.PreviewLocal = h.opts.Preview != nil && h.hasTool("bun")
	if ad := h.adapter(h.opts.Agents.Default()); ad != nil {
		c.AgentSandbox = ad.Ready() == nil
		c.AgentUnsandboxed = c.AgentSandbox && ad.Unsandboxed()
	}
	return c
}

// Hello answers who this host is and which app protocol it serves.
func (h *Host) Hello() Hello {
	id := h.opts.InstanceID
	if id == "" {
		id = "local-desktop-app"
	}
	return Hello{
		Seam: h.opts.Seam.Seam, ServerVersion: h.opts.Version, InstanceID: id,
		Protocol: h.opts.Seam.Protocol, MinClientProtocol: h.opts.Seam.MinClientProtocol,
		PreviewPort: h.opts.PreviewPort, Capabilities: h.Capabilities(),
	}
}

func (h *Host) hello(w http.ResponseWriter, _ *http.Request, _ Params) {
	WriteJSON(w, http.StatusOK, h.Hello())
}

func (h *Host) ticket(w http.ResponseWriter, r *http.Request, _ Params) {
	if h.opts.Tickets == nil {
		WriteError(w, http.StatusNotFound, "Sign-in is off: this is the desktop app's own host")
		return
	}
	t, exp, err := h.opts.Tickets.IssueTicket(r)
	if err != nil {
		WriteError(w, http.StatusUnauthorized, err.Error())
		return
	}
	WriteJSON(w, http.StatusOK, map[string]string{"ticket": t, "expiresAt": exp.UTC().Format(time.RFC3339)})
}

func (h *Host) capabilities(w http.ResponseWriter, _ *http.Request, _ Params) {
	WriteJSON(w, http.StatusOK, h.Capabilities())
}

// Close stops running agents and previews.
func (h *Host) Close() {
	h.mu.Lock()
	cancels := make([]context.CancelFunc, 0, len(h.runs))
	for _, r := range h.runs {
		r.stopped = true // the queued follow-ups must not start new runs
		cancels = append(cancels, r.cancel)
	}
	h.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
	if h.opts.Preview != nil {
		h.opts.Preview.StopAll()
	}
	if h.opts.Sites != nil && h.opts.Sites.Live != nil {
		h.opts.Sites.Live.StopAll()
	}
}

func readJSON(r *http.Request, limit int64, v any) error {
	raw, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil {
		return err
	}
	if int64(len(raw)) > limit {
		return errTooLarge
	}
	if len(raw) == 0 {
		raw = []byte("{}")
	}
	return json.Unmarshal(raw, v)
}

type hostError string

func (e hostError) Error() string { return string(e) }

const errTooLarge = hostError("request body too large")
