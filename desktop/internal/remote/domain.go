package remote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/buildytech/vibechat-desktop/desktop/internal/provision"
)

// DomainInput is DesktopDomainInputSchema: the owner's names for Domain and HTTPS (ADR 0028).
type DomainInput struct {
	PreviewSuffix string `json:"previewSuffix"`
	SitesTarget   string `json:"sitesTarget"`
	StudioHost    string `json:"studioHost,omitempty"`
}

// DomainApply is DesktopDomainApplySchema: the progress of ApplyDomain (the names on a server set up before).
type DomainApply struct {
	State              string             `json:"state"` // idle | running | done | failed
	Steps              []ProvisionStep    `json:"steps"`
	Address            string             `json:"address,omitempty"`
	HostKeyFingerprint string             `json:"hostKeyFingerprint,omitempty"`
	Problem            *Problem           `json:"problem,omitempty"`
	StartedAt          int64              `json:"startedAt,omitempty"`
	Now                int64              `json:"now"`
	Log                []ProvisionLogLine `json:"log"`
	Domain             *DomainInput       `json:"domain,omitempty"`
	Records            []string           `json:"records,omitempty"`
}

func (m *Manager) DomainPath() string { return m.o.Prefix + "/desktop/domain" }

func idleDomain() DomainApply {
	d := DomainApply{State: "idle", Log: []ProvisionLogLine{}}
	for _, id := range provision.DomainSteps {
		st := ProvisionStep{ID: id, State: provision.Pending}
		for _, sub := range provision.Substeps[id] {
			st.Subs = append(st.Subs, ProvisionSub{ID: sub, State: provision.Pending})
		}
		d.Steps = append(d.Steps, st)
	}
	return d
}

func copyDomain(d DomainApply) DomainApply {
	out := d
	out.Steps = make([]ProvisionStep, len(d.Steps))
	for i, s := range d.Steps {
		s.Subs = append([]ProvisionSub(nil), s.Subs...)
		out.Steps[i] = s
	}
	out.Log = append([]ProvisionLogLine(nil), d.Log...)
	out.Records = append([]string(nil), d.Records...)
	if d.Domain != nil {
		in := *d.Domain
		out.Domain = &in
	}
	return out
}

// Domain answers the Domain and HTTPS progress.
func (m *Manager) Domain() DomainApply {
	m.mu.Lock()
	defer m.mu.Unlock()
	var d DomainApply
	if m.domain == nil {
		d = idleDomain()
	} else {
		d = copyDomain(*m.domain)
	}
	d.Now = time.Now().UnixMilli()
	return d
}

// domainSetup checks the input and adds the server's IPv4 addresses as the app reaches it (an IP literal, or the
// A records of the name it connects to).
func domainSetup(in DomainInput, address string) (provision.DomainSetup, error) {
	d, err := provision.NormalizeDomainSetup(provision.DomainSetup{PreviewSuffix: in.PreviewSuffix, SitesTarget: in.SitesTarget, StudioHost: in.StudioHost})
	if err != nil {
		return d, err
	}
	host := strings.TrimSpace(address)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if ip := net.ParseIP(host); ip != nil {
		d.Addresses = []string{ip.String()}
	} else if host != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		ips, _ := net.DefaultResolver.LookupIP(ctx, "ip4", host)
		for _, ip := range ips {
			d.Addresses = append(d.Addresses, ip.String())
		}
	}
	return provision.NormalizeDomainSetup(d)
}

// StartDomainApply starts ApplyDomain in the background on the saved server (root with the admin key).
func (m *Manager) StartDomainApply(in DomainInput) (DomainApply, bool, error) {
	if _, err := provision.NormalizeDomainSetup(provision.DomainSetup{PreviewSuffix: in.PreviewSuffix, SitesTarget: in.SitesTarget, StudioHost: in.StudioHost}); err != nil {
		return DomainApply{}, false, err
	}
	m.mu.Lock()
	if m.provRunning || m.edRunning || m.domRunning {
		d := idleDomain()
		if m.domain != nil {
			d = copyDomain(*m.domain)
		}
		m.mu.Unlock()
		d.Now = time.Now().UnixMilli()
		return d, false, nil
	}
	t := m.target
	if t == nil || t.Address == "" {
		m.mu.Unlock()
		return DomainApply{}, false, errors.New("connect to a server first")
	}
	m.mu.Unlock()
	setup, err := domainSetup(in, t.Address)
	if err != nil {
		return DomainApply{}, false, err
	}
	m.mu.Lock()
	if m.provRunning || m.edRunning || m.domRunning {
		m.mu.Unlock()
		return m.Domain(), false, nil
	}
	d := idleDomain()
	d.State, d.Address, d.StartedAt = "running", t.Address, time.Now().UnixMilli()
	d.Domain = &DomainInput{PreviewSuffix: setup.PreviewSuffix, SitesTarget: setup.SitesTarget, StudioHost: setup.StudioHost}
	ip := ""
	if len(setup.Addresses) > 0 {
		ip = setup.Addresses[0]
	}
	d.Records = setup.DomainRecords(ip)
	m.domain, m.domRunning = &d, true
	m.mu.Unlock()
	go m.runDomain(t, setup)
	return m.Domain(), true, nil
}

