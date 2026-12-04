package remote

import (
	"bytes"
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

	"github.com/buildytech/vibechat-desktop/internal/privfile"
)

// The server's admin key in the app (ADR 0006, DesktopAdminKeySchema): GET /desktop/admin-key (both modes: the start
// screen too, the server may be down), POST /desktop/admin-key (connected: a key for a server set up before 0.2.18,
// handed to the server for one console command), POST /desktop/admin-key/check (sign in as root with it once) and
// POST /desktop/admin-key/export (the OS confirms, the Save dialog, a 0600 file). The private key never goes to the
// webview, the log or the server.

// AdminKey is DesktopAdminKeySchema.
type AdminKey struct {
	State          string `json:"state"`
	Address        string `json:"address,omitempty"`
	PublicKey      string `json:"publicKey,omitempty"`
	Fingerprint    string `json:"fingerprint,omitempty"`
	Source         string `json:"source,omitempty"`
	CheckedAt      int64  `json:"checkedAt,omitempty"`
	ConsoleCommand string `json:"consoleCommand,omitempty"`
	Problem        string `json:"problem,omitempty"`
}

// AdminKeyExport is DesktopAdminKeyExportSchema.
type AdminKeyExport struct {
	Saved      bool   `json:"saved"`
	File       string `json:"file,omitempty"`
	SSHCommand string `json:"sshCommand,omitempty"`
}

// adminHandoff is HostAdminKeyHandoffSchema (the server's answer to PUT /host/admin-key).
type adminHandoff struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

// consoleSHAPrefix: how many hex digits of the sha256 the console command checks (64 bits: typed by hand in a VNC
// console, still far beyond a second preimage).
const consoleSHAPrefix = 16

// AdminKeyPath and the others are the seam paths of the admin key routes.
func (m *Manager) AdminKeyPath() string       { return m.o.Prefix + "/desktop/admin-key" }
func (m *Manager) AdminKeyCheckPath() string  { return m.o.Prefix + "/desktop/admin-key/check" }
func (m *Manager) AdminKeyExportPath() string { return m.o.Prefix + "/desktop/admin-key/export" }

func (m *Manager) isAdminKeyPath(p string) bool {
	return p == m.AdminKeyPath() || p == m.AdminKeyCheckPath() || p == m.AdminKeyExportPath()
}

func (m *Manager) vault() adminVault {
	return adminVault{dir: m.o.DataDir + "/admin-keys", creds: m.o.Creds}
}

// containerName is the Incus instance of the server (the wizard's default).
func (m *Manager) containerName() string {
	if c := m.o.Provision.Container; c != "" {
		return c
	}
	return "vibechat-owner"
}

// consoleCommand is the line for the provider's web console (root on the host): the public line from the server's
// container, checked against the sha256 the app computed itself, appended to root's authorized_keys.
func consoleCommand(container, path, sha string) string {
	return fmt.Sprintf("cd /root; incus exec %s -- cat %s >k; sha256sum k | grep -q ^%s && mkdir -p .ssh && cat k >>.ssh/authorized_keys && echo OK; rm -f k",
		container, path, sha[:consoleSHAPrefix])
}

// AdminKey answers the admin key state of the saved server.
func (m *Manager) AdminKey() AdminKey {
	m.mu.Lock()
	t := m.target
	m.mu.Unlock()
	if t == nil {
		return AdminKey{State: "none"}
	}
	meta, err := m.vault().meta(t.Address)
	if err != nil {
		return AdminKey{State: "none", Address: t.Address, Problem: err.Error()}
	}
	if meta == nil {
		return AdminKey{State: "none", Address: t.Address}
	}
	return m.adminView(meta)
}

func (m *Manager) adminView(meta *adminMeta) AdminKey {
	k := AdminKey{State: "added", Address: meta.Address, PublicKey: meta.PublicKey, Source: meta.Source, CheckedAt: meta.CheckedAt, Problem: meta.Problem}
	if pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(meta.PublicKey)); err == nil {
		k.Fingerprint = ssh.FingerprintSHA256(pub)
	}
	if meta.CheckedAt > 0 {
		k.State = "ready"
	}
	if k.State == "added" && meta.HandoffPath != "" && len(meta.HandoffSHA256) == 64 {
		k.ConsoleCommand = consoleCommand(m.containerName(), meta.HandoffPath, meta.HandoffSHA256)
	}
	return k
}

