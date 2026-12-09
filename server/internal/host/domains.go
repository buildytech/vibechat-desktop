package host

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/idna"
	"golang.org/x/net/publicsuffix"

	"github.com/buildytech/vibechat-desktop/server/internal/godev"
	"github.com/buildytech/vibechat-desktop/server/internal/live"
	"github.com/buildytech/vibechat-desktop/server/internal/store"
	"github.com/buildytech/vibechat-desktop/server/internal/templates"
)

// Custom domains and published sites (ADR 0020). A project gets one domain (Regular license; an apex also answers
// on www, which redirects to it). The owner proves the domain with a TXT token and routes it to the server with a
// CNAME to the sites target (or A records at an apex). Publish builds the managed site's release binary and runs it
// in production (package live); the gateway sends the verified domain there and nowhere else. The preview never
// serves a custom domain.

// SitesOptions turn custom domains on (vibechat-server with a public gateway); nil = off (the desktop app).
type SitesOptions struct {
	// Target is the CNAME target of custom domains (e.g. sites.buildy.tw): its A records are this server.
	Target string
	// Addresses are the server's public IPv4 addresses (the apex A records); empty = the target's A records.
	Addresses []string
	// StudioHosts are the Studio's own domains and PreviewSuffix the public preview suffix: refused as custom domains.
	StudioHosts   []string
	PreviewSuffix string
	// Tier is the license tier (regular | extended) reported to the Studio.
	Tier string
	// Live runs the production processes; Resolver answers DNS (nil = net.DefaultResolver).
	Live     *live.Manager
	Resolver Resolver
}

// Resolver is the part of net.Resolver the DNS check uses.
type Resolver interface {
	LookupTXT(ctx context.Context, name string) ([]string, error)
	LookupIP(ctx context.Context, network, host string) ([]net.IP, error)
}

const (
	verifyLabel  = "_buildy-verify"
	verifyPrefix = "buildy-verify="
	liveDir      = ".vibechat/live"
	// verifiedFailLimit: DNS checks in a row that fail before a verified domain falls back to error.
	verifiedFailLimit = 3
)

// siteRun is a publish in flight or its last outcome (memory only; the intent is store.Site).
type siteRun struct {
	state string // building | starting | live | failed
	step  string
	err   string
}

type sitesState struct {
	mu       sync.Mutex
	runs     map[string]*siteRun
	starting sync.Map // project id -> struct{}: a revive in flight
	addrMu   sync.Mutex
	addrAt   time.Time
	addrs    []string
	wwwMu    sync.Mutex
	wwwOK    map[string]time.Time // www name -> when its DNS was seen pointing here
	wwwNo    map[string]time.Time // www name -> when its DNS was last seen not pointing here (no lookup per handshake)
}

func (h *Host) registerDomains() {
	h.router.Handle("GET /projects/:id/domains", h.getDomains)
	h.router.Handle("POST /projects/:id/domains", h.setDomain)
	h.router.Handle("POST /projects/:id/domains/verify", h.verifyDomain)
	h.router.Handle("POST /projects/:id/domains/remove", h.removeDomain)
	h.router.Handle("POST /projects/:id/publish", h.publishSite)
	h.router.Handle("POST /projects/:id/unpublish", h.unpublishSite)
	h.sites.runs = map[string]*siteRun{}
	h.sites.wwwOK = map[string]time.Time{}
	h.sites.wwwNo = map[string]time.Time{}
	if h.opts.Sites != nil {
		go h.sitesLoop()
	}
}

func (h *Host) resolver() Resolver {
	if h.opts.Sites != nil && h.opts.Sites.Resolver != nil {
		return h.opts.Sites.Resolver
	}
	return net.DefaultResolver
}

var labelRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// normalizeDomain checks a domain the owner typed and answers its lower-case ASCII form.
func (h *Host) normalizeDomain(raw string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if i := strings.Index(s, "://"); i >= 0 {
		s = s[i+3:]
	}
	if i := strings.IndexAny(s, "/?#"); i >= 0 {
		s = s[:i]
	}
	s = strings.TrimSuffix(s, ".")
	if hh, _, err := net.SplitHostPort(s); err == nil {
		s = hh
	}
	ascii, err := idna.Lookup.ToASCII(s)
	if err != nil {
		return "", fmt.Errorf("%q is not a valid domain name", raw)
	}
	s = ascii
	if s == "" || len(s) > 253 || net.ParseIP(strings.Trim(s, "[]")) != nil {
		return "", fmt.Errorf("%q is not a domain name", raw)
	}
	labels := strings.Split(s, ".")
	if len(labels) < 2 {
		return "", errors.New("enter a full domain name such as example.com")
	}
	for _, l := range labels {
		if !labelRe.MatchString(l) {
			return "", fmt.Errorf("%q is not a valid domain name", raw)
		}
	}
	etld1, err := publicsuffix.EffectiveTLDPlusOne(s)
	if err != nil || etld1 == "" {
		return "", fmt.Errorf("%s is a public suffix, not a domain you can own", s)
	}
	under := func(name string) bool {
		name = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(name), "."))
		return name != "" && (s == name || strings.HasSuffix(s, "."+name))
	}
	if under("localhost") {
		return "", errors.New("localhost names cannot be custom domains")
	}
	if o := h.opts.Sites; o != nil {
		if under(o.Target) {
			return "", fmt.Errorf("%s is this server's own sites name", s)
		}
		if under(o.PreviewSuffix) {
			return "", errors.New("preview names cannot be custom domains")
		}
		for _, sh := range o.StudioHosts {
			if hh, _, err := net.SplitHostPort(sh); err == nil {
				sh = hh
			}
			if under(sh) {
				return "", errors.New("the Studio's own domain cannot be a custom domain")
			}
		}
	}
	return s, nil
}

func isApex(host string) bool {
	e, err := publicsuffix.EffectiveTLDPlusOne(host)
	return err == nil && e == host
}

func (h *Host) sameSiteWithStudio(host string) bool {
	if h.opts.Sites == nil {
		return false
	}
	e, err := publicsuffix.EffectiveTLDPlusOne(host)
	if err != nil {
		return false
	}
	for _, sh := range h.opts.Sites.StudioHosts {
		if hh, _, err := net.SplitHostPort(sh); err == nil {
			sh = hh
		}
		if se, err := publicsuffix.EffectiveTLDPlusOne(strings.ToLower(sh)); err == nil && se == e {
			return true
		}
	}
	return false
}

func newToken() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// targetAddrs are the IPv4 addresses a custom domain must resolve to (configured, else the target's A records,
// cached for five minutes).
func (h *Host) targetAddrs(ctx context.Context) []string {
	o := h.opts.Sites
	if o == nil {
		return nil
	}
	if len(o.Addresses) > 0 {
		return o.Addresses
	}
	st := &h.sites
	st.addrMu.Lock()
	defer st.addrMu.Unlock()
	if time.Since(st.addrAt) < 5*time.Minute && len(st.addrs) > 0 {
		return st.addrs
	}
	ips, err := h.resolver().LookupIP(ctx, "ip4", o.Target)
	if err != nil || len(ips) == 0 {
		return st.addrs
	}
	st.addrs = st.addrs[:0]
	for _, ip := range ips {
		st.addrs = append(st.addrs, ip.String())
	}
	st.addrAt = time.Now()
	return st.addrs
}

// pointsHere: name resolves (A, or a CNAME chain to A) to the server's addresses only, and has no AAAA the server
// does not have. The message says what is wrong.
func (h *Host) pointsHere(ctx context.Context, name string) (bool, string) {
	want := h.targetAddrs(ctx)
	if len(want) == 0 {
		return false, "the server cannot resolve its own sites name " + h.opts.Sites.Target + " right now"
	}
	ips, _ := h.resolver().LookupIP(ctx, "ip4", name)
	if len(ips) == 0 {
		return false, name + " has no CNAME or A record yet"
	}
	var wrong []string
	for _, ip := range ips {
		if !hasAddr(want, ip.String()) {
			wrong = append(wrong, ip.String())
		}
	}
	if len(wrong) > 0 {
		return false, fmt.Sprintf("%s points at %s, not at %s (%s)", name, strings.Join(wrong, ", "), h.opts.Sites.Target, strings.Join(want, ", "))
	}
	if v6, _ := h.resolver().LookupIP(ctx, "ip6", name); len(v6) > 0 {
		if t6, _ := h.resolver().LookupIP(ctx, "ip6", h.opts.Sites.Target); len(t6) == 0 {
			return false, name + " has an AAAA record: remove it (this server has no IPv6)"
		}
	}
	return true, ""
}

