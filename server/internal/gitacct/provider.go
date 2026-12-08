package gitacct

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Providers this build knows. GitHub is the pilot of the EU edition, GitVerse of the RU edition; GitLab (gitlab.com or
// a self-hosted base URL) uses the same code paths.
const (
	GitHub   = "github"
	GitVerse = "gitverse"
	GitLab   = "gitlab"
)

// Identity is who a token belongs to, as far as the provider tells.
type Identity struct {
	Login, Name, UserID string
	Scopes              []string
	ExpiresAt           string
	// Note explains a partial answer (GitVerse may refuse GET /user to a token that still lists and pushes repos).
	Note string
}

// Repo is one repository the token can see.
type Repo struct {
	FullName      string `json:"fullName"`
	CloneURL      string `json:"cloneUrl"`
	WebURL        string `json:"webUrl,omitempty"`
	DefaultBranch string `json:"defaultBranch,omitempty"`
	Private       bool   `json:"private"`
	Owner         string `json:"owner,omitempty"`
	CanPush       *bool  `json:"canPush,omitempty"`
}

// Provider is one forge.
type Provider struct {
	Kind    string
	BaseURL string // GitLab only: the instance (https://gitlab.com by default)
	api     string
	web     string // https://host/ (with a trailing slash): where repositories live and git talks
	Client  *http.Client
}

// ErrUnauthorized is a token the provider rejected.
var ErrUnauthorized = errors.New("the provider rejected the token (401): check that it is current and copied whole")

// New answers the provider of kind. baseURL is used by GitLab only ("" = https://gitlab.com).
func New(kind, baseURL string) (*Provider, error) {
	p := &Provider{Kind: kind, Client: &http.Client{Timeout: 25 * time.Second}}
	switch kind {
	case GitHub:
		p.api, p.web = "https://api.github.com", "https://github.com/"
	case GitVerse:
		p.api, p.web = "https://api.gitverse.ru", "https://gitverse.ru/"
	case GitLab:
		base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
		if base == "" {
			base = "https://gitlab.com"
		}
		u, err := url.Parse(base)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return nil, errors.New("the GitLab address must be an https:// URL without user, query or fragment")
		}
		base = "https://" + strings.ToLower(u.Host) + strings.TrimRight(u.EscapedPath(), "/")
		p.BaseURL, p.api, p.web = base, base+"/api/v4", base+"/"
	default:
		return nil, fmt.Errorf("unknown git provider %q (github, gitverse, gitlab)", kind)
	}
	return p, nil
}

// Label is the provider's display name.
func (p *Provider) Label() string {
	switch p.Kind {
	case GitHub:
		return "GitHub"
	case GitVerse:
		return "GitVerse"
	}
	return "GitLab"
}

// GitPrefix is the URL prefix git talks to (https://host/ or https://host/path/ of a GitLab instance); the auth
// header is scoped to it (http.<prefix>.extraHeader).
func (p *Provider) GitPrefix() string { return p.web }

// CheckToken rejects what cannot be a token, without echoing it.
func CheckToken(t string) error {
	if t == "" {
		return errors.New("the token is empty")
	}
	if len(t) < 8 || len(t) > 1024 {
		return errors.New("this does not look like a token (length)")
	}
	for _, r := range t {
		if unicode.IsSpace(r) || r > unicode.MaxASCII || unicode.IsControl(r) {
			return errors.New("the token has spaces, line breaks or invisible characters: copy it again")
		}
	}
	return nil
}

// Header is the HTTP header line git sends to the provider for token (Basic auth, the form each forge documents for
// git over HTTPS with a personal access token).
func (p *Provider) Header(token string) string {
	user := "x-access-token"
	if p.Kind == GitLab {
		user = "oauth2"
	}
	return "Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+token))
}

var segRe = regexp.MustCompile(`^[A-Za-z0-9_.][A-Za-z0-9_.-]{0,99}$`)

// RepoURL turns "owner/repo" or an https URL of this provider into the clone URL (https://host/owner/repo.git) and
// the full name. Anything on another host, with credentials, a query or odd segments is refused: the token header is
// sent to that URL.
func (p *Provider) RepoURL(input string) (cloneURL, fullName string, err error) {
	s := strings.TrimSpace(input)
	if s == "" {
		return "", "", errors.New("choose a repository")
	}
	path := s
	if strings.Contains(s, "://") {
		u, perr := url.Parse(s)
		if perr != nil || u.Scheme != "https" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return "", "", fmt.Errorf("the repository address must be an https URL of %s", p.Label())
		}
		full := "https://" + strings.ToLower(u.Host) + u.EscapedPath()
		if !strings.HasPrefix(full, p.web) {
			return "", "", fmt.Errorf("the repository must be on %s (%s)", p.Label(), p.web)
		}
		path = strings.TrimPrefix(full, p.web)
	}
	path = strings.TrimSuffix(strings.Trim(path, "/"), ".git")
	segs := strings.Split(path, "/")
	max := 2
	if p.Kind == GitLab {
		max = 20
	}
	if len(segs) < 2 || len(segs) > max {
		return "", "", errors.New("the repository is owner/name")
	}
	for _, sg := range segs {
		if !segRe.MatchString(sg) || sg == "." || sg == ".." || strings.HasSuffix(sg, ".") {
			return "", "", fmt.Errorf("%q is not a repository name", path)
		}
	}
	return p.web + path + ".git", path, nil
}

