package host

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/buildytech/vibechat-desktop/server/internal/store"
)

// Managed mode, phase 6: the Studio's content editor. The Studio never holds a site token: it calls these routes and
// the host calls the site's own API (/api/v1, the same records and rules as an outside agent) with a token of its
// own, issued once per project by the site's managed:token-create and kept in a 0600 file beside the project's
// database URL (managed.Secrets). Saves carry X-Buildy-Source: studio (or agent, when the owner accepted the built-in
// agent's suggestion), so every one is a revision with its source; the conflict policy is the site's (last write
// wins on the Regular license).
//
// The built-in agent edits an article as a file: the Studio puts the draft into the chat's work folder
// (.vibechat/content/<entry>.md, excluded from git, never merged into the project), sends the agent a prompt, then
// reads the file back and shows the difference as suggestions to accept or reject. Nothing reaches the site until
// the owner accepts.

const (
	studioTokenName = "BuildY Studio editor"
	// studioTokenDays: the token is the host's own; it is reissued when the site refuses it (expired, revoked or
	// missing a scope), so a short life costs nothing. A reissue revokes the Studio's older tokens.
	studioTokenDays = 90
	contentDir      = previewReportDir + "/content"
	siteBodyMax     = 12 << 20
	draftMax        = 2 << 20
)

// studioScopes are what the editor needs: entries and their media and revisions, terms and comments to show them, and
// the site graph.
var studioScopes = []string{"entries:write", "terms:read", "media:write", "revisions:read", "comments:read", "settings:read", "graph:read"}

var (
	entryIDRe   = regexp.MustCompile(`^[0-9A-Za-z]{1,40}$`)
	mediaFileRe = regexp.MustCompile(`^[0-9a-z]{10,40}\.(png|jpg|jpeg|webp)$`)
	sessionIDRe = regexp.MustCompile(`^[0-9A-Za-z_-]{1,64}$`)
	// listQuery are the query parameters the Studio may pass on to a list.
	listQuery = []string{"kind", "status", "q", "page", "per_page", "taxonomy", "entry_id", "locale"}
)

func (h *Host) registerManagedContent() {
	h.router.Handle("GET /projects/:id/managed/entries", h.contentProxy("GET", "/entries"))
	h.router.Handle("POST /projects/:id/managed/entries", h.contentProxy("POST", "/entries"))
	h.router.Handle("GET /projects/:id/managed/entries/:entry", h.contentProxy("GET", "/entries/:entry"))
	h.router.Handle("PUT /projects/:id/managed/entries/:entry", h.contentProxy("PUT", "/entries/:entry"))
	h.router.Handle("DELETE /projects/:id/managed/entries/:entry", h.contentProxy("DELETE", "/entries/:entry"))
	h.router.Handle("GET /projects/:id/managed/entries/:entry/revisions", h.contentProxy("GET", "/revisions?entry_id=:entry"))
	h.router.Handle("GET /projects/:id/managed/terms", h.contentProxy("GET", "/terms"))
	h.router.Handle("GET /projects/:id/managed/graph", h.contentProxy("GET", "/graph"))
	h.router.Handle("GET /projects/:id/managed/manifest", h.contentProxy("GET", "/manifest"))
	h.router.Handle("GET /projects/:id/managed/media", h.contentProxy("GET", "/media"))
	h.router.Handle("POST /projects/:id/managed/media", h.contentProxy("POST", "/media"))
	h.router.Handle("GET /projects/:id/managed/media/:file", h.contentMedia)
	h.router.Handle("GET /projects/:id/managed/drafts/:sid/:entry", h.getDraft)
	h.router.Handle("PUT /projects/:id/managed/drafts/:sid/:entry", h.putDraft)
}

// errSiteDown: the preview (the site) is not running, so its API cannot answer.
var errSiteDown = errors.New("the site is not running: start the preview, then try again")

// siteTarget answers where the host reaches the site: the preview gateway on loopback, with the preview's name as
// Host (the gateway lets the host's own requests through as same-origin; the site checks the token).
func (h *Host) siteTarget(p store.Project) (*url.URL, string, error) {
	if h.opts.Preview == nil {
		return nil, "", errSiteDown
	}
	st := h.opts.Preview.Status(p.ID)
	if st.URL == "" {
		return nil, "", errSiteDown
	}
	u, err := url.Parse(strings.TrimRight(st.URL, "/"))
	if err != nil || u.Host == "" {
		return nil, "", errSiteDown
	}
	hostName := u.Host
	if ip := net.ParseIP(u.Hostname()); ip == nil {
		port := u.Port()
		if port == "" {
			port = map[string]string{"https": "443"}[u.Scheme]
			if port == "" {
				port = "80"
			}
		}
		u.Host = net.JoinHostPort("127.0.0.1", port)
	}
	return u, hostName, nil
}

