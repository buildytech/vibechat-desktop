package remote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/buildytech/vibechat-desktop/desktop/internal/provision"
)

// EditionApply is DesktopEditionApplySchema: the progress of ApplyEdition (an edition on a server set up before).
type EditionApply struct {
	State              string             `json:"state"` // idle | running | done | failed
	Steps              []ProvisionStep    `json:"steps"`
	Address            string             `json:"address,omitempty"`
	HostKeyFingerprint string             `json:"hostKeyFingerprint,omitempty"`
	Problem            *Problem           `json:"problem,omitempty"`
	StartedAt          int64              `json:"startedAt,omitempty"`
	Now                int64              `json:"now"`
	Log                []ProvisionLogLine `json:"log"`
	Edition            string             `json:"edition,omitempty"`
	KeysMissing        []string           `json:"keysMissing,omitempty"`
}

// EditionInfo is what the app shows of an edition.json before Apply (DesktopEditionInfoSchema).
type EditionInfo struct {
	Edition  string   `json:"edition"`
	Profile  string   `json:"profile"`
	Contour  string   `json:"contour"`
	Pi       bool     `json:"pi"`
	KeyNames []string `json:"keyNames"`
}

// EditionInput is DesktopEditionInputSchema: the edition.json and the keys of its names.
type EditionInput struct {
	Edition string            `json:"edition"`
	Keys    map[string]string `json:"keys,omitempty"`
}

func (m *Manager) EditionPath() string      { return m.o.Prefix + "/desktop/edition" }
func (m *Manager) EditionParsePath() string { return m.o.Prefix + "/desktop/edition/parse" }

func (m *Manager) isEditionPath(p string) bool {
	return p == m.EditionPath() || p == m.EditionParsePath()
}

func idleEdition() EditionApply {
	e := EditionApply{State: "idle", Log: []ProvisionLogLine{}}
	for _, id := range provision.EditionSteps {
		e.Steps = append(e.Steps, ProvisionStep{ID: id, State: provision.Pending})
	}
	return e
}

func copyEdition(e EditionApply) EditionApply {
	out := e
	out.Steps = append([]ProvisionStep(nil), e.Steps...)
	out.Log = append([]ProvisionLogLine(nil), e.Log...)
	out.KeysMissing = append([]string(nil), e.KeysMissing...)
	return out
}

// Edition answers the Apply edition progress.
func (m *Manager) Edition() EditionApply {
	m.mu.Lock()
	defer m.mu.Unlock()
	var e EditionApply
	if m.edition == nil {
		e = idleEdition()
	} else {
		e = copyEdition(*m.edition)
	}
	e.Now = time.Now().UnixMilli()
	return e
}

// ParseEdition answers what an edition.json asks for (the key names), without applying it.
func (m *Manager) ParseEdition(raw string) (EditionInfo, error) {
	info, err := provision.ParseEdition([]byte(raw))
	if err != nil {
		return EditionInfo{}, err
	}
	return EditionInfo{Edition: info.Edition, Profile: info.Profile, Contour: info.Contour, Pi: info.Pi, KeyNames: info.KeyNames}, nil
}

// StartEditionApply starts ApplyEdition in the background on the saved server (root with the admin key).
func (m *Manager) StartEditionApply(in EditionInput) (EditionApply, bool, error) {
	raw := []byte(strings.TrimSpace(in.Edition))
	if len(raw) == 0 {
		return EditionApply{}, false, errors.New("no edition.json")
	}
	if err := checkEditionKeys(in.Edition, in.Keys); err != nil {
		return EditionApply{}, false, err
	}
	info, _ := provision.ParseEdition(raw)
	m.mu.Lock()
	if m.provRunning || m.edRunning || m.domRunning {
		e := copyEdition(idleEdition())
		if m.edition != nil {
			e = copyEdition(*m.edition)
		}
		m.mu.Unlock()
		e.Now = time.Now().UnixMilli()
		return e, false, nil
	}
	t := m.target
	if t == nil || t.Address == "" {
		m.mu.Unlock()
		return EditionApply{}, false, errors.New("connect to a server first")
	}
	e := idleEdition()
	e.State, e.Address, e.StartedAt, e.Edition = "running", t.Address, time.Now().UnixMilli(), info.Edition
	m.edition, m.edRunning = &e, true
	m.mu.Unlock()
	keys := map[string]string{}
	for n, v := range in.Keys {
		keys[n] = v
	}
	go m.runEdition(t, raw, keys)
	return m.Edition(), true, nil
}

