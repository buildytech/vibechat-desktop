package host

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/buildytech/vibechat-desktop/server/internal/godev"
	"github.com/buildytech/vibechat-desktop/server/internal/managed"
	"github.com/buildytech/vibechat-desktop/server/internal/store"
)

// Managed mode, phase 2: the site's API tokens. They live in the site's own database (the starter's api_tokens,
// SHA-256 hashes only); the host never stores a secret. Studio's "Connect agent" panel lists, issues and revokes
// them through these routes; the host runs the site's own console commands (managed:token-create|list|revoke) in the
// tools jail with the project's database URL in the environment only. A new token's secret goes back to Studio once
// (Cache-Control: no-store) and is never logged.

var (
	tokenNameRe = regexp.MustCompile(`^[\p{L}\p{N} ._:@-]{1,100}$`)
	tokenIDRe   = regexp.MustCompile(`^[0-9A-Za-z]{10,40}$`)
)

// siteToken is a token record as the site lists it (no secret, no hash).
type siteToken struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Prefix     string   `json:"prefix"`
	Scopes     []string `json:"scopes"`
	ExpiresAt  string   `json:"expires_at"`
	RevokedAt  string   `json:"revoked_at,omitempty"`
	LastUsedAt string   `json:"last_used_at,omitempty"`
	CreatedAt  string   `json:"created_at"`
}

func (h *Host) registerManagedTokens() {
	h.router.Handle("GET /projects/:id/managed/tokens", h.listManagedTokens)
	h.router.Handle("POST /projects/:id/managed/tokens", h.createManagedToken)
	h.router.Handle("DELETE /projects/:id/managed/tokens/:token", h.revokeManagedToken)
}

// siteBin is the project's site binary (the one the preview built), built when missing.
func (h *Host) siteBin(ctx context.Context, p store.Project) (string, error) {
	tpl, ok := h.template(p.TemplateID)
	if !ok {
		return "", errors.New("the project's template is not part of this build")
	}
	if rustManaged(tpl) {
		// The Rust starter: the debug build with the PostgreSQL features, the one cargo-dev runs (an up-to-date build
		// is a no-op; the first one after a switch compiles the driver).
		sb, err := h.siteBuildFor(p, tpl)
		if err != nil {
			return "", err
		}
		var out bytes.Buffer
		argv := append([]string{"cargo", "build", "--bin", "site"}, sb.cargoArgs(true)...)
		if err := runProjectTool(ctx, p.Path, argv, toolSpec(tpl), func(string) {}, &out); err != nil {
			return "", fmt.Errorf("cargo build: %v\n%s", err, lastLines(out.String(), 20))
		}
		return filepath.Join(p.Path, filepath.FromSlash(managedRustBin)), nil
	}
	bin := filepath.Join(p.Path, filepath.FromSlash(managedBin))
	if _, err := os.Stat(bin); err == nil {
		return bin, nil
	}
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		return "", err
	}
	sb, err := h.siteBuildFor(p, tpl)
	if err != nil {
		return "", err
	}
	var out bytes.Buffer
	argv := append(append([]string{"go", "build"}, sb.goArgs()...), "-o", managedBin, ".")
	if err := runProjectTool(ctx, p.Path, argv, toolSpec(tpl), func(string) {}, &out); err != nil {
		return "", fmt.Errorf("go build: %v\n%s", err, lastLines(out.String(), 20))
	}
	return bin, nil
}

// siteCommand runs one console command of a managed site on its database and answers the JSON line it printed.
// The output is never logged (a token-create prints a secret).
func (h *Host) siteCommand(ctx context.Context, p store.Project, args ...string) ([]byte, error) {
	return h.siteCommandEnv(ctx, p, nil, true, args...)
}

