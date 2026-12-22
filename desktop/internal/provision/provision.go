// Package provision is the setup wizard of a user's server (level 1: the user enters the VPS address and the root
// password once in the app). Over SSH as root it runs twelve idempotent steps on a Debian 13 host; every step checks,
// acts only when the check says so, then checks again, so a second run continues where the first one stopped:
//
//	connect    root + password, the host key pinned (trust on first use; strict on the next runs)
//	preflight  Debian 13, amd64, root, systemd, memory and disk; anything else is refused
//	incus      Incus from Debian (`incus admin init --minimal`: no network listener, the app never gets the Incus API)
//	container  bridge vibechatbr0 (IPv4 only), profile vibechat (2 CPU, 4 GiB, 15 GiB, security.nesting, proxy
//	           devices 127.0.0.1:18120/18121 on the host), an unprivileged images:debian/13 container
//	server     the factory-server .deb and the pinned Bun, both sha256 checked on the host, installed in the container
//	edition    optional: the configurator's edition.json and its keys (stdin) -> `factory-server edition apply`
//	           (contour.json, keys in the data folder's credentials, the pinned Node and Pi); none: nothing to do
//	egress     Incus network ACL on vibechatbr0: egress only to the resolved IPs of Cursor, npm and Bun (GitHub
//	           releases), refreshed every 10 minutes, the names pinned in the container's /etc/hosts
//	token      `factory-server token new` in the container; the token goes to the app's keychain (Hooks), never
//	           to argv, logs or events
//	tunnel     host user vibechat-tunnel (no shell), the app's key with restrict,port-forwarding,permitopen
//	verify     a new SSH connection with the app's key and the pinned host key: hello and a ticket; snapshot
//	lockdown   sshd: no password login, root by key only (the app's admin key and the user's optional key); a systemd-run rollback timer is armed first and cancelled
//	           only after the app confirms the key login works (Hooks.Confirm)
//	domain     optional (ADR 0028): the owner's preview suffix and sites name (and a Studio name) checked in DNS,
//	           Caddy on the host with on-demand TLS, 80/443 in the inbound filter, the server's unit drop-in; none: nothing to do
//
// The root password stays in the caller's memory (Hooks.Connect); this package never sees it.
package provision

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Step ids, in order (DESKTOP_PROVISION_STEPS of the Studio contract).
const (
	StepConnect   = "connect"
	StepPreflight = "preflight"
	StepIncus     = "incus"
	StepContainer = "container"
	StepServer    = "server"
	StepEdition   = "edition"
	StepEgress    = "egress"
	StepToken     = "token"
	StepTunnel    = "tunnel"
	StepVerify    = "verify"
	StepLockdown  = "lockdown"
)

// Steps is the order of the wizard.
var Steps = []string{StepConnect, StepPreflight, StepIncus, StepContainer, StepServer, StepEdition, StepEgress, StepToken, StepTunnel, StepVerify, StepLockdown, StepDomain}

// EditionSteps are the steps of ApplyEdition on a server set up before: root by the admin key, no other step.
var EditionSteps = []string{StepConnect, StepEdition, StepEgress, StepVerify}

// Step states.
const (
	Pending = "pending"
	Running = "running"
	Done    = "done"
	Skipped = "skipped" // the check passed: nothing to do
	Failed  = "failed"
)

// Problem codes (DesktopProvisionProblemCodeSchema).
const (
	ProblemUnreachable    = "unreachable"
	ProblemAuth           = "auth"
	ProblemHostKeyChanged = "host_key_changed"
	ProblemUnsupported    = "unsupported"
	ProblemStepFailed     = "step_failed"
	ProblemNotConfirmed   = "not_confirmed"
	ProblemBadInput       = "bad_input"
	ProblemBusy           = "busy"
)

// Error is a failed run: the problem code and a message for the user (never a secret).
type Error struct {
	Step, Code, Message string
}

func (e *Error) Error() string { return e.Step + ": " + e.Message }

