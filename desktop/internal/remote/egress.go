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

// Egress allow (ADR 0026): GET /desktop/egress says whether the app can add hosts to the container's egress allowlist
// on the host (it has an admin key and a pinned host key for the saved server); POST /desktop/egress {hosts, reason}
// asks the owner in a native confirmation, then appends the hosts to /etc/vibechat/egress.domains as root with the
// admin key and runs vibechat-egress. The container's server never writes host files.

// EgressInput is DesktopEgressInputSchema.
type EgressInput struct {
	Hosts  []string `json:"hosts"`
	Reason string   `json:"reason"`
}

// EgressResult is DesktopEgressResultSchema.
type EgressResult struct {
	Available bool     `json:"available"`
	Added     []string `json:"added,omitempty"`
	Already   []string `json:"already,omitempty"`
	Cancelled bool     `json:"cancelled,omitempty"`
	Output    string   `json:"output,omitempty"`
	Manual    string   `json:"manual,omitempty"`
	Problem   string   `json:"problem,omitempty"`
}

const maxEgressHosts = 20

func (m *Manager) EgressPath() string { return m.o.Prefix + "/desktop/egress" }

// ManualEgressCommands are the commands for the host's root shell.
func ManualEgressCommands(hosts []string) string {
	var b strings.Builder
	for _, h := range hosts {
		fmt.Fprintf(&b, "echo %s >> /etc/vibechat/egress.domains\n", h)
	}
	b.WriteString("/usr/local/sbin/vibechat-egress\n")
	return b.String()
}

// checkEgressHosts validates and deduplicates allowlist lines.
func checkEgressHosts(hosts []string) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	for _, h := range hosts {
		h = strings.ToLower(strings.TrimSpace(h))
		if h == "" || seen[h] {
			continue
		}
		name := h
		if i := strings.LastIndex(h, ":"); i >= 0 {
			name = h[:i]
		}
		if !provision.ValidEgressLine(h) || net.ParseIP(name) != nil {
			return nil, fmt.Errorf("%q is not a host name", h)
		}
		seen[h] = true
		out = append(out, h)
	}
	if len(out) == 0 {
		return nil, errors.New("no hosts")
	}
	if len(out) > maxEgressHosts {
		return nil, fmt.Errorf("too many hosts (%d, at most %d)", len(out), maxEgressHosts)
	}
	return out, nil
}

// egressRoot is the saved server and whether the app can sign in to its host as root.
func (m *Manager) egressRoot() (*Target, ssh.Signer, ssh.PublicKey, string) {
	m.mu.Lock()
	t := m.target
	m.mu.Unlock()
	if t == nil {
		return nil, nil, nil, "no saved server"
	}
	pin, err := parsePin(t.HostKey)
	if err != nil || pin == nil {
		return t, nil, nil, "the server's host key is not pinned yet: connect once first"
	}
	signer, err := m.vault().signer(t.Address)
	if err != nil {
		return t, nil, nil, "no admin key for this server (Settings → Server → Admin key)"
	}
	return t, signer, pin, ""
}

func (m *Manager) serveEgress(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		_, _, _, why := m.egressRoot()
		res := EgressResult{Available: why == ""}
		if why != "" {
			res.Problem = why
		}
		writeJSON(w, http.StatusOK, res)
	case http.MethodPost:
		var in EgressInput
		if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&in); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request: expected {hosts, reason}"})
			return
		}
		hosts, err := checkEgressHosts(in.Hosts)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
		defer cancel()
		writeJSON(w, http.StatusOK, m.AllowEgress(ctx, hosts, in.Reason))
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method not allowed"})
	}
}

// egressRunner runs the host script (tests replace it).
var egressRootRun = func(ctx context.Context, hostport string, signer ssh.Signer, pin ssh.PublicKey, script string, stdin []byte) (string, error) {
	var seen ssh.PublicKey
	c, err := dialSSH(ctx, hostport, "root", signer, pin, &seen)
	if err != nil {
		return "", err
	}
	defer c.Close()
	res, err := provision.SSHRunner{Client: c}.Run(ctx, script, stdin)
	out := string(res.Stdout) + string(res.Stderr)
	if err == nil && res.Code != 0 {
		err = fmt.Errorf("exit %d: %s", res.Code, strings.TrimSpace(string(res.Stderr)))
	}
	return out, err
}

// AllowEgress adds hosts to the host's egress allowlist after a native confirmation.
func (m *Manager) AllowEgress(ctx context.Context, hosts []string, reason string) EgressResult {
	manual := ManualEgressCommands(hosts)
	t, signer, pin, why := m.egressRoot()
	if why != "" {
		return EgressResult{Available: false, Manual: manual, Problem: why}
	}
	if m.o.Confirm == nil {
		return EgressResult{Available: false, Manual: manual, Problem: "this app cannot ask for a confirmation"}
	}
	what := strings.Join(hosts, ", ")
	msg := "Allow " + what + " in the egress allowlist of " + t.Address + "?"
	if r := strings.TrimSpace(reason); r != "" && len(r) <= 80 && !strings.ContainsAny(r, "\r\n") {
		msg += "\n\nNeeded for: " + r
	}
	msg += "\n\nThe container will be able to reach these hosts on TCP 443 (or the named port)."
	ok, err := m.o.Confirm("Allow egress", msg, "Allow")
	if err != nil {
		return EgressResult{Available: true, Manual: manual, Problem: err.Error()}
	}
	if !ok {
		return EgressResult{Available: true, Cancelled: true}
	}
	hostport, err := sshAddr(t.Address)
	if err != nil {
		return EgressResult{Available: false, Manual: manual, Problem: err.Error()}
	}
	out, err := egressRootRun(ctx, hostport, signer, pin, provision.EgressAllowScript, []byte(strings.Join(hosts, "\n")+"\n"))
	added, already := provision.ParseEgressAllowOutput(out)
	if err != nil {
		m.o.Log("remote: egress allow on " + t.Address + " failed")
		return EgressResult{Available: true, Manual: manual, Problem: "could not change the egress allowlist on the host: " + err.Error()}
	}
	m.o.Log(fmt.Sprintf("remote: egress allow on %s: %d added, %d already", t.Address, len(added), len(already)))
	return EgressResult{Available: true, Added: added, Already: already, Output: strings.TrimSpace(out)}
}
