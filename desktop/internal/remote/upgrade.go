package remote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/buildytech/vibechat-desktop/desktop/internal/provision"
)

// UpgradeInput is the request body for POST /desktop/upgrade (start-window SSH server upgrade).
type UpgradeInput struct {
	Address    string `json:"address"`
	SSHUser    string `json:"sshUser,omitempty"`
	Password   string `json:"password,omitempty"`
	TunnelUser string `json:"tunnelUser,omitempty"`
	TargetID   string `json:"targetId,omitempty"`
}

// Upgrade is the status payload returned by GET/POST /desktop/upgrade.
type Upgrade struct {
	State              string             `json:"state"` // idle | running | done | failed
	Steps              []ProvisionStep    `json:"steps"`
	Address            string             `json:"address,omitempty"`
	HostKeyFingerprint string             `json:"hostKeyFingerprint,omitempty"`
	ServerVersion      string             `json:"serverVersion,omitempty"`
	Problem            *Problem           `json:"problem,omitempty"`
	StartedAt          int64              `json:"startedAt,omitempty"`
	Now                int64              `json:"now"`
	Log                []ProvisionLogLine `json:"log"`
}

// UpgradePath is the seam path of the start-window SSH upgrade routes.
func (m *Manager) UpgradePath() string { return m.o.Prefix + "/desktop/upgrade" }

func idleUpgrade() Upgrade {
	u := Upgrade{State: "idle", Log: []ProvisionLogLine{}}
	for _, id := range provision.UpgradeSteps {
		u.Steps = append(u.Steps, ProvisionStep{ID: id, State: provision.Pending})
	}
	return u
}

func copyUpgrade(u Upgrade) Upgrade {
	out := u
	out.Steps = append([]ProvisionStep(nil), u.Steps...)
	out.Log = append([]ProvisionLogLine{}, u.Log...)
	return out
}

// Upgrade answers the start-window SSH server upgrade progress.
func (m *Manager) Upgrade() Upgrade {
	m.mu.Lock()
	defer m.mu.Unlock()
	var u Upgrade
	if m.upgrade == nil {
		u = idleUpgrade()
	} else {
		u = copyUpgrade(*m.upgrade)
	}
	u.Now = time.Now().UnixMilli()
	return u
}

// StartUpgrade starts an in-place SSH upgrade to factory-server in the background.
// If password is empty, the app uses the saved server admin key for root when available.
func (m *Manager) StartUpgrade(in UpgradeInput) (Upgrade, bool) {
	addr := strings.TrimSpace(in.Address)
	sshUser := strings.TrimSpace(in.SSHUser)
	if sshUser == "" {
		sshUser = "root"
	}
	tunnelUser := strings.TrimSpace(in.TunnelUser)
	if tunnelUser == "" {
		tunnelUser = provision.TunnelUser
	}
	bad := func(msg string) (Upgrade, bool) {
		u := idleUpgrade()
		u.State, u.Address, u.Problem = "failed", addr, &Problem{Code: provision.ProblemBadInput, Message: msg}
		u.Now = time.Now().UnixMilli()
		return u, true
	}
	hostport, err := sshAddr(addr)
	if err != nil {
		return bad(err.Error())
	}
	if err := checkUser(sshUser); err != nil {
		return bad(err.Error())
	}
	if err := checkUser(tunnelUser); err != nil {
		return bad(err.Error())
	}
	if len(in.Password) > 1024 {
		return bad("SSH password is too long")
	}

	m.mu.Lock()
	if m.provRunning || m.edRunning || m.domRunning || m.upgRunning {
		var u Upgrade
		if m.upgrade != nil {
			u = copyUpgrade(*m.upgrade)
		} else {
			u = idleUpgrade()
		}
		m.mu.Unlock()
		u.Now = time.Now().UnixMilli()
		return u, false
	}
	u := idleUpgrade()
	u.State, u.Address, u.StartedAt = "running", addr, time.Now().UnixMilli()
	m.upgrade, m.upgRunning = &u, true
	m.mu.Unlock()

	pw := []byte(in.Password)
	o := m.provisionOptions()
	go m.runUpgrade(addr, hostport, sshUser, tunnelUser, strings.TrimSpace(in.TargetID), pw, o)
	return m.Upgrade(), true
}