// Result is the exit of one command on the host. Stdout may hold a secret (the token step): it is never logged.
type Result struct {
	Stdout, Stderr []byte
	Code           int
}

// Runner runs a bash script as root on the host, stdin fed to it. A non-zero exit is a Result, not an error;
// err is the transport.
type Runner interface {
	Run(ctx context.Context, script string, stdin []byte) (Result, error)
}

// Hooks are the app's side of the wizard.
type Hooks struct {
	// Connect opens the root connection (password, host key pinned) and answers its runner.
	Connect func(ctx context.Context) (Runner, error)
	// TokenGet answers the host token in the keychain ("" if none); TokenSet stores a new one.
	TokenGet func() string
	TokenSet func(token string) error
	// Verify connects as the tunnel user with the app's key and the pinned host key: hello and a ticket.
	Verify func(ctx context.Context) error
	// Confirm, after sshd took the lockdown: the app's key login works and the root password is refused.
	Confirm func(ctx context.Context) error
	// Progress reports every state change of a step (detail never carries a secret).
	Progress func(step, state, detail string)
	// Substep reports the state changes of the substeps of a step (Substeps), optional.
	Substep func(step, sub, state string)
	Log     func(string)
}

// Config of one run.
type Config struct {
	Container string // incus instance name, default "vibechat-owner"
	// AppKey is the app's public key line for the tunnel user; RootKey an optional public key line of the user for
	// /root/.ssh/authorized_keys (installed before the lockdown); AdminKey the public line of the app's admin key for
	// root (ADR 0006: its private half is in the app's age vault), installed next to RootKey.
	AppKey, RootKey, AdminKey string
	// DebURL and SumsURL: the factory-server .deb and the SHA256SUMS listing it (checked on the host).
	DebURL, SumsURL string
	// RollbackAfter: the lockdown safety net (default 5 minutes).
	RollbackAfter time.Duration
	// Domains of the egress allowlist (default DefaultDomains).
	Domains []string
	// Edition is an edition.json of the configurator (optional) and Keys the values of the key names it lists
	// (EditionInfo.KeyNames), in memory only: they reach the server on stdin. ForceEdition applies the edition even
	// when the server has it already (Apply edition: new keys).
	Edition      []byte
	Keys         map[string]string
	ForceEdition bool
	// DomainSetup are the owner's names for Domain and HTTPS (optional; ADR 0028).
	DomainSetup *DomainSetup
}

// LatestReleaseURLs returns the stable GitHub Release URLs for the latest buildytech/factory release.
func LatestReleaseURLs() (deb, sums string) {
	const base = "https://github.com/buildytech/factory/releases/latest/download/"
	return base + "factory-server-linux-amd64.deb", base + "SHA256SUMS"
}

// Release assets of a factory-server version (empty or "latest" uses the latest published buildytech/factory release).
func ReleaseURLs(version string) (deb, sums string) {
	v := strings.TrimSpace(version)
	if v == "" || strings.EqualFold(v, "latest") {
		return LatestReleaseURLs()
	}
	base := "https://github.com/buildytech/factory/releases/download/v" + strings.TrimPrefix(v, "v") + "/"
	return base + "factory-server-linux-amd64.deb", base + "SHA256SUMS"
}

func (c *Config) defaults() error {
	if c.Container == "" {
		c.Container = "vibechat-owner"
	}
	if c.RollbackAfter <= 0 {
		c.RollbackAfter = 5 * time.Minute
	}
	if len(c.Domains) == 0 {
		c.Domains = DefaultDomains
	}
	switch {
	case !nameRe.MatchString(c.Container):
		return fmt.Errorf("%q is not an instance name", c.Container)
	case len(c.AppKey) > 8192 || len(c.RootKey) > 8192 || len(c.AdminKey) > 8192:
		return errors.New("an SSH public key line is too long")
	case !keyLineRe.MatchString(c.AppKey):
		return errors.New("the app's SSH public key is missing")
	case c.RootKey != "" && !keyLineRe.MatchString(c.RootKey):
		return errors.New("the root public key is not one OpenSSH public key line (ssh-ed25519 AAAA… or ssh-rsa AAAA…)")
	case c.AdminKey != "" && !keyLineRe.MatchString(c.AdminKey):
		return errors.New("the admin public key is not one OpenSSH public key line")
	case !urlRe.MatchString(c.DebURL) || !urlRe.MatchString(c.SumsURL):
		return errors.New("the server package URLs are not http(s) URLs")
	}
	for _, d := range c.Domains {
		if !domainRe.MatchString(d) {
			return fmt.Errorf("%q is not a domain name", d)
		}
	}
	if c.DomainSetup != nil {
		d, err := NormalizeDomainSetup(*c.DomainSetup)
		if err != nil {
			return err
		}
		c.DomainSetup = &d
	}
	return checkEditionInput(c.Edition, c.Keys)
}