// siteCommandEnv is siteCommand with more environment (it wins over the managed values) and, when wantJSON is off,
// any successful output (answered as is; still never logged).
func (h *Host) siteCommandEnv(ctx context.Context, p store.Project, env []string, wantJSON bool, args ...string) ([]byte, error) {
	if h.managed.siteCmd != nil {
		return h.managed.siteCmd(ctx, p, args...)
	}
	tpl, ok := h.template(p.TemplateID)
	if !ok {
		return nil, errors.New("the project's template is not part of this build")
	}
	dsn, err := h.opts.Managed.Secrets.Get(p.ID)
	if err != nil || dsn == "" {
		return nil, errors.New("the project is managed but its database URL is missing on this server")
	}
	bin, err := h.siteBin(ctx, p)
	if err != nil {
		return nil, err
	}
	sb, err := h.siteBuildFor(p, tpl)
	if err != nil {
		return nil, err
	}
	spec := toolSpec(tpl)
	spec.Env = append(spec.Env, managedToolEnv(sb, dsn, h.managedRecord(p.ID).Locale)...)
	// The preview starts with `dev --preset`; a console command gets the same preset (db:seed seeds that preset's demo).
	if preset := godev.PresetFor(p.Path); preset != "" {
		spec.Env = append(spec.Env, "APP_PRESET="+preset)
	}
	spec.Env = append(spec.Env, env...)
	cctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	var out bytes.Buffer
	runErr := runProjectTool(cctx, p.Path, append([]string{bin}, args...), spec, func(string) {}, &out)
	if !wantJSON && runErr == nil {
		return out.Bytes(), nil
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if l := strings.TrimSpace(lines[i]); strings.HasPrefix(l, "{") && json.Valid([]byte(l)) {
			if runErr == nil {
				return []byte(l), nil
			}
			break
		}
	}
	if runErr != nil {
		// The output of a failed command can only be an error message (no secret is printed before success).
		return nil, fmt.Errorf("site %s: %s", args[0], redactManaged(lastLines(out.String(), 5)))
	}
	return nil, fmt.Errorf("site %s printed no JSON", args[0])
}

// managedProjectOn answers the project when it is managed (else a 409 or 501 is written).
func (h *Host) managedProjectOn(w http.ResponseWriter, prm Params) (store.Project, bool) {
	p, ok := h.project(w, prm["id"])
	if !ok {
		return p, false
	}
	if h.opts.Managed == nil {
		WriteError(w, http.StatusNotImplemented, "Managed mode needs vibechat-server with a PostgreSQL cluster")
		return p, false
	}
	if !h.managedOn(p.ID) || h.managedBusy(p.ID) {
		WriteError(w, http.StatusConflict, "The project is not managed")
		return p, false
	}
	return p, true
}

// publicSuffixer is a Preview with a public gateway name (ADR 0018): <id>.<suffix> over HTTPS, where /mcp and /api/v1
// reach the site without the preview's session.
type publicSuffixer interface{ PublicSuffix() string }

// gatewayOriginer: a preview gateway that knows a project's local origin before it runs.
type gatewayOriginer interface{ GatewayOrigin(id string) string }

// loopbackOriginer: a preview gateway with the host-independent /p/<id> address of a site's API.
type loopbackOriginer interface{ LoopbackOrigin(id string) string }

// connectInfo is what an outside agent needs besides its token: the site origin and the API paths. With a public
// preview suffix the origin is https://<id>.<suffix> (reachable from anywhere while the preview runs); otherwise the
// preview's tunnel origin (loopback: an agent on the computer that holds the tunnel).
func (h *Host) connectInfo(p store.Project) map[string]any {
	out := map[string]any{"apiPath": "/api/v1", "openapiPath": "/api/v1/openapi.json", "mcpPath": "/mcp"}
	if h.opts.Preview == nil {
		return out
	}
	origin, public := "", false
	if ps, ok := h.opts.Preview.(publicSuffixer); ok {
		if suffix := strings.Trim(ps.PublicSuffix(), "."); suffix != "" {
			origin, public = "https://"+strings.ToLower(p.ID)+"."+suffix, true
		}
	}
	if st := h.opts.Preview.Status(p.ID); st.URL != "" {
		tunnel := strings.TrimRight(st.URL, "/")
		if origin == "" {
			origin = tunnel
		} else {
			out["tunnelOrigin"] = tunnel
		}
		out["running"] = true
	} else {
		out["running"] = false
	}
	if origin == "" {
		// Not running: the address is still known in gateway mode, so the card shows full URLs to copy (the first
		// request with a token starts a managed site the owner stopped).
		if g, ok := h.opts.Preview.(gatewayOriginer); ok {
			origin = g.GatewayOrigin(p.ID)
		}
	}
	if origin != "" {
		out["origin"] = origin
		out["public"] = public
		out["api"] = origin + "/api/v1"
		out["openapi"] = origin + "/api/v1/openapi.json"
		out["mcp"] = origin + "/mcp"
	}
	if !public {
		// On this machine only: http://127.0.0.1:<port>/p/<id>/mcp works where *.localhost does not resolve (Windows
		// MCP clients outside a browser).
		if l, ok := h.opts.Preview.(loopbackOriginer); ok {
			if base := l.LoopbackOrigin(p.ID); base != "" {
				out["mcpLoopback"] = base + "/mcp"
				out["apiLoopback"] = base + "/api/v1"
			}
		}
	}
	return out
}