// studioToken answers the project's Studio token, issuing one when there is none (or when fresh is set: the site
// refused the stored one).
func (h *Host) studioToken(ctx context.Context, p store.Project, fresh bool) (string, error) {
	h.managed.tokenMu.Lock()
	defer h.managed.tokenMu.Unlock()
	if !fresh {
		if tok, err := h.opts.Managed.Secrets.StudioToken(p.ID); err != nil || tok != "" {
			return tok, err
		}
	}
	raw, err := h.siteCommand(ctx, p, "managed:token-create", "--name", studioTokenName, "--scopes", strings.Join(studioScopes, ","),
		"--days", strconv.Itoa(studioTokenDays))
	if err != nil {
		return "", err
	}
	var ans struct {
		Token  string `json:"token"`
		Record struct {
			ID string `json:"id"`
		} `json:"record"`
	}
	if err := json.Unmarshal(raw, &ans); err != nil || ans.Token == "" {
		return "", errors.New("the site answered an invalid token")
	}
	if err := h.opts.Managed.Secrets.PutStudioToken(p.ID, ans.Token); err != nil {
		return "", err
	}
	if ans.Record.ID != "" {
		h.revokeOldStudioTokens(ctx, p, ans.Record.ID)
	}
	return ans.Token, nil
}

// revokeOldStudioTokens revokes every live Studio token of the site except keep (best effort: a failure only leaves
// an old token to expire on its own).
func (h *Host) revokeOldStudioTokens(ctx context.Context, p store.Project, keep string) {
	raw, err := h.siteCommand(ctx, p, "managed:token-list")
	if err != nil {
		return
	}
	var ans struct {
		Data []siteToken `json:"data"`
	}
	if json.Unmarshal(raw, &ans) != nil {
		return
	}
	for _, t := range ans.Data {
		if t.Name != studioTokenName || t.ID == keep || t.RevokedAt != "" || !tokenIDRe.MatchString(t.ID) {
			continue
		}
		if _, err := h.siteCommand(ctx, p, "managed:token-revoke", t.ID); err != nil {
			h.opts.Log(fmt.Sprintf("managed %s: could not revoke an old Studio token: %v", p.ID, err))
		}
	}
}

// siteResponse is one answer of the site's API.
type siteResponse struct {
	status int
	header http.Header
	body   []byte
}

// siteCall calls the site's API (path below /api/v1, or /media/...) with the Studio token; a 401 reissues the token
// once and retries, and so does a 403 on the graph (a token issued before the Studio asked for graph:read).
func (h *Host) siteCall(ctx context.Context, p store.Project, method, path string, body []byte, contentType, source string) (siteResponse, error) {
	base, hostName, err := h.siteTarget(p)
	if err != nil {
		return siteResponse{}, err
	}
	client := h.managed.siteClient
	if client == nil {
		client = &http.Client{Timeout: 2 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	for attempt := 0; attempt < 2; attempt++ {
		tok, err := h.studioToken(ctx, p, attempt > 0)
		if err != nil {
			return siteResponse{}, err
		}
		req, err := http.NewRequestWithContext(ctx, method, base.String()+path, bytes.NewReader(body))
		if err != nil {
			return siteResponse{}, err
		}
		req.Host = hostName
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Accept", "application/json")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		if source != "" {
			req.Header.Set("X-Buildy-Source", source)
		}
		res, err := client.Do(req)
		if err != nil {
			return siteResponse{}, fmt.Errorf("the site did not answer: %v", errors.Unwrap(err))
		}
		raw, err := io.ReadAll(io.LimitReader(res.Body, siteBodyMax+1))
		_ = res.Body.Close()
		if err != nil {
			return siteResponse{}, err
		}
		if len(raw) > siteBodyMax {
			return siteResponse{}, errors.New("the site's answer is too large")
		}
		stale := res.StatusCode == http.StatusUnauthorized ||
			(res.StatusCode == http.StatusForbidden && strings.HasPrefix(path, "/api/v1/graph"))
		if stale && attempt == 0 && strings.HasPrefix(path, "/api/") {
			continue
		}
		return siteResponse{status: res.StatusCode, header: res.Header, body: raw}, nil
	}
	return siteResponse{}, errors.New("the site refuses the Studio's token")
}

// contentProxy answers one site API call for the Studio. target is the path below /api/v1 with :entry filled in from
// the route; list queries pass on the known parameters only.
func (h *Host) contentProxy(method, target string) HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request, prm Params) {
		p, ok := h.managedProjectOn(w, prm)
		if !ok {
			return
		}
		path := target
		if strings.Contains(path, ":entry") {
			id := prm["entry"]
			if !entryIDRe.MatchString(id) {
				WriteError(w, http.StatusBadRequest, "Invalid entry id")
				return
			}
			path = strings.ReplaceAll(path, ":entry", id)
		}
		if method == "GET" {
			q := url.Values{}
			for _, k := range listQuery {
				if v := r.URL.Query().Get(k); v != "" && len(v) <= 200 {
					q.Set(k, v)
				}
			}
			if len(q) > 0 {
				sep := "?"
				if strings.Contains(path, "?") {
					sep = "&"
				}
				path += sep + q.Encode()
			}
		}
		var body []byte
		if method == "POST" || method == "PUT" {
			raw, err := io.ReadAll(io.LimitReader(r.Body, siteBodyMax+1))
			if err != nil || len(raw) > siteBodyMax {
				WriteError(w, http.StatusRequestEntityTooLarge, "The request is too large")
				return
			}
			if !json.Valid(raw) {
				WriteError(w, http.StatusBadRequest, "Invalid request")
				return
			}
			body = raw
		}
		source := ""
		if method != "GET" {
			source = "studio"
			if r.URL.Query().Get("source") == "agent" {
				source = "agent"
			}
		}
		ctype := ""
		if body != nil {
			ctype = "application/json"
		}
		res, err := h.siteCall(r.Context(), p, method, "/api/v1"+path, body, ctype, source)
		if err != nil {
			status := http.StatusBadGateway
			if errors.Is(err, errSiteDown) {
				status = http.StatusConflict
			}
			WriteError(w, status, redactManaged(err.Error()))
			return
		}
		h.relaySite(w, res)
	}
}