// editionDefaults are the defaults and checks of ApplyEdition (no package, no keys of the app: those steps do not run).
func (c *Config) editionDefaults() error {
	if c.Container == "" {
		c.Container = "vibechat-owner"
	}
	if len(c.Domains) == 0 {
		c.Domains = DefaultDomains
	}
	if !nameRe.MatchString(c.Container) {
		return fmt.Errorf("%q is not an instance name", c.Container)
	}
	for _, d := range c.Domains {
		if !domainRe.MatchString(d) {
			return fmt.Errorf("%q is not a domain name", d)
		}
	}
	return checkEditionInput(c.Edition, c.Keys)
}

// Run runs the steps in order and stops at the first failure (an *Error).
func Run(ctx context.Context, cfg Config, h Hooks) error {
	if h.Progress == nil {
		h.Progress = func(string, string, string) {}
	}
	if h.Log == nil {
		h.Log = func(string) {}
	}
	if err := cfg.defaults(); err != nil {
		return &Error{Step: StepConnect, Code: ProblemBadInput, Message: err.Error()}
	}
	h.Progress(StepConnect, Running, "")
	r, err := h.Connect(ctx)
	if err != nil {
		var pe *Error
		if errors.As(err, &pe) {
			h.Progress(StepConnect, Failed, pe.Message)
			return pe
		}
		h.Progress(StepConnect, Failed, err.Error())
		return &Error{Step: StepConnect, Code: ProblemUnreachable, Message: err.Error()}
	}
	h.Progress(StepConnect, Done, "")
	w := &wizard{cfg: cfg, h: h, r: r}
	for _, s := range w.steps() {
		if err := w.run(ctx, s); err != nil {
			return err
		}
	}
	return nil
}

// ApplyEdition applies an edition to a server the wizard set up before (EditionSteps): Hooks.Connect opens root with
// the app's admin key; the edition step (forced), the egress allowlist with its provider hosts, and the verify step
// (doctor, the app's tunnel login, the snapshot). Nothing else on the server changes.
func ApplyEdition(ctx context.Context, cfg Config, h Hooks) error {
	if h.Progress == nil {
		h.Progress = func(string, string, string) {}
	}
	if h.Log == nil {
		h.Log = func(string) {}
	}
	if len(cfg.Edition) == 0 {
		return &Error{Step: StepConnect, Code: ProblemBadInput, Message: "no edition.json"}
	}
	cfg.ForceEdition = true
	if err := cfg.editionDefaults(); err != nil {
		return &Error{Step: StepConnect, Code: ProblemBadInput, Message: err.Error()}
	}
	h.Progress(StepConnect, Running, "")
	r, err := h.Connect(ctx)
	if err != nil {
		var pe *Error
		if errors.As(err, &pe) {
			h.Progress(StepConnect, Failed, pe.Message)
			return pe
		}
		h.Progress(StepConnect, Failed, err.Error())
		return &Error{Step: StepConnect, Code: ProblemUnreachable, Message: err.Error()}
	}
	h.Progress(StepConnect, Done, "")
	w := &wizard{cfg: cfg, h: h, r: r, stateFile: "edition-state.json"}
	for _, s := range w.steps() {
		if !slices.Contains(EditionSteps, s.id) {
			continue
		}
		if err := w.run(ctx, s); err != nil {
			return err
		}
	}
	return nil
}