func hasAddr(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// checkDNS answers whether d is verified now (TXT token and routing) and, if not, why.
func (h *Host) checkDNS(ctx context.Context, d store.Domain) (bool, string) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var problems []string
	txts, _ := h.resolver().LookupTXT(ctx, verifyLabel+"."+d.Host)
	found := false
	for _, t := range txts {
		if strings.TrimSpace(strings.Trim(t, `"`)) == verifyPrefix+d.Token {
			found = true
		}
	}
	if !found {
		problems = append(problems, fmt.Sprintf("the TXT record %s.%s = %s%s is missing", verifyLabel, d.Host, verifyPrefix, d.Token))
	}
	if ok, why := h.pointsHere(ctx, d.Host); !ok {
		problems = append(problems, why)
	}
	if len(problems) > 0 {
		return false, strings.ToUpper(problems[0][:1]) + strings.Join(problems, "; ")[1:] + "."
	}
	return true, ""
}

// applyCheck runs the DNS check of the project's domain, stores the outcome and, when it verifies, takes the domain
// from any other project that had it (last write wins on the Regular license).
func (h *Host) applyCheck(ctx context.Context, projectID string) (store.Domain, error) {
	doms, _ := h.opts.Store.Domains()
	d, ok := doms[projectID]
	if !ok {
		return d, store.ErrNotFound
	}
	ok, why := h.checkDNS(ctx, d)
	// A newer check may have replaced the record meanwhile (the owner set another domain): keep the newer one.
	cur, _ := h.opts.Store.Domains()
	if c, still := cur[projectID]; !still || c.Host != d.Host || c.Token != d.Token {
		return c, nil
	}
	d.CheckedAt = store.Now()
	switch {
	case ok:
		if d.Status != store.DomainVerified {
			d.VerifiedAt = d.CheckedAt
			h.opts.Log("domain " + d.Host + ": verified for project " + projectID)
		}
		d.Status, d.Error, d.Fails = store.DomainVerified, "", 0
	case d.Status == store.DomainVerified && d.Fails+1 < verifiedFailLimit:
		d.Fails++ // a verified domain survives a passing DNS hiccup
		d.Error = why
	default:
		if d.Status == store.DomainVerified {
			h.opts.Log("domain " + d.Host + ": DNS no longer points here, serving stops")
		}
		d.Status, d.Error = store.DomainError, why
		if d.VerifiedAt == "" {
			d.Status = store.DomainPending
		}
	}
	if err := h.opts.Store.PutDomain(projectID, d); err != nil {
		return d, err
	}
	if d.Status == store.DomainVerified {
		for pid, other := range doms {
			if pid != projectID && other.Host == d.Host {
				h.opts.Log("domain " + d.Host + ": moved from project " + pid + " to " + projectID)
				h.stopSite(pid)
				_ = h.opts.Store.DropDomain(pid)
			}
		}
	}
	return d, nil
}

// sitesLoop rechecks DNS by itself: pending domains often in their first day, then less; verified ones every six
// hours. It also starts the published sites after a server start.
func (h *Host) sitesLoop() {
	time.Sleep(3 * time.Second)
	h.reviveAllSites()
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for range t.C {
		doms, _ := h.opts.Store.Domains()
		for pid, d := range doms {
			if due(d, time.Now()) {
				_, _ = h.applyCheck(context.Background(), pid)
			}
		}
	}
}

func due(d store.Domain, now time.Time) bool {
	checked, _ := time.Parse(time.RFC3339, d.CheckedAt)
	created, _ := time.Parse(time.RFC3339, d.CreatedAt)
	age := now.Sub(created)
	var every time.Duration
	switch {
	case d.Status == store.DomainVerified:
		every = 6 * time.Hour
		if d.Fails > 0 {
			every = 10 * time.Minute
		}
	case age < time.Hour:
		every = time.Minute
	case age < 24*time.Hour:
		every = 10 * time.Minute
	case age < 7*24*time.Hour:
		every = time.Hour
	default:
		return false // the owner presses Check DNS now
	}
	return now.Sub(checked) >= every
}