// relaySite writes the site's JSON answer; an error answer also gets the host's `error` field (the Studio's banner).
func (h *Host) relaySite(w http.ResponseWriter, res siteResponse) {
	if res.status == http.StatusNoContent {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if et := res.header.Get("ETag"); et != "" {
		w.Header().Set("ETag", et)
	}
	if pol := res.header.Get("X-Buildy-Conflict-Policy"); pol != "" {
		w.Header().Set("X-Buildy-Conflict-Policy", pol)
	}
	w.Header().Set("Cache-Control", "no-store")
	if res.status >= 400 {
		var problem map[string]any
		if json.Unmarshal(res.body, &problem) != nil || problem == nil {
			WriteError(w, res.status, fmt.Sprintf("The site answered %d", res.status))
			return
		}
		if _, ok := problem["error"]; !ok {
			msg, _ := problem["message"].(string)
			if msg == "" {
				msg = fmt.Sprintf("The site answered %d", res.status)
			}
			problem["error"] = msg
		}
		WriteJSON(w, res.status, problem)
		return
	}
	if !json.Valid(res.body) {
		WriteError(w, http.StatusBadGateway, "The site answered something that is not JSON")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(res.status)
	_, _ = w.Write(res.body)
}

// contentMedia answers one uploaded image of the site (the editor shows them; /media is not public on a preview).
func (h *Host) contentMedia(w http.ResponseWriter, r *http.Request, prm Params) {
	p, ok := h.managedProjectOn(w, prm)
	if !ok {
		return
	}
	file := prm["file"]
	if !mediaFileRe.MatchString(file) {
		WriteError(w, http.StatusNotFound, "No such image")
		return
	}
	res, err := h.siteCall(r.Context(), p, "GET", "/media/"+file, nil, "", "")
	if err != nil {
		WriteError(w, http.StatusBadGateway, redactManaged(err.Error()))
		return
	}
	ctype := res.header.Get("Content-Type")
	if res.status != http.StatusOK || !strings.HasPrefix(ctype, "image/") || strings.Contains(ctype, "svg") {
		WriteError(w, http.StatusNotFound, "No such image")
		return
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, max-age=3600")
	w.Header().Set("Content-Security-Policy", "default-src 'none'")
	_, _ = w.Write(res.body)
}

// Draft is an article as the built-in agent edits it.
type Draft struct {
	Title   string `json:"title"`
	Excerpt string `json:"excerpt"`
	Cover   string `json:"cover"`
	Content string `json:"content"`
}

// draftMedia is an image the agent may use (from the site's media list).
type draftMedia struct {
	URL string `json:"url"`
	Alt string `json:"alt"`
}

// draftFile renders a draft: a front matter block (JSON-quoted values) and the Markdown body.
func draftFile(d Draft) []byte {
	q := func(s string) string { b, _ := json.Marshal(s); return string(b) }
	return []byte("---\ntitle: " + q(d.Title) + "\nexcerpt: " + q(d.Excerpt) + "\ncover: " + q(d.Cover) + "\n---\n\n" + strings.TrimLeft(d.Content, "\n"))
}

// parseDraft reads a draft back; the agent may have rewritten the front matter in plain YAML.
func parseDraft(raw string) Draft {
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	var d Draft
	if !strings.HasPrefix(raw, "---\n") {
		d.Content = raw
		return d
	}
	end := strings.Index(raw[4:], "\n---")
	if end < 0 {
		d.Content = raw
		return d
	}
	head, body := raw[4:4+end], raw[4+end+4:]
	body = strings.TrimPrefix(body, "\n")
	for _, line := range strings.Split(head, "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		if strings.HasPrefix(v, `"`) {
			var s string
			if json.Unmarshal([]byte(v), &s) == nil {
				v = s
			}
		} else if strings.HasPrefix(v, "'") && strings.HasSuffix(v, "'") && len(v) >= 2 {
			v = strings.ReplaceAll(v[1:len(v)-1], "''", "'")
		}
		switch strings.TrimSpace(k) {
		case "title":
			d.Title = v
		case "excerpt":
			d.Excerpt = v
		case "cover":
			d.Cover = v
		}
	}
	d.Content = strings.TrimLeft(body, "\n")
	return d
}

// draftSession checks the route's chat and entry and answers the chat's work folder.
func (h *Host) draftSession(w http.ResponseWriter, prm Params) (store.Project, string, string, bool) {
	p, ok := h.managedProjectOn(w, prm)
	if !ok {
		return p, "", "", false
	}
	if !sessionIDRe.MatchString(prm["sid"]) || !entryIDRe.MatchString(prm["entry"]) {
		WriteError(w, http.StatusBadRequest, "Invalid chat or entry id")
		return p, "", "", false
	}
	s, err := h.opts.Store.Session(p.ID, prm["sid"])
	if err != nil {
		WriteError(w, http.StatusNotFound, "Chat not found")
		return p, "", "", false
	}
	return p, h.sessionDir(p, s), contentDir + "/" + prm["entry"] + ".md", true
}

func (h *Host) putDraft(w http.ResponseWriter, r *http.Request, prm Params) {
	p, dir, rel, ok := h.draftSession(w, prm)
	if !ok {
		return
	}
	var body struct {
		Draft
		Media []draftMedia `json:"media"`
	}
	if err := readJSON(r, draftMax, &body); err != nil {
		WriteError(w, http.StatusBadRequest, "Invalid request")
		return
	}
	var media strings.Builder
	media.WriteString("# Images of this site\n\nUse them as ![alt](url) in the article. Do not invent other image URLs.\n\n")
	for i, m := range body.Media {
		if i >= 200 || !strings.HasPrefix(m.URL, "/media/") || strings.ContainsAny(m.URL, " ()\n") {
			continue
		}
		alt := strings.NewReplacer("\n", " ", "]", "", "[", "").Replace(m.Alt)
		media.WriteString("- ![" + alt + "](" + m.URL + ")\n")
	}
	files := map[string][]byte{rel: draftFile(body.Draft), contentDir + "/media.md": []byte(media.String())}
	if err := writeWorkFiles(dir, files); err != nil {
		WriteError(w, http.StatusInternalServerError, "Could not write the draft: "+err.Error())
		return
	}
	_ = excludeFromGit(p.Path, "/"+previewReportDir+"/")
	WriteJSON(w, http.StatusOK, map[string]any{"path": rel})
}

func (h *Host) getDraft(w http.ResponseWriter, _ *http.Request, prm Params) {
	_, dir, rel, ok := h.draftSession(w, prm)
	if !ok {
		return
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		WriteError(w, http.StatusNotFound, "No draft")
		return
	}
	defer root.Close()
	f, err := root.Open(rel)
	if err != nil {
		WriteError(w, http.StatusNotFound, "No draft")
		return
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		WriteError(w, http.StatusNotFound, "No draft")
		return
	}
	raw, err := io.ReadAll(io.LimitReader(f, draftMax+1))
	if err != nil || len(raw) > draftMax {
		WriteError(w, http.StatusRequestEntityTooLarge, "The draft is too large")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	WriteJSON(w, http.StatusOK, parseDraft(string(raw)))
}

// writeWorkFiles writes files below dir through os.Root (the agent owns the folder and may have put links there).
func writeWorkFiles(dir string, files map[string][]byte) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	for _, d := range []string{previewReportDir, contentDir} {
		if st, err := root.Lstat(d); err == nil && !st.IsDir() {
			if err := root.Remove(d); err != nil {
				return err
			}
		}
		if err := root.Mkdir(d, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
	}
	for rel, body := range files {
		_ = root.Remove(rel)
		f, err := root.OpenFile(rel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			return err
		}
		_, werr := f.Write(body)
		if cerr := f.Close(); werr == nil {
			werr = cerr
		}
		if werr != nil {
			return werr
		}
	}
	return nil
}