// call does one API request. Errors never carry the token or the request headers.
func (p *Provider) call(ctx context.Context, token, method, path string, body any, out any) (http.Header, int, error) {
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, 0, err
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, p.api+path, rd)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("User-Agent", "BuildY-vibechat-server")
	switch p.Kind {
	case GitHub:
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	case GitVerse:
		req.Header.Set("Accept", "application/vnd.gitverse.object+json;version=1")
	default:
		req.Header.Set("Accept", "application/json")
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := p.Client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, 0, fmt.Errorf("%s is not reachable: %v", p.Label(), err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 8<<20))
	if res.StatusCode == http.StatusUnauthorized {
		return res.Header, res.StatusCode, ErrUnauthorized
	}
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return res.Header, res.StatusCode, fmt.Errorf("%s answered %d to %s %s: %s", p.Label(), res.StatusCode, method, strings.SplitN(path, "?", 2)[0], apiMessage(raw))
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return res.Header, res.StatusCode, fmt.Errorf("%s: unreadable answer to %s", p.Label(), strings.SplitN(path, "?", 2)[0])
		}
	}
	return res.Header, res.StatusCode, nil
}

// apiMessage is the provider's error text (GitHub/GitLab "message", GitVerse "error.message"), short.
func apiMessage(raw []byte) string {
	var m struct {
		Message any `json:"message"`
		Error   any `json:"error"`
	}
	_ = json.Unmarshal(raw, &m)
	msg := ""
	switch v := m.Message.(type) {
	case string:
		msg = v
	case map[string]any, []any:
		b, _ := json.Marshal(v)
		msg = string(b)
	}
	if msg == "" {
		switch v := m.Error.(type) {
		case string:
			msg = v
		case map[string]any:
			if s, ok := v["message"].(string); ok {
				msg = s
			}
		}
	}
	if msg == "" {
		msg = "no details"
	}
	if len(msg) > 300 {
		msg = msg[:300]
	}
	return msg
}

// Whoami checks a token and answers its owner.
func (p *Provider) Whoami(ctx context.Context, token string) (Identity, error) {
	switch p.Kind {
	case GitLab:
		var u struct {
			ID       int64  `json:"id"`
			Username string `json:"username"`
			Name     string `json:"name"`
		}
		if _, _, err := p.call(ctx, token, "GET", "/user", nil, &u); err != nil {
			return Identity{}, err
		}
		id := Identity{Login: u.Username, Name: u.Name, UserID: strconv.FormatInt(u.ID, 10)}
		var self struct {
			Scopes    []string `json:"scopes"`
			ExpiresAt string   `json:"expires_at"`
		}
		if _, _, err := p.call(ctx, token, "GET", "/personal_access_tokens/self", nil, &self); err == nil {
			id.Scopes, id.ExpiresAt = self.Scopes, self.ExpiresAt
		}
		return id, nil
	default:
		var u struct {
			ID    json.Number `json:"id"` // GitHub ids exceed float precision in %v form; GitVerse may send a string
			Login string      `json:"login"`
			Name  string      `json:"name"`
		}
		hdr, code, err := p.call(ctx, token, "GET", "/user", nil, &u)
		if err != nil && p.Kind == GitVerse && code == http.StatusForbidden {
			// GitVerse answers 403 to GET /user for tokens without the profile right, yet such a token lists and pushes
			// repositories (personal and organisation ones): check it through the list instead.
			repos, rerr := p.Repos(ctx, token)
			if rerr != nil {
				return Identity{}, rerr
			}
			return Identity{Note: fmt.Sprintf("GitVerse does not show the token's owner to this token (no profile right); it sees %d repositories", len(repos))}, nil
		}
		if err != nil {
			return Identity{}, err
		}
		id := Identity{Login: u.Login, Name: u.Name, UserID: u.ID.String()}
		if s := hdr.Get("X-OAuth-Scopes"); s != "" {
			for _, x := range strings.Split(s, ",") {
				if x = strings.TrimSpace(x); x != "" {
					id.Scopes = append(id.Scopes, x)
				}
			}
		}
		id.ExpiresAt = hdr.Get("Github-Authentication-Token-Expiration")
		return id, nil
	}
}