// step: check (exit 0 done, exit todoExit to do, anything else an error), then apply, then check again. A step
// without apply is a check only (preflight, verify): it is done when the check passes.
type step struct {
	id    string
	check func(ctx context.Context) (bool, error)
	apply func(ctx context.Context) error
}

type wizard struct {
	releaseAPI string // tests: a fake GitHub API; "" = https://api.github.com
	cfg        Config
	h          Hooks
	r          Runner
	done       map[string]string // step → time, for state.json
	// domains is the egress allowlist of this run, once read (egressDomains); editionApplied: the edition step ran.
	domains        []string
	editionApplied bool
	// stateFile is the record of this run in StateDir: state.json for the wizard, edition.json for ApplyEdition
	// (an edition run must not replace the wizard's record with its four steps).
	stateFile string
}

func (w *wizard) finished(ctx context.Context, id string) {
	if w.done == nil {
		w.done = map[string]string{}
	}
	w.done[id] = time.Now().UTC().Format(time.RFC3339)
	w.record(ctx, w.done)
}

func (w *wizard) run(ctx context.Context, s step) error {
	w.h.Progress(s.id, Running, "")
	fail := func(err error) error {
		var pe *Error
		if !errors.As(err, &pe) {
			pe = &Error{Step: s.id, Code: ProblemStepFailed, Message: err.Error()}
		}
		pe.Step = s.id
		w.h.Progress(s.id, Failed, pe.Message)
		w.h.Log(fmt.Sprintf("provision: %s failed: %s", s.id, pe.Message))
		return pe
	}
	ok, err := s.check(ctx)
	if err != nil {
		return fail(err)
	}
	if ok && s.apply != nil {
		w.skipSubs(s.id)
		w.h.Progress(s.id, Skipped, "")
		w.h.Log("provision: " + s.id + ": already done")
		w.finished(ctx, s.id)
		return nil
	}
	if !ok {
		if s.apply == nil {
			return fail(errors.New("the check did not pass"))
		}
		if err := s.apply(ctx); err != nil {
			return fail(err)
		}
		ok, err = s.check(ctx)
		if err != nil {
			return fail(err)
		}
		if !ok {
			return fail(errors.New("done, but the check after it does not pass"))
		}
	}
	w.h.Progress(s.id, Done, "")
	w.h.Log("provision: " + s.id + ": done")
	w.finished(ctx, s.id)
	return nil
}

// todoExit is the check scripts' "not done yet"; refuseExit preflight's "not supported".
const (
	todoExit   = 3
	refuseExit = 4
)

// sh runs a script and answers an error carrying the last stderr lines on a non-zero exit.
func (w *wizard) sh(ctx context.Context, script string, stdin []byte) (Result, error) {
	res, err := w.r.Run(ctx, script, stdin)
	if err != nil {
		return res, err
	}
	if res.Code != 0 {
		return res, fmt.Errorf("exit %d: %s", res.Code, tail(res.Stderr))
	}
	return res, nil
}

// checkScript: exit 0 → done, todoExit → to do, else an error.
func (w *wizard) checkScript(ctx context.Context, script string, stdin []byte) (bool, error) {
	res, err := w.r.Run(ctx, script, stdin)
	if err != nil {
		return false, err
	}
	switch res.Code {
	case 0:
		return true, nil
	case todoExit:
		return false, nil
	}
	return false, fmt.Errorf("check exit %d: %s", res.Code, tail(res.Stderr))
}

// tail is the last lines of a command's stderr for a message (at most 600 bytes).
func tail(b []byte) string {
	var lines []string
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if !strings.HasPrefix(l, SubMarker) {
			lines = append(lines, l)
		}
	}
	if len(lines) > 6 {
		lines = lines[len(lines)-6:]
	}
	s := strings.TrimSpace(strings.Join(lines, "\n"))
	if len(s) > 600 {
		s = s[len(s)-600:]
	}
	if s == "" {
		return "no output"
	}
	return s
}