func (m *Manager) setUpgradeStep(id, state, detail string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.upgrade == nil {
		return
	}
	for i := range m.upgrade.Steps {
		if s := &m.upgrade.Steps[i]; s.ID == id {
			s.State, s.Detail = state, detail
			stamp(state, &s.StartedAt, &s.EndedAt)
		}
	}
}

func (m *Manager) upgradeLog(line string) {
	m.o.Log(line)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.upgrade == nil {
		return
	}
	m.upgrade.Log = append(m.upgrade.Log, ProvisionLogLine{At: time.Now().UnixMilli(), Text: line})
	if len(m.upgrade.Log) > provisionLogMax {
		m.upgrade.Log = m.upgrade.Log[len(m.upgrade.Log)-provisionLogMax:]
	}
}

func (m *Manager) endUpgrade(serverVersion string, problem *Problem) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.upgRunning = false
	if m.upgrade == nil {
		return
	}
	if problem != nil {
		m.upgrade.State, m.upgrade.Problem = "failed", problem
		return
	}
	m.upgrade.State = "done"
	m.upgrade.ServerVersion = serverVersion
	m.problem = nil
}

func (m *Manager) upgradeTarget(targetID, addr, tunnelUser string) (*Target, string) {
	if !m.multi() {
		m.mu.Lock()
		old := m.target
		m.mu.Unlock()
		return old, ""
	}
	if targetID != "" {
		if t := m.store.Get(targetID); t != nil && t.Address == addr {
			cp := *t
			return &cp, cp.ID
		}
	}
	for _, t := range m.store.List() {
		if t.Address == addr && t.User == tunnelUser {
			cp := t
			return &cp, cp.ID
		}
	}
	for _, t := range m.store.List() {
		if t.Address == addr {
			cp := t
			return &cp, cp.ID
		}
	}
	return nil, newServerID()
}