func (m *Manager) setDomainStep(id, state, detail string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.domain.Steps {
		if s := &m.domain.Steps[i]; s.ID == id {
			s.State, s.Detail = state, detail
			stamp(state, &s.StartedAt, &s.EndedAt)
		}
	}
}

func (m *Manager) setDomainSub(step, sub, state string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.domain.Steps {
		if s := &m.domain.Steps[i]; s.ID == step {
			for j := range s.Subs {
				if u := &s.Subs[j]; u.ID == sub {
					u.State = state
					stamp(state, &u.StartedAt, &u.EndedAt)
				}
			}
		}
	}
}

func (m *Manager) domainLog(line string) {
	m.mu.Lock()
	if m.domain != nil {
		m.domain.Log = append(m.domain.Log, ProvisionLogLine{At: time.Now().UnixMilli(), Text: line})
		if n := len(m.domain.Log); n > provisionLogMax {
			m.domain.Log = append([]ProvisionLogLine(nil), m.domain.Log[n-provisionLogMax:]...)
		}
	}
	m.mu.Unlock()
	m.o.Log(line)
}

func (m *Manager) endDomain(problem *Problem) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.domRunning = false
	if problem != nil {
		m.domain.State, m.domain.Problem = "failed", problem
		return
	}
	m.domain.State = "done"
}

func (m *Manager) runDomain(t *Target, setup provision.DomainSetup) {
	logf := m.domainLog
	end := m.endDomain
	logf("remote: domain and HTTPS on " + t.Address + " started")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	hostport, err := sshAddr(t.Address)
	if err != nil {
		m.setDomainStep(provision.StepConnect, provision.Failed, err.Error())
		end(&Problem{Code: provision.ProblemBadInput, Message: err.Error()})
		return
	}
	pin, err := parsePin(t.HostKey)
	if err != nil || pin == nil {
		msg := "the server's host key is not pinned yet: connect once first"
		m.setDomainStep(provision.StepConnect, provision.Failed, msg)
		end(&Problem{Code: provision.ProblemBadInput, Message: msg})
		return
	}
	signer, err := m.vault().signer(t.Address)
	if err != nil {
		msg := "the admin key vault: " + err.Error()
		m.setDomainStep(provision.StepConnect, provision.Failed, msg)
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
			m.domain.HostKeyFingerprint = ssh.FingerprintSHA256(pin)
			m.mu.Unlock()
			return provision.SSHRunner{Client: c}, nil
		},
		TokenGet: func() string {
			t, err := m.o.Creds.Get(tokenItem)
			if err != nil {
				return ""
			}
			return t
		},
		TokenSet: func(string) error { return errors.New("Domain and HTTPS does not make a host token") },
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
		Confirm:  func(context.Context) error { return errors.New("Domain and HTTPS does not change sshd") },
		Progress: func(step, state, detail string) { m.setDomainStep(step, state, detail) },
		Substep:  m.setDomainSub,
		Log:      logf,
	}
	cfg := provision.Config{Container: m.containerName(), DomainSetup: &setup, AppKey: authorizedLine(tunnelSigner.PublicKey())}
	if err := provision.ApplyDomain(ctx, cfg, hooks); err != nil {
		var pe *provision.Error
		if !errors.As(err, &pe) {
			pe = &provision.Error{Code: provision.ProblemStepFailed, Message: err.Error()}
		}
		end(&Problem{Code: pe.Code, Message: pe.Message})
		return
	}
	logf("remote: domain and HTTPS on " + t.Address + " done")
	end(nil)
}

func (m *Manager) serveDomain(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, m.Domain())
	case http.MethodPost:
		var in DomainInput
		if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&in); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request: expected {previewSuffix, sitesTarget, studioHost}"})
			return
		}
		d, started, err := m.StartDomainApply(in)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if !started {
			d.Problem = &Problem{Code: provision.ProblemBusy, Message: "a setup, an edition or a domain apply is running already"}
			writeJSON(w, http.StatusConflict, d)
			return
		}
		writeJSON(w, http.StatusOK, d)
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method not allowed"})
	}
}