type ghRepo struct {
	FullName      string `json:"full_name"`
	CloneURL      string `json:"clone_url"`
	HTMLURL       string `json:"html_url"`
	DefaultBranch string `json:"default_branch"`
	Private       bool   `json:"private"`
	Owner         struct {
		Login string `json:"login"`
	} `json:"owner"`
	Permissions *struct {
		Push bool `json:"push"`
	} `json:"permissions"`
}

func (r ghRepo) repo() Repo {
	out := Repo{FullName: r.FullName, CloneURL: r.CloneURL, WebURL: r.HTMLURL, DefaultBranch: r.DefaultBranch, Private: r.Private, Owner: r.Owner.Login}
	if r.Permissions != nil {
		v := r.Permissions.Push
		out.CanPush = &v
	}
	return out
}

type glRepo struct {
	PathWithNamespace string `json:"path_with_namespace"`
	HTTPURL           string `json:"http_url_to_repo"`
	WebURL            string `json:"web_url"`
	DefaultBranch     string `json:"default_branch"`
	Visibility        string `json:"visibility"`
	Namespace         struct {
		FullPath string `json:"full_path"`
	} `json:"namespace"`
}

func (r glRepo) repo() Repo {
	return Repo{FullName: r.PathWithNamespace, CloneURL: r.HTTPURL, WebURL: r.WebURL, DefaultBranch: r.DefaultBranch, Private: r.Visibility != "public", Owner: r.Namespace.FullPath}
}

// Repos lists the repositories the token can see (personal and organisation ones), most recently pushed first, at
// most 300.
func (p *Provider) Repos(ctx context.Context, token string) ([]Repo, error) {
	var out []Repo
	for page := 1; page <= 3; page++ {
		n := 0
		switch p.Kind {
		case GitLab:
			var list []glRepo
			if _, _, err := p.call(ctx, token, "GET", fmt.Sprintf("/projects?membership=true&simple=true&order_by=last_activity_at&per_page=100&page=%d", page), nil, &list); err != nil {
				return nil, err
			}
			for _, r := range list {
				out = append(out, r.repo())
			}
			n = len(list)
		default:
			q := fmt.Sprintf("/user/repos?per_page=100&page=%d", page)
			if p.Kind == GitHub {
				q += "&sort=pushed&affiliation=owner,collaborator,organization_member"
			}
			var list []ghRepo
			if _, _, err := p.call(ctx, token, "GET", q, nil, &list); err != nil {
				return nil, err
			}
			for _, r := range list {
				out = append(out, r.repo())
			}
			n = len(list)
		}
		if n < 100 {
			break
		}
	}
	return out, nil
}

// CreateRepo makes a new empty repository of the token's owner (no README, so the first push needs no merge).
func (p *Provider) CreateRepo(ctx context.Context, token, name string, private bool) (Repo, error) {
	if !segRe.MatchString(name) || strings.HasSuffix(name, ".git") {
		return Repo{}, errors.New("a repository name is letters, digits, dots, dashes and underscores")
	}
	switch p.Kind {
	case GitLab:
		vis := "private"
		if !private {
			vis = "public"
		}
		var r glRepo
		if _, _, err := p.call(ctx, token, "POST", "/projects", map[string]any{"name": name, "path": name, "visibility": vis, "initialize_with_readme": false}, &r); err != nil {
			return Repo{}, err
		}
		return r.repo(), nil
	default:
		var r ghRepo
		if _, _, err := p.call(ctx, token, "POST", "/user/repos", map[string]any{"name": name, "private": private, "auto_init": false}, &r); err != nil {
			return Repo{}, err
		}
		return r.repo(), nil
	}
}

// NoReplyEmail is the default commit e-mail of an account: the provider's no-reply form where it has one.
func (p *Provider) NoReplyEmail(login, userID string) string {
	if login == "" {
		return "buildy@users.noreply.localhost"
	}
	switch p.Kind {
	case GitHub:
		if userID != "" {
			return userID + "+" + login + "@users.noreply.github.com"
		}
		return login + "@users.noreply.github.com"
	case GitLab:
		host := strings.TrimPrefix(strings.TrimPrefix(p.BaseURL, "https://"), "http://")
		host, _, _ = strings.Cut(host, "/")
		if userID != "" {
			return userID + "-" + login + "@users.noreply." + host
		}
		return login + "@users.noreply." + host
	}
	return login + "@users.noreply.gitverse.ru"
}

// WithEndpoints answers a copy of p that talks to api and keeps repositories under web (tests: a fake API and
// file:// repositories).
func (p *Provider) WithEndpoints(api, web string) *Provider {
	c := *p
	c.api, c.web = strings.TrimRight(api, "/"), web
	return &c
}