// CreateAdminKey makes the admin key of the connected server (one set up before the wizard made them) and hands its
// public line to the server (Bearer host token), so one console command can install it.
func (m *Manager) CreateAdminKey(ctx context.Context) (AdminKey, int, error) {
	m.mu.Lock()
	t, s := m.target, m.sess
	m.mu.Unlock()
	if t == nil || s == nil {
		return AdminKey{}, http.StatusConflict, errors.New("connect to the server first")
	}
	v := m.vault()
	meta, err := v.ensure(t.Address, AdminSourceAdded)
	if err != nil {
		return AdminKey{}, http.StatusInternalServerError, err
	}
	if meta.CheckedAt > 0 {
		return m.adminView(meta), http.StatusOK, nil
	}
	token, err := m.o.Creds.Get(CredHostToken)
	if err != nil {
		return AdminKey{}, http.StatusConflict, errors.New("the host token is not in the system keychain: connect with it again")
	}
	h, err := s.putAdminKey(ctx, m.o.Prefix, strings.TrimSpace(token), meta.PublicKey)
	want := handoffSHA256(meta.PublicKey)
	switch {
	case err != nil:
		meta.Problem = "handing the key to the server: " + err.Error()
	case h.SHA256 != want:
		meta.Problem = "the server wrote another key than this app's (sha256 differs): not used"
	default:
		meta.Problem, meta.HandoffPath, meta.HandoffSHA256 = "", h.Path, want
	}
	if err := v.saveMeta(meta); err != nil {
		return AdminKey{}, http.StatusInternalServerError, err
	}
	m.o.Log("remote: admin key of " + t.Address + " made (" + m.adminView(meta).Fingerprint + ")")
	return m.adminView(meta), http.StatusOK, nil
}