func (h *Host) listManagedTokens(w http.ResponseWriter, r *http.Request, prm Params) {
	p, ok := h.managedProjectOn(w, prm)
	if !ok {
		return
	}
	raw, err := h.siteCommand(r.Context(), p, "managed:token-list")
	if err != nil {
		WriteError(w, http.StatusBadGateway, err.Error())
		return
	}
	var ans struct {
		Data []siteToken `json:"data"`
	}
	if err := json.Unmarshal(raw, &ans); err != nil {
		WriteError(w, http.StatusBadGateway, "the site answered an invalid token list")
		return
	}
	if ans.Data == nil {
		ans.Data = []siteToken{}
	}
	WriteJSON(w, http.StatusOK, map[string]any{"data": ans.Data, "scopes": managed.Scopes, "presets": managed.Presets(), "connect": h.connectInfo(p)})
}

func (h *Host) createManagedToken(w http.ResponseWriter, r *http.Request, prm Params) {
	p, ok := h.managedProjectOn(w, prm)
	if !ok {
		return
	}
	var body struct {
		Name   string   `json:"name"`
		Scopes []string `json:"scopes"`
		Days   int      `json:"days"`
	}
	if err := readJSON(r, 8<<10, &body); err != nil {
		WriteError(w, http.StatusBadRequest, "Invalid request")
		return
	}
	body.Name = strings.TrimSpace(body.Name)
	if !tokenNameRe.MatchString(body.Name) {
		WriteError(w, http.StatusBadRequest, "The name must be 1 to 100 letters, digits, spaces or . _ : @ -")
		return
	}
	if len(body.Scopes) == 0 {
		WriteError(w, http.StatusBadRequest, "Choose at least one scope")
		return
	}
	for _, s := range body.Scopes {
		if !slices.Contains(managed.Scopes, s) {
			WriteError(w, http.StatusBadRequest, "Unknown scope "+strconv.Quote(s))
			return
		}
	}
	if body.Days == 0 {
		body.Days = managed.DefaultTokenDays
	}
	if body.Days < 1 || body.Days > managed.MaxTokenDays {
		WriteError(w, http.StatusBadRequest, fmt.Sprintf("The expiry is 1 to %d days", managed.MaxTokenDays))
		return
	}
	raw, err := h.siteCommand(r.Context(), p, "managed:token-create", "--name", body.Name, "--scopes", strings.Join(body.Scopes, ","), "--days", strconv.Itoa(body.Days))
	if err != nil {
		WriteError(w, http.StatusBadGateway, err.Error())
		return
	}
	var ans struct {
		Token  string    `json:"token"`
		Record siteToken `json:"record"`
	}
	if err := json.Unmarshal(raw, &ans); err != nil || ans.Token == "" {
		WriteError(w, http.StatusBadGateway, "the site answered an invalid token")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	WriteJSON(w, http.StatusCreated, map[string]any{"token": ans.Token, "record": ans.Record, "connect": h.connectInfo(p)})
}

func (h *Host) revokeManagedToken(w http.ResponseWriter, r *http.Request, prm Params) {
	p, ok := h.managedProjectOn(w, prm)
	if !ok {
		return
	}
	id := prm["token"]
	if !tokenIDRe.MatchString(id) {
		WriteError(w, http.StatusBadRequest, "Invalid token id")
		return
	}
	if _, err := h.siteCommand(r.Context(), p, "managed:token-revoke", id); err != nil {
		WriteError(w, http.StatusNotFound, "No active token with that id")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