func (m *Manager) runUpgrade(addr, hostport, sshUser, tunnelUser, targetID string, pw []byte, o ProvisionOptions) {
	defer func() {
		for i := range pw {
			pw[i] = 0
		}
	}()
	var tok atomic.Value
	tok.Store([]byte(nil))
	scrub := scrubber(func() []byte { return pw }, func() []byte { b, _ := tok.Load().([]byte); return b })
	logf := func(s string) { m.upgradeLog(scrub(s)) }
	end := func(ver string, p *Problem) {
		if p != nil {
			p.Message = scrub(p.Message)
		}
		m.endUpgrade(ver, p)
	}

	logf("remote: server upgrade of " + addr + " started")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()

	signer, err := ensureSigner(m.o.Creds)
	if err != nil {
		m.setUpgradeStep(provision.StepConnect, provision.Failed, err.Error())
		end("", &Problem{Code: provision.ProblemStepFailed, Message: err.Error()})
		return
	}

	old, id := m.upgradeTarget(targetID, addr, tunnelUser)
	if old != nil && old.User != "" {
		tunnelUser = old.User
	}
	tokenItem := m.tokenFor(id)
	var pin ssh.PublicKey
	if old != nil && old.Address == addr {
		pin, _ = parsePin(old.HostKey)
	}

	var authMethods []ssh.AuthMethod
	if sshUser == "root" {
		if adminSigner, err := m.vault().signer(addr); err == nil {
			authMethods = append(authMethods, ssh.PublicKeys(adminSigner))
		}
	}
	if len(pw) > 0 {
		password := func() (string, error) { return string(pw), nil }
		authMethods = append(authMethods,
			ssh.PasswordCallback(password),
			ssh.KeyboardInteractive(func(_, _ string, qs []string, _ []bool) ([]string, error) {
				out := make([]string, len(qs))
				for i := range qs {
					out[i] = string(pw)
				}
				return out, nil
			}),
		)
	}
	if len(authMethods) == 0 {
		msg := "enter the root password for SSH upgrade (no saved admin key for this server)"
		m.setUpgradeStep(provision.StepConnect, provision.Failed, msg)
		end("", &Problem{Code: provision.ProblemAuth, Message: msg})
		return
	}

	var sshClient *ssh.Client
	defer func() {
		if sshClient != nil {
			_ = sshClient.Close()
		}
	}()

	var serverVer string
	hooks := provision.UpgradeHooks{
		Connect: func(ctx context.Context) (provision.Runner, error) {
			var seen ssh.PublicKey
			c, err := dialSSHAuth(ctx, hostport, sshUser, authMethods, pin, &seen)
			switch {
			case errors.Is(err, ErrHostKeyChanged):
				return nil, &provision.Error{Code: provision.ProblemHostKeyChanged, Message: err.Error()}
			case err != nil && strings.Contains(err.Error(), "unable to authenticate"):
				return nil, &provision.Error{Code: provision.ProblemAuth, Message: fmt.Sprintf("SSH login failed for %s@%s: check the password or admin key", sshUser, addr)}
			case err != nil:
				return nil, &provision.Error{Code: provision.ProblemUnreachable, Message: err.Error()}
			}
			sshClient = c
			if pin == nil {
				pin = seen
				logf("remote: upgrade: pinned the host key of " + addr + ": " + ssh.FingerprintSHA256(seen))
			}
			t := &Target{ID: id, Address: addr, User: tunnelUser, HostKey: marshalPin(pin)}
			if old != nil && old.Address == addr {
				t.ProxyPort, t.Label = old.ProxyPort, old.Label
			}
			m.saveTarget(t)
			m.mu.Lock()
			if m.upgrade != nil {
				m.upgrade.HostKeyFingerprint = ssh.FingerprintSHA256(pin)
			}
			m.mu.Unlock()
			return provision.SSHRunner{Client: c}, nil
		},
		TokenGet: func() string {
			t, err := m.o.Creds.Get(tokenItem)
			if err != nil {
				return ""
			}
			tok.Store([]byte(strings.TrimSpace(t)))
			return t
		},
		TokenSet: func(t string) error {
			tok.Store([]byte(strings.TrimSpace(t)))
			return m.o.Creds.Set(tokenItem, t)
		},
		Verify: func(ctx context.Context) error {
			var seen ssh.PublicKey
			c, err := dialSSH(ctx, hostport, tunnelUser, signer, pin, &seen)
			if err != nil {
				return err
			}
			s := newSession(hostport, tunnelUser, signer, pin, c, m.o.Log)
			defer s.close()
			h, err := s.hello(ctx, m.o.Prefix)
			if err != nil {
				return fmt.Errorf("hello through the tunnel: %v", err)
			}
			serverVer = h.ServerVersion
			savedTok, err := m.o.Creds.Get(tokenItem)
			if err != nil {
				return fmt.Errorf("host token: %v", err)
			}
			if _, err := s.ticket(ctx, m.o.Prefix, strings.TrimSpace(savedTok)); err != nil {
				return err
			}
			return nil
		},
		Progress: func(step, state, detail string) { m.setUpgradeStep(step, state, scrub(detail)) },
		Log:      logf,
	}

	cfg := provision.UpgradeConfig{
		Container: o.Container,
		DebURL:    o.DebURL,
		SumsURL:   o.SumsURL,
	}
	err = provision.Upgrade(ctx, cfg, hooks)
	if err != nil {
		var pe *provision.Error
		if errors.As(err, &pe) {
			end("", &Problem{Code: pe.Code, Message: pe.Message})
		} else {
			end("", &Problem{Code: provision.ProblemStepFailed, Message: err.Error()})
		}
		logf("remote: server upgrade failed: " + err.Error())
		return
	}
	logf("remote: server upgrade of " + addr + " succeeded (factory-server " + serverVer + ")")
	end(serverVer, nil)
}

func (m *Manager) serveUpgrade(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, m.Upgrade())
	case http.MethodPost:
		var in UpgradeInput
		if err := json.NewDecoder(io.LimitReader(r.Body, 8<<10)).Decode(&in); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request: " + err.Error()})
			return
		}
		u, started := m.StartUpgrade(in)
		if !started {
			writeJSON(w, http.StatusConflict, u)
			return
		}
		writeJSON(w, http.StatusOK, u)
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "GET or POST"})
	}
}