// putAdminKey is PUT /host/admin-key on the server (HostAdminKeyInputSchema → HostAdminKeyHandoffSchema).
func (s *session) putAdminKey(ctx context.Context, prefix, token, line string) (adminHandoff, error) {
	var h adminHandoff
	body, _ := json.Marshal(map[string]string{"publicKey": line})
	req, _ := http.NewRequestWithContext(ctx, http.MethodPut, "http://"+ServerAPI+prefix+"/host/admin-key", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	res, err := s.api().Do(req)
	if err != nil {
		return h, err
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	if res.StatusCode != http.StatusOK {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(raw, &e)
		if res.StatusCode == http.StatusNotFound || res.StatusCode == http.StatusNotImplemented {
			return h, fmt.Errorf("the server is older than 0.2.18 (%s): update it first (it updates itself daily, or `sudo vibechat-server update` in its container)", res.Status)
		}
		if e.Error == "" {
			e.Error = res.Status
		}
		return h, errors.New(e.Error)
	}
	if err := json.Unmarshal(raw, &h); err != nil || h.Path == "" {
		return h, errors.New("bad answer")
	}
	return h, nil
}

// adminDial signs in as root with the admin key and the pinned host key; tests replace it.
var adminDial = func(ctx context.Context, hostport string, signer ssh.Signer, pin ssh.PublicKey) error {
	var seen ssh.PublicKey
	c, err := dialSSH(ctx, hostport, "root", signer, pin, &seen)
	if err != nil {
		return err
	}
	defer c.Close()
	sess, err := c.NewSession()
	if err != nil {
		return err
	}
	defer sess.Close()
	return sess.Run("true")
}

// CheckAdminKey signs in as root with the admin key once (no shell, `true`) and records the result.
func (m *Manager) CheckAdminKey(ctx context.Context) (AdminKey, int, error) {
	m.mu.Lock()
	t := m.target
	m.mu.Unlock()
	if t == nil {
		return AdminKey{}, http.StatusConflict, errors.New("no saved server")
	}
	v := m.vault()
	meta, err := v.meta(t.Address)
	if err != nil {
		return AdminKey{}, http.StatusInternalServerError, err
	}
	if meta == nil {
		return AdminKey{}, http.StatusConflict, errors.New("there is no admin key for this server")
	}
	hostport, err := sshAddr(t.Address)
	if err != nil {
		return AdminKey{}, http.StatusBadRequest, err
	}
	pin, err := parsePin(t.HostKey)
	if err != nil || pin == nil {
		return AdminKey{}, http.StatusConflict, errors.New("the server's host key is not pinned yet: connect once first")
	}
	signer, err := v.signer(t.Address)
	if err == nil {
		err = adminDial(ctx, hostport, signer, pin)
	}
	if err != nil {
		meta.Problem = "root did not sign in with the admin key: " + err.Error()
		if strings.Contains(err.Error(), "unable to authenticate") {
			meta.Problem = "root does not accept the admin key yet"
		}
		meta.CheckedAt = 0
	} else {
		meta.Problem, meta.CheckedAt = "", time.Now().UnixMilli()
	}
	if err := v.saveMeta(meta); err != nil {
		return AdminKey{}, http.StatusInternalServerError, err
	}
	return m.adminView(meta), http.StatusOK, nil
}

// adminSSHCommand is `ssh -i "<file>" [-p port] root@host` for the saved address.
func adminSSHCommand(address, file string) string {
	host, port := strings.TrimSpace(address), ""
	if h, p, err := net.SplitHostPort(host); err == nil {
		host = h
		if p != "22" {
			port = "-p " + p + " "
		}
	}
	return fmt.Sprintf(`ssh -i "%s" %sroot@%s`, file, port, host)
}

// ExportAdminKey asks the OS to confirm (a native dialog the webview cannot click), then where to save, and writes
// the private key there (0600, atomic).
func (m *Manager) ExportAdminKey() (AdminKeyExport, int, error) {
	m.mu.Lock()
	t := m.target
	m.mu.Unlock()
	if t == nil {
		return AdminKeyExport{}, http.StatusConflict, errors.New("no saved server")
	}
	if m.o.Confirm == nil || m.o.SaveAs == nil {
		return AdminKeyExport{}, http.StatusNotImplemented, errors.New("this app cannot export files")
	}
	v := m.vault()
	meta, err := v.meta(t.Address)
	if err != nil {
		return AdminKeyExport{}, http.StatusInternalServerError, err
	}
	if meta == nil {
		return AdminKeyExport{}, http.StatusConflict, errors.New("there is no admin key for this server")
	}
	ok, err := m.o.Confirm("Export the admin key",
		"Export the root SSH key of "+t.Address+" to a file?\n\nAnyone who has this file can sign in to the server as root. Keep it like a password.",
		"Export")
	if err != nil {
		return AdminKeyExport{}, http.StatusInternalServerError, err
	}
	if !ok {
		return AdminKeyExport{}, http.StatusOK, nil
	}
	pemBytes, err := v.privatePEM(t.Address)
	if err != nil {
		return AdminKeyExport{}, http.StatusInternalServerError, err
	}
	defer clear(pemBytes)
	dst, err := m.o.SaveAs("vibechat-admin-" + serverFileName(t.Address))
	if err != nil {
		return AdminKeyExport{}, http.StatusInternalServerError, errors.New("the Save dialog failed: " + err.Error())
	}
	if dst == "" {
		return AdminKeyExport{}, http.StatusOK, nil
	}
	if err := privfile.Write(dst, pemBytes); err != nil {
		return AdminKeyExport{}, http.StatusInternalServerError, err
	}
	m.o.Log("remote: admin key of " + t.Address + " exported to " + dst)
	return AdminKeyExport{Saved: true, File: dst, SSHCommand: adminSSHCommand(t.Address, dst)}, http.StatusOK, nil
}

// serveAdminKey answers the admin key routes.
func (m *Manager) serveAdminKey(w http.ResponseWriter, r *http.Request) {
	reply := func(v any, code int, err error) {
		if err != nil {
			writeJSON(w, code, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, code, v)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 45*time.Second)
	defer cancel()
	switch {
	case r.URL.Path == m.AdminKeyPath() && r.Method == http.MethodGet:
		writeJSON(w, http.StatusOK, m.AdminKey())
	case r.URL.Path == m.AdminKeyPath() && r.Method == http.MethodPost:
		k, code, err := m.CreateAdminKey(ctx)
		reply(k, code, err)
	case r.URL.Path == m.AdminKeyCheckPath() && r.Method == http.MethodPost:
		k, code, err := m.CheckAdminKey(ctx)
		reply(k, code, err)
	case r.URL.Path == m.AdminKeyExportPath() && r.Method == http.MethodPost:
		x, code, err := m.ExportAdminKey()
		reply(x, code, err)
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method not allowed"})
	}
}