// lookupHost finds the project that owns name: its verified domain, or the www of a verified apex (www true).
func lookupHost(doms map[string]store.Domain, name string) (pid string, d store.Domain, www bool) {
	for id, x := range doms {
		if x.Status == store.DomainVerified && x.Host == name {
			return id, x, false
		}
	}
	if apex, ok := strings.CutPrefix(name, "www."); ok {
		for id, x := range doms {
			if x.Status == store.DomainVerified && x.Host == apex && isApex(apex) {
				return id, x, true
			}
		}
	}
	return "", store.Domain{}, false
}

func hostName(hostport string) (string, bool) {
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(hostport), "."))
	if hh, port, err := net.SplitHostPort(h); err == nil {
		if port != "443" && port != "80" {
			return "", false
		}
		h = strings.TrimSuffix(hh, ".")
	}
	return h, h != ""
}

// ServeSite answers a request for a custom domain (preview.SiteRouter): the published production site, a redirect
// from www to an apex, or a neutral page. It answers false for any name that is not a verified custom domain.
func (h *Host) ServeSite(w http.ResponseWriter, r *http.Request) bool {
	if h.opts.Sites == nil {
		return false
	}
	name, ok := hostName(r.Host)
	if !ok {
		return false
	}
	doms, siteRecs := h.opts.Store.Domains()
	pid, d, www := lookupHost(doms, name)
	if pid == "" {
		return false
	}
	if !siteRecs[pid].Published {
		page(w, http.StatusNotFound, live.NotFoundPage)
		return true
	}
	if www {
		http.Redirect(w, r, "https://"+d.Host+r.URL.RequestURI(), http.StatusPermanentRedirect)
		return true
	}
	if strings.HasPrefix(r.URL.Path, "/.well-known/vibechat/") {
		page(w, http.StatusNotFound, live.NotFoundPage)
		return true
	}
	hd := h.opts.Sites.Live.Handler(pid)
	if hd == nil {
		go h.reviveSite(pid)
		w.Header().Set("Retry-After", "10")
		page(w, http.StatusServiceUnavailable, live.UnavailablePage)
		return true
	}
	hd.ServeHTTP(w, r)
	return true
}