func (m *Manager) setEditionStep(id, state, detail string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.edition.Steps {
		if s := &m.edition.Steps[i]; s.ID == id {
			s.State, s.Detail = state, detail
			stamp(state, &s.StartedAt, &s.EndedAt)
		}
	}
}

func (m *Manager) editionLog(line string) {
	m.mu.Lock()
	if m.edition != nil {
		m.edition.Log = append(m.edition.Log, ProvisionLogLine{At: time.Now().UnixMilli(), Text: line})
		if n := len(m.edition.Log); n > provisionLogMax {
			m.edition.Log = append([]ProvisionLogLine(nil), m.edition.Log[n-provisionLogMax:]...)
		}
	}
	m.mu.Unlock()
	m.o.Log(line)
}

func (m *Manager) endEdition(problem *Problem) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.edRunning = false
	if problem != nil {
		m.edition.State, m.edition.Problem = "failed", problem
		return
	}
	m.edition.State = "done"
}

func (m *Manager) runEdition(t *Target, raw []byte, keys map[string]string) {
	defer func() {
		for n := range keys {
			keys[n] = ""
		}
	}()
	var tok atomic.Value
	tok.Store([]byte(nil))
	scrub := scrubber(append(keyScrubbers(keys), func() []byte { b, _ := tok.Load().([]byte); return b })...)
	logf := func(s string) { m.editionLog(scrub(s)) }
	end := func(p *Problem) {
		if p != nil {
			p.Message = scrub(p.Message)
		}
		m.endEdition(p)
	}
	logf("remote: apply edition on " + t.Address + " started")
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Minute)
	defer cancel()
	hostport, err := sshAddr(t.Address)
	if err != nil {
		m.setEditionStep(provision.StepConnect, provision.Failed, err.Error())
		end(&Problem{Code: provision.ProblemBadInput, Message: err.Error()})
		return
	}
	pin, err := parsePin(t.HostKey)
	if err != nil || pin == nil {
		msg := "the server's host key is not pinned yet: connect once first"
		m.setEditionStep(provision.StepConnect, provision.Failed, msg)
		end(&Problem{Code: provision.ProblemBadInput, Message: msg})
		return
	}
	signer, err := m.vault().signer(t.Address)
	if err != nil {
		msg := "the admin key vault: " + err.Error()
		m.setEditionStep(provision.StepConnect, provision.Failed, msg)
		end(&Problem{Code: provision.ProblemStepFailed, Message: msg})
		return
	}
	tokenItem := m.tokenFor(t.ID)
	tunnelSigner, err := ensureSigner(m.o.Creds)
	if err != nil {
		end(&Problem{Code: provision.ProblemStepFailed, Message: err.Error()})
		return
	}
	var root *ssh.Client
	defer func() {
		if root != nil {
			_ = root.Close()
		}
	}()
	hooks := provision.Hooks{
		Connect: func(ctx context.Context) (provision.Runner, error) {
			var seen ssh.PublicKey
			c, err := dialSSH(ctx, hostport, "root", signer, pin, &seen)
			switch {
			case errors.Is(err, ErrHostKeyChanged):
				return nil, &provision.Error{Code: provision.ProblemHostKeyChanged, Message: err.Error()}
			case err != nil && strings.Contains(err.Error(), "unable to authenticate"):
				return nil, &provision.Error{Code: provision.ProblemAuth, Message: "root does not accept the admin key yet (Settings → Server → Admin key)"}
			case err != nil:
				return nil, &provision.Error{Code: provision.ProblemUnreachable, Message: err.Error()}
			}
			root = c
			m.mu.Lock()
			m.edition.HostKeyFingerprint = ssh.FingerprintSHA256(pin)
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
		TokenSet: func(string) error { return errors.New("Apply edition does not make a host token") },
		Verify: func(ctx context.Context) error {
			var seen ssh.PublicKey
			c, err := dialSSH(ctx, hostport, provision.TunnelUser, tunnelSigner, pin, &seen)
			if err != nil {
				return err
			}
			s := newSession(hostport, provision.TunnelUser, tunnelSigner, pin, c, m.o.Log)
			defer s.close()
			if _, err := s.hello(ctx, m.o.Prefix); err != nil {
				return fmt.Errorf("hello through the tunnel: %v", err)
			}
			tokv, err := m.o.Creds.Get(tokenItem)
			if err != nil {
				return fmt.Errorf("host token: %v", err)
			}
			if _, err := s.ticket(ctx, m.o.Prefix, strings.TrimSpace(tokv)); err != nil {
				return err
			}
			return nil
		},
		Confirm:  func(context.Context) error { return errors.New("Apply edition does not change sshd") },
		Progress: func(step, state, detail string) { m.setEditionStep(step, state, scrub(detail)) },
		Log:      logf,
	}
	cfg := provision.Config{Container: m.containerName(), Edition: raw, Keys: keys, AppKey: authorizedLine(tunnelSigner.PublicKey())}
	if err := provision.ApplyEdition(ctx, cfg, hooks); err != nil {
		var pe *provision.Error
		if !errors.As(err, &pe) {
			pe = &provision.Error{Code: provision.ProblemStepFailed, Message: err.Error()}
		}
		end(&Problem{Code: pe.Code, Message: pe.Message})
		return
	}
	logf("remote: apply edition on " + t.Address + " done")
	end(nil)
}

