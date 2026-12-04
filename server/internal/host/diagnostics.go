package host

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/buildytech/vibechat-desktop/internal/privfile"
)

// Diagnostics is the server's view of itself for Settings > Server without SSH (vibechat-server: the service journal,
// `vibechat-server doctor`, a report bundle). Every text is already redacted (no key, token or password).
type Diagnostics interface {
	// Logs answers the last lines of the server's log and where they came from (journal | memory).
	Logs(ctx context.Context, lines int) (text, source string, err error)
	// Doctor answers the doctor's output and whether it had no FAIL line.
	Doctor(ctx context.Context) (text string, ok bool, err error)
	// Report answers a ZIP bundle and its file name.
	Report(ctx context.Context) (zip []byte, name string, err error)
}

// HostDiagnostics is HostDiagnosticsSchema.
type HostDiagnostics struct {
	Kind   string `json:"kind"`
	Text   string `json:"text"`
	Source string `json:"source,omitempty"`
	OK     *bool  `json:"ok,omitempty"`
	At     string `json:"at"`
}

// AdminKeyHandoff is HostAdminKeyHandoffSchema.
type AdminKeyHandoff struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

// adminKeyComment is the comment of the desktop app's admin key line (desktop/internal/remote, ADR 0006).
const adminKeyComment = "vibechat-admin"

func (h *Host) registerDiagnostics() {
	h.router.Handle("GET /host/diagnostics/logs", h.diagLogs)
	h.router.Handle("GET /host/diagnostics/doctor", h.diagDoctor)
	h.router.Handle("GET /host/diagnostics/report", h.diagReport)
	h.router.Handle("PUT /host/admin-key", h.adminKey)
}

func diagContext(r *http.Request, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), d)
}

func (h *Host) diagLogs(w http.ResponseWriter, r *http.Request, _ Params) {
	if h.opts.Diagnostics == nil {
		WriteError(w, http.StatusNotImplemented, "This host has no diagnostics")
		return
	}
	n, err := strconv.Atoi(r.URL.Query().Get("lines"))
	if err != nil || n <= 0 {
		n = 300
	}
	n = min(n, 2000)
	ctx, cancel := diagContext(r, 30*time.Second)
	defer cancel()
	text, source, err := h.opts.Diagnostics.Logs(ctx, n)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "server log: "+err.Error())
		return
	}
	WriteJSON(w, http.StatusOK, HostDiagnostics{Kind: "logs", Text: text, Source: source, At: time.Now().UTC().Format(time.RFC3339)})
}

func (h *Host) diagDoctor(w http.ResponseWriter, r *http.Request, _ Params) {
	if h.opts.Diagnostics == nil {
		WriteError(w, http.StatusNotImplemented, "This host has no diagnostics")
		return
	}
	ctx, cancel := diagContext(r, 4*time.Minute)
	defer cancel()
	text, ok, err := h.opts.Diagnostics.Doctor(ctx)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "doctor: "+err.Error())
		return
	}
	WriteJSON(w, http.StatusOK, HostDiagnostics{Kind: "doctor", Text: text, OK: &ok, At: time.Now().UTC().Format(time.RFC3339)})
}

func (h *Host) diagReport(w http.ResponseWriter, r *http.Request, _ Params) {
	if h.opts.Diagnostics == nil {
		WriteError(w, http.StatusNotImplemented, "This host has no diagnostics")
		return
	}
	ctx, cancel := diagContext(r, 5*time.Minute)
	defer cancel()
	raw, name, err := h.opts.Diagnostics.Report(ctx)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "report: "+err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", strconv.Itoa(len(raw)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
}

// adminKey keeps the public line of the desktop app's admin key for the owner's one console command (ADR 0006). The
// host token itself (Bearer) is required, as for a ticket: the window's session cookie is not enough. Only an ed25519
// public key is taken, written normalised with the app's comment, so the app's own sha256 of its line matches.
func (h *Host) adminKey(w http.ResponseWriter, r *http.Request, _ Params) {
	if h.opts.AdminKeyFile == "" || h.opts.Bearer == nil {
		WriteError(w, http.StatusNotImplemented, "This host does not keep an admin key")
		return
	}
	if !h.opts.Bearer(r) {
		WriteError(w, http.StatusUnauthorized, "the host token is required (Bearer)")
		return
	}
	var in struct {
		PublicKey string `json:"publicKey"`
	}
	if err := readJSON(r, 4<<10, &in); err != nil {
		WriteError(w, http.StatusBadRequest, "bad request: expected {publicKey}")
		return
	}
	line := strings.TrimSpace(in.PublicKey)
	pub, _, opts, rest, err := ssh.ParseAuthorizedKey([]byte(line))
	if err != nil || len(opts) > 0 || len(strings.TrimSpace(string(rest))) > 0 || strings.ContainsAny(line, "\r\n") || pub.Type() != ssh.KeyAlgoED25519 {
		WriteError(w, http.StatusBadRequest, "publicKey: one ssh-ed25519 public key line")
		return
	}
	body := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub))) + " " + adminKeyComment + "\n"
	if err := privfile.Write(h.opts.AdminKeyFile, []byte(body)); err != nil {
		WriteError(w, http.StatusInternalServerError, "admin key: "+err.Error())
		return
	}
	sum := sha256.Sum256([]byte(body))
	h.opts.Log("admin key handed over: " + ssh.FingerprintSHA256(pub) + " in " + h.opts.AdminKeyFile)
	WriteJSON(w, http.StatusOK, AdminKeyHandoff{Path: h.opts.AdminKeyFile, SHA256: hex.EncodeToString(sum[:])})
}