func page(w http.ResponseWriter, status int, html string) {
	w.Header().Set("content-type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(html))
}

// AllowCert is the on-demand TLS answer for a custom domain (preview.SiteRouter): a verified domain of a published
// site, or its www when the www name points at this server.
func (h *Host) AllowCert(domain string) bool {
	if h.opts.Sites == nil {
		return false
	}
	name, ok := hostName(domain)
	if !ok {
		return false
	}
	doms, recs := h.opts.Store.Domains()
	pid, _, www := lookupHost(doms, name)
	if pid == "" || !recs[pid].Published {
		return false
	}
	if !www {
		return true
	}
	st := &h.sites
	st.wwwMu.Lock()
	seen, ok := st.wwwOK[name]
	st.wwwMu.Unlock()
	if ok && time.Since(seen) < 10*time.Minute {
		return true
	}
	// A refusal is remembered for a minute: handshakes for a www name that does not point here (many, from a scanner)
	// do not each cost a DNS lookup.
	st.wwwMu.Lock()
	no, refused := st.wwwNo[name]
	st.wwwMu.Unlock()
	if refused && time.Since(no) < time.Minute {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if here, _ := h.pointsHere(ctx, name); !here {
		st.wwwMu.Lock()
		if len(st.wwwNo) > 1000 {
			clear(st.wwwNo)
		}
		st.wwwNo[name] = time.Now()
		st.wwwMu.Unlock()
		return false
	}
	st.wwwMu.Lock()
	st.wwwOK[name] = time.Now()
	st.wwwMu.Unlock()
	return true
}

func (h *Host) domainsAnswer(ctx context.Context, p store.Project) map[string]any {
	o := h.opts.Sites
	out := map[string]any{"available": o != nil, "target": "", "addresses": []string{}, "tier": "regular", "domain": nil,
		"site": map[string]any{"state": "off"}, "canPublish": false}
	if o == nil {
		out["reason"] = "Custom domains need a BuildY server with a public address (vibechat-server --sites-target)."
		return out
	}
	addrs := h.targetAddrs(ctx)
	out["target"], out["addresses"] = o.Target, append([]string{}, addrs...)
	if o.Tier != "" {
		out["tier"] = o.Tier
	}
	doms, recs := h.opts.Store.Domains()
	d, hasDomain := doms[p.ID]
	if hasDomain {
		apex := isApex(d.Host)
		var records []map[string]string
		if apex {
			for _, a := range addrs {
				records = append(records, map[string]string{"type": "A", "name": d.Host, "value": a, "purpose": "route"})
			}
			if len(addrs) == 0 {
				records = append(records, map[string]string{"type": "A", "name": d.Host, "value": "(the A records of " + o.Target + ")", "purpose": "route"})
			}
		} else {
			records = append(records, map[string]string{"type": "CNAME", "name": d.Host, "value": o.Target, "purpose": "route"})
		}
		records = append(records, map[string]string{"type": "TXT", "name": verifyLabel + "." + d.Host, "value": verifyPrefix + d.Token, "purpose": "verify"})
		dom := map[string]any{"host": d.Host, "apex": apex, "status": d.Status, "records": records}
		if apex {
			dom["www"] = "www." + d.Host
			records = append(records, map[string]string{"type": "CNAME", "name": "www." + d.Host, "value": o.Target, "purpose": "www"})
			dom["records"] = records
		}
		if d.Error != "" {
			dom["error"] = d.Error
		}
		if h.sameSiteWithStudio(d.Host) {
			dom["sameSiteWithStudio"] = true
		}
		if d.CheckedAt != "" {
			dom["checkedAt"] = d.CheckedAt
		}
		if d.VerifiedAt != "" {
			dom["verifiedAt"] = d.VerifiedAt
		}
		out["domain"] = dom
	}
	rec := recs[p.ID]
	site := map[string]any{"state": "off"}
	h.sites.mu.Lock()
	run := h.sites.runs[p.ID]
	h.sites.mu.Unlock()
	switch {
	case run != nil && (run.state == "building" || run.state == "starting"):
		site["state"], site["step"] = run.state, run.step
	case rec.Published && o.Live.Running(p.ID):
		site["state"] = "live"
	case rec.Published:
		site["state"] = "starting"
		if run != nil && run.state == "failed" {
			site["state"] = "failed"
		}
	case run != nil && run.state == "failed":
		site["state"] = "failed"
	}
	if run != nil && run.err != "" {
		site["error"] = run.err
	}
	if rec.Published {
		site["url"] = "https://" + rec.Host + "/"
		site["publishedAt"] = rec.PublishedAt
	}
	out["site"] = site
	blocked := h.publishBlocked(p, d, hasDomain)
	out["canPublish"] = blocked == ""
	if blocked != "" {
		out["publishBlocked"] = blocked
	}
	return out
}

func (h *Host) publishBlocked(p store.Project, d store.Domain, hasDomain bool) string {
	switch {
	case !hasDomain:
		return "Add a domain and its DNS records first."
	case d.Status != store.DomainVerified:
		return "Publish needs a verified domain: add the DNS records and check them."
	case !h.managedOn(p.ID):
		return "Publish needs a managed site (Project settings > Managed mode): the published site shares its PostgreSQL database with the preview."
	}
	tpl, ok := h.template(p.TemplateID)
	if !ok {
		return "The project's template is not part of this build."
	}
	if err := starterSupported(p, tpl); err != nil {
		return "Publish supports the Laravel starters only: " + err.Error()
	}
	if _, err := h.siteBuildFor(p, tpl); err != nil {
		return err.Error()
	}
	// Site variables (ADR 0022): the project's files here; the records are checked when Publish starts.
	if names, err := h.macrosLeft(context.Background(), p, false); err == nil {
		return macrosGate(names)
	}
	return ""
}

func (h *Host) getDomains(w http.ResponseWriter, r *http.Request, prm Params) {
	p, ok := h.project(w, prm["id"])
	if !ok {
		return
	}
	WriteJSON(w, http.StatusOK, h.domainsAnswer(r.Context(), p))
}

func (h *Host) setDomain(w http.ResponseWriter, r *http.Request, prm Params) {
	p, ok := h.project(w, prm["id"])
	if !ok {
		return
	}
	if h.opts.Sites == nil {
		WriteError(w, http.StatusConflict, "Custom domains are not available on this host")
		return
	}
	var body struct {
		Host string `json:"host"`
	}
	if err := readJSON(r, 4<<10, &body); err != nil {
		WriteError(w, http.StatusBadRequest, "Send { host }")
		return
	}
	name, err := h.normalizeDomain(body.Host)
	if err != nil {
		WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	doms, _ := h.opts.Store.Domains()
	if cur, ok := doms[p.ID]; ok && cur.Host == name {
		WriteJSON(w, http.StatusOK, h.domainsAnswer(r.Context(), p))
		return
	}
	if h.siteBusy(p.ID) {
		WriteError(w, http.StatusConflict, "A publish is running: wait for it to finish")
		return
	}
	// A new domain ends the old one's site: the production process answers only its own APP_URL host.
	h.stopSite(p.ID)
	if err := h.opts.Store.PutSite(p.ID, store.Site{}); err != nil {
		WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	d := store.Domain{Host: name, Token: newToken(), Status: store.DomainPending, CreatedAt: store.Now()}
	if err := h.opts.Store.PutDomain(p.ID, d); err != nil {
		WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	h.opts.Log("domain " + name + ": added to project " + p.ID)
	WriteJSON(w, http.StatusOK, h.domainsAnswer(r.Context(), p))
}

func (h *Host) verifyDomain(w http.ResponseWriter, r *http.Request, prm Params) {
	p, ok := h.project(w, prm["id"])
	if !ok {
		return
	}
	if h.opts.Sites == nil {
		WriteError(w, http.StatusConflict, "Custom domains are not available on this host")
		return
	}
	if _, err := h.applyCheck(r.Context(), p.ID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			WriteError(w, http.StatusConflict, "The project has no domain: add one first")
			return
		}
		WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	WriteJSON(w, http.StatusOK, h.domainsAnswer(r.Context(), p))
}

func (h *Host) removeDomain(w http.ResponseWriter, r *http.Request, prm Params) {
	p, ok := h.project(w, prm["id"])
	if !ok {
		return
	}
	if h.opts.Sites == nil {
		WriteError(w, http.StatusConflict, "Custom domains are not available on this host")
		return
	}
	if h.siteBusy(p.ID) {
		WriteError(w, http.StatusConflict, "A publish is running: wait for it to finish")
		return
	}
	h.stopSite(p.ID)
	if err := h.opts.Store.DropDomain(p.ID); err != nil {
		WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	h.sites.mu.Lock()
	delete(h.sites.runs, p.ID)
	h.sites.mu.Unlock()
	h.opts.Log("domain: removed from project " + p.ID)
	WriteJSON(w, http.StatusOK, h.domainsAnswer(r.Context(), p))
}

func (h *Host) siteBusy(id string) bool {
	h.sites.mu.Lock()
	defer h.sites.mu.Unlock()
	r := h.sites.runs[id]
	return r != nil && (r.state == "building" || r.state == "starting")
}

func (h *Host) setRun(id, state, step, msg string) {
	h.sites.mu.Lock()
	h.sites.runs[id] = &siteRun{state: state, step: step, err: msg}
	h.sites.mu.Unlock()
}

func (h *Host) publishSite(w http.ResponseWriter, r *http.Request, prm Params) {
	p, ok := h.project(w, prm["id"])
	if !ok {
		return
	}
	if code, msg := h.startPublish(p); code != 0 {
		WriteError(w, code, msg)
		return
	}
	WriteJSON(w, http.StatusAccepted, h.domainsAnswer(r.Context(), p))
}

// startPublish starts a production build of p in the background; a non-zero code is why it cannot start.
func (h *Host) startPublish(p store.Project) (int, string) {
	if h.opts.Sites == nil {
		return http.StatusConflict, "Custom domains are not available on this host"
	}
	doms, _ := h.opts.Store.Domains()
	d, has := doms[p.ID]
	if why := h.publishBlocked(p, d, has); why != "" {
		return http.StatusConflict, why
	}
	names, err := h.macrosLeft(context.Background(), p, true)
	if err != nil {
		return http.StatusConflict, "Publish checks the site variables in the site's records, and they cannot be read: " + redactManaged(err.Error())
	}
	if why := macrosGate(names); why != "" {
		return http.StatusConflict, why
	}
	h.sites.mu.Lock()
	if r := h.sites.runs[p.ID]; r != nil && (r.state == "building" || r.state == "starting") {
		h.sites.mu.Unlock()
		return http.StatusConflict, "A publish is already running"
	}
	h.sites.runs[p.ID] = &siteRun{state: "building", step: "Building the production version"}
	h.sites.mu.Unlock()
	go func() {
		if err := h.publishProject(context.Background(), p, d.Host, true); err != nil {
			h.opts.Log("publish " + p.ID + ": " + redactManaged(err.Error()))
		}
	}()
	return 0, ""
}

func (h *Host) unpublishSite(w http.ResponseWriter, r *http.Request, prm Params) {
	p, ok := h.project(w, prm["id"])
	if !ok {
		return
	}
	if h.opts.Sites == nil {
		WriteError(w, http.StatusConflict, "Custom domains are not available on this host")
		return
	}
	if h.siteBusy(p.ID) {
		WriteError(w, http.StatusConflict, "A publish is running: wait for it to finish")
		return
	}
	h.stopSite(p.ID)
	_, recs := h.opts.Store.Domains()
	rec := recs[p.ID]
	if err := h.opts.Store.PutSite(p.ID, store.Site{Host: rec.Host}); err != nil {
		WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	h.sites.mu.Lock()
	delete(h.sites.runs, p.ID)
	h.sites.mu.Unlock()
	h.opts.Log("publish " + p.ID + ": unpublished")
	WriteJSON(w, http.StatusOK, h.domainsAnswer(r.Context(), p))
}

// stopSite ends the project's production process (no process, no change).
func (h *Host) stopSite(id string) {
	if h.opts.Sites != nil && h.opts.Sites.Live != nil {
		h.opts.Sites.Live.Stop(id)
	}
}

// dropSite is a deleted project's cleanup.
func (h *Host) dropSite(id string) {
	h.stopSite(id)
	_ = h.opts.Store.DropDomain(id)
}

// publishProject builds (when build is set, or the binary is missing) and starts the production site of p on host, then
// records it as published. A failure keeps a site that already runs and reports why.
func (h *Host) publishProject(ctx context.Context, p store.Project, host string, build bool) error {
	fail := func(step string, err error) error {
		msg := redactManaged(err.Error())
		h.setRun(p.ID, "failed", step, msg)
		return err
	}
	tpl, ok := h.template(p.TemplateID)
	if !ok {
		return fail("", errors.New("the project's template is not part of this build"))
	}
	dsn, err := h.opts.Managed.Secrets.Get(p.ID)
	if err != nil || dsn == "" {
		return fail("", errors.New("the project is managed but its database URL is missing on this server"))
	}
	sb, err := h.siteBuildFor(p, tpl)
	if err != nil {
		return fail("", err)
	}
	if err := excludeFromGit(p.Path, "/"+liveDir+"/"); err != nil {
		h.opts.Log("publish: " + err.Error())
	}
	bin := filepath.Join(p.Path, filepath.FromSlash(liveDir), "site")
	if _, err := os.Stat(bin); err != nil {
		build = true
	}
	if build {
		h.setRun(p.ID, "building", "Building the production version", "")
		if err := h.buildRelease(ctx, p, tpl, sb, bin); err != nil {
			return fail("build", err)
		}
	}
	h.setRun(p.ID, "starting", "Starting the production site", "")
	spec := toolSpec(tpl)
	spec.Env = append(spec.Env, managedToolEnv(sb, dsn, h.managedRecord(p.ID).Locale)...)
	spec.Env = append(spec.Env, productionEnv(host, p.Path)...)
	// The mode's settings again after productionEnv (its APP_PRESET from the files must not win over a headless one).
	spec.Env = append(spec.Env, sb.siteEnv()...)
	err = h.opts.Sites.Live.Start(ctx, live.Spec{ID: p.ID, Dir: p.Path, Argv: []string{bin, "serve"}, Iso: spec, Host: host})
	if err != nil {
		return fail("start", err)
	}
	if err := h.opts.Store.PutSite(p.ID, store.Site{Published: true, Host: host, PublishedAt: store.Now()}); err != nil {
		h.stopSite(p.ID)
		return fail("start", err)
	}
	h.setRun(p.ID, "live", "", "")
	h.opts.Log("publish " + p.ID + ": live on https://" + host + "/")
	return nil
}

// productionEnv is what makes the starter a production site on host (the Laravel starters' deploy/site.env.example).
func productionEnv(host, dir string) []string {
	env := []string{"APP_ENV=production", "APP_DEBUG=false", "APP_URL=https://" + host, "TRUSTED_PROXIES=127.0.0.1,::1",
		"AUTO_MIGRATE=false", "SEED_DEMO=false", "LOG_CHANNEL=stderr", "LOG_LEVEL=info"}
	if preset := godev.PresetFor(dir); preset != "" {
		env = append(env, "APP_PRESET="+preset)
	}
	return env
}

// buildRelease builds the release binary into bin (through a temporary name, so the running site keeps its file).
func (h *Host) buildRelease(ctx context.Context, p store.Project, tpl templates.Profile, sb siteBuild, bin string) error {
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		return err
	}
	next := bin + ".next"
	_ = os.Remove(next)
	bctx, cancel := context.WithTimeout(withLowPriority(ctx), 30*time.Minute)
	defer cancel()
	quiet := func(string) {}
	spec := toolSpec(tpl)
	if rustManaged(tpl) {
		var buf bytes.Buffer
		argv := append([]string{"cargo", "build", "--release", "--bin", "site"}, sb.cargoArgs(true)...)
		if err := runProjectTool(bctx, p.Path, argv, spec, quiet, &buf); err != nil {
			return fmt.Errorf("cargo build --release: %v\n%s", err, lastLines(buf.String(), 20))
		}
		if err := copyBinary(filepath.Join(p.Path, "target", "release", "site"), next); err != nil {
			return err
		}
	} else {
		var buf bytes.Buffer
		spec.Env = append(spec.Env, "CGO_ENABLED=0")
		rel, _ := filepath.Rel(p.Path, next)
		argv := append(append([]string{"go", "build"}, sb.goArgs()...), "-trimpath", "-o", filepath.ToSlash(rel), ".")
		if err := runProjectTool(bctx, p.Path, argv, spec, quiet, &buf); err != nil {
			return fmt.Errorf("go build: %v\n%s", err, lastLines(buf.String(), 20))
		}
	}
	if err := os.Chmod(next, 0o755); err != nil {
		return err
	}
	return os.Rename(next, bin)
}

// reviveAllSites starts the published sites after a server start (their binary is kept; no rebuild).
func (h *Host) reviveAllSites() {
	_, recs := h.opts.Store.Domains()
	for pid, rec := range recs {
		if rec.Published {
			h.reviveSite(pid)
		}
	}
}

// reviveSite starts a published site that does not run (one start at a time per project).
func (h *Host) reviveSite(pid string) {
	if h.opts.Sites == nil || h.opts.Sites.Live.Running(pid) || h.siteBusy(pid) {
		return
	}
	if _, busy := h.sites.starting.LoadOrStore(pid, struct{}{}); busy {
		return
	}
	defer h.sites.starting.Delete(pid)
	doms, recs := h.opts.Store.Domains()
	rec, d := recs[pid], doms[pid]
	if !rec.Published || d.Status != store.DomainVerified || d.Host != rec.Host {
		return
	}
	p, err := h.opts.Store.Project(pid)
	if err != nil {
		return
	}
	if err := h.publishProject(context.Background(), p, rec.Host, false); err != nil {
		h.opts.Log("publish " + pid + ": the published site did not start again: " + redactManaged(err.Error()))
	}
}

// copyBinary copies the built binary from (cargo's target folder, which the next build rewrites) to to.
func copyBinary(from, to string) error {
	raw, err := os.ReadFile(from)
	if err != nil {
		return fmt.Errorf("the release binary: %v", err)
	}
	return os.WriteFile(to, raw, 0o755)
}