func (m *Manager) serveEdition(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == m.EditionParsePath() && r.Method == http.MethodPost:
		var in struct {
			Edition string `json:"edition"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 256<<10)).Decode(&in); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request: expected {edition}"})
			return
		}
		info, err := m.ParseEdition(in.Edition)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, info)
	case r.URL.Path == m.EditionPath() && r.Method == http.MethodGet:
		writeJSON(w, http.StatusOK, m.Edition())
	case r.URL.Path == m.EditionPath() && r.Method == http.MethodPost:
		var in EditionInput
		if err := json.NewDecoder(io.LimitReader(r.Body, 512<<10)).Decode(&in); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request: expected {edition, keys}"})
			return
		}
		e, started, err := m.StartEditionApply(in)
		for n := range in.Keys {
			in.Keys[n] = ""
		}
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if !started {
			e.Problem = &Problem{Code: provision.ProblemBusy, Message: "a setup or an edition apply is running already"}
			writeJSON(w, http.StatusConflict, e)
			return
		}
		writeJSON(w, http.StatusOK, e)
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method not allowed"})
	}
}

// keyScrubbers are the scrubber's secrets of the edition keys (each value on its own).
func keyScrubbers(keys map[string]string) []func() []byte {
	var out []func() []byte
	for n := range keys {
		out = append(out, func() []byte { return []byte(strings.TrimSpace(keys[n])) })
	}
	return out
}

// checkEditionKeys: an edition, when given, parses; a key may be left empty (skipped: the server says which keys are
// not set yet), but a value must belong to a key of the edition.
func checkEditionKeys(edition string, keys map[string]string) error {
	if strings.TrimSpace(edition) == "" {
		if len(keys) > 0 {
			return errors.New("keys without an edition")
		}
		return nil
	}
	info, err := provision.ParseEdition([]byte(strings.TrimSpace(edition)))
	if err != nil {
		return err
	}
	for n := range keys {
		if !slices.Contains(info.KeyNames, n) {
			return fmt.Errorf("%s is not a key of this edition", n)
		}
	}
	return nil
}
