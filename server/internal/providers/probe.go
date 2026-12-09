package providers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/buildytech/vibechat-desktop/server/internal/providergw"
)

// TestInput is POST /me/agents/pi/providers/test: a preset (Custom with its base URL), the GigaChat scope, and a key
// (empty: the stored key of provider ID).
type TestInput struct {
	ID      string `json:"id"`
	Preset  string `json:"preset"`
	BaseURL string `json:"baseUrl"`
	Scope   string `json:"scope"`
	Key     string `json:"key"`
}

// TestModel is a model the provider lists (GET /models).
type TestModel struct {
	ID            string `json:"id"`
	ContextWindow int    `json:"contextWindow,omitempty"`
}

// TestResult: OK with the models, or Code (egress_blocked with Egress, key_refused, bad_answer, bad_input) and a log-safe Error.
type TestResult struct {
	OK     bool        `json:"ok"`
	Code   string      `json:"code,omitempty"`
	Error  string      `json:"error,omitempty"`
	Hosts  []string    `json:"hosts"`
	Models []TestModel `json:"models"`
	// Egress is set with code egress_blocked: the provider's hosts the container's egress ACL refused, in the generic
	// shape of ADR 0026 (reason provider:<id>), so the Studio offers "Allow <hosts> in egress" and tests again.
	Egress *EgressNeed `json:"egress,omitempty"`
}

// EgressNeed is the host's generic egress detail (ADR 0026): hosts in the allowlist format and why they are needed.
type EgressNeed struct {
	Hosts  []string `json:"hosts"`
	Reason string   `json:"reason"`
}

// NewClient is the HTTP client of a probe: the provider's hosts only (tests replace it).
var NewClient = providergw.NewClient

// GigaChatOAuthURL is where a GigaChat probe gets its token (tests replace it).
var GigaChatOAuthURL = providergw.GigaChatOAuthURL

// Test calls the provider's GET /models with the key (GigaChat: its OAuth first). The key never appears in the
// answer, and the contour's policy is checked first: a provider the contour refuses is not called.
func (e *Editor) Test(ctx context.Context, in TestInput) TestResult {
	res := TestResult{Models: []TestModel{}, Hosts: []string{}}
	fail := func(code, msg string) TestResult {
		res.Code, res.Error = code, scrub(msg, in.Key)
		if code == "unreachable" && len(res.Hosts) > 0 {
			id := in.ID
			if id == "" {
				id = in.Preset
			}
			res.Code = "egress_blocked"
			res.Egress = &EgressNeed{Hosts: res.Hosts, Reason: "provider:" + id}
		}
		return res
	}
	pre, ok := presetByID(in.Preset)
	if !ok {
		return fail("bad_input", "unknown preset "+in.Preset)
	}
	base := pre.BaseURL
	if pre.ID == "custom" {
		base = strings.TrimRight(strings.TrimSpace(in.BaseURL), "/")
		if u, err := url.Parse(base); err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
			return fail("bad_input", "the base URL is https://host/... up to /chat/completions")
		}
	}
	res.Hosts = hostsOf(pre.Kind, base)
	e.mu.Lock()
	c, _, err := e.load()
	e.mu.Unlock()
	if err == nil && pre.ID != "custom" {
		if why := PolicyOf(c).Check(pre.Jurisdiction); why != "" {
			return fail("policy", why)
		}
	}
	key := strings.TrimSpace(in.Key)
	if key == "" && in.ID != "" {
		name := pre.KeyEnv
		if o := openAIByID(c, in.ID); o != nil {
			name = o.KeyEnv
		} else if name == "" {
			name = keyEnvFor(in.ID)
		}
		key = strings.TrimSpace(e.Creds.Getenv(name))
	}
	if key == "" {
		return fail("bad_input", "enter the provider's key")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var hosts []string
	for _, h := range res.Hosts {
		hosts = append(hosts, strings.Split(h, ":")[0])
	}
	ca := ""
	auth := "Bearer " + key
	if pre.Kind == KindGigaChat {
		ca = providergw.BuiltinRussianCA
		if !containsScope(in.Scope) {
			return fail("bad_input", "the GigaChat scope is one of "+strings.Join(scopes, ", "))
		}
		if u, err := url.Parse(GigaChatOAuthURL); err == nil {
			hosts = append(hosts, u.Hostname())
		}
	}
	client, err := NewClient(hosts, ca)
	if err != nil {
		return fail("bad_answer", err.Error())
	}
	if pre.Kind == KindGigaChat {
		tokens := &providergw.GigaTokens{Scope: in.Scope, URL: GigaChatOAuthURL, Client: client, AuthKey: func() string { return key }}
		tok, err := tokens.Token(ctx, true)
		if err != nil {
			code, msg := classify(err, 0)
			// The OAuth answers 400 to an authorization key it cannot decode and 401 to a wrong one.
			if code == "bad_answer" && strings.Contains(err.Error(), "answered 400") {
				code, msg = "key_refused", "GigaChat refused the authorization key (HTTP 400: not a GigaChat API authorization key)"
			}
			return fail(code, "GigaChat OAuth: "+msg)
		}
		auth = "Bearer " + tok
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/models", nil)
	if err != nil {
		return fail("bad_input", err.Error())
	}
	req.Header.Set("Authorization", auth)
	req.Header.Set("Accept", "application/json")
	for k, v := range pre.Headers {
		req.Header.Set(k, v)
	}
	if o := openAIByID(c, in.ID); o != nil {
		for k, v := range o.Headers {
			req.Header.Set(k, v)
		}
		if o.Auth != nil && pre.ID == "custom" {
			h := firstNonEmpty(o.Auth.Header, "Authorization")
			req.Header.Del("Authorization")
			switch o.Auth.Scheme {
			case "none":
				req.Header.Set(h, key)
			case "":
				req.Header.Set(h, "Bearer "+key)
			default:
				req.Header.Set(h, o.Auth.Scheme+" "+key)
			}
		}
	}
	resp, err := client.Do(req)
	if err != nil {
		code, msg := classify(err, 0)
		return fail(code, msg)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode != http.StatusOK {
		code, msg := classify(nil, resp.StatusCode)
		return fail(code, msg)
	}
	var list struct {
		Data []struct {
			ID            string `json:"id"`
			ContextLength int    `json:"context_length"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		return fail("bad_answer", "the provider's GET /models is not an OpenAI model list")
	}
	for _, m := range list.Data {
		if m.ID != "" && len(res.Models) < 2000 {
			res.Models = append(res.Models, TestModel{ID: m.ID, ContextWindow: m.ContextLength})
		}
	}
	sort.Slice(res.Models, func(i, j int) bool { return res.Models[i].ID < res.Models[j].ID })
	res.OK = true
	return res
}

func containsScope(s string) bool {
	for _, x := range scopes {
		if x == s {
			return true
		}
	}
	return false
}

// classify turns a transport error or an HTTP status into a code and a sentence for the owner.
func classify(err error, status int) (string, string) {
	if err != nil {
		var dns *net.DNSError
		var op *net.OpError
		msg := err.Error()
		switch {
		case errors.As(err, &dns):
			return "unreachable", fmt.Sprintf("%s does not resolve from the server: add the provider's hosts to the egress allowlist", dns.Name)
		case errors.As(err, &op), errors.Is(err, context.DeadlineExceeded), strings.Contains(msg, "connection refused"), strings.Contains(msg, "i/o timeout"):
			return "unreachable", "the server cannot reach the provider (" + shortErr(msg) + "): add its hosts to the egress allowlist, or check the address"
		case strings.Contains(msg, "certificate"):
			return "bad_answer", "TLS: " + shortErr(msg)
		case strings.Contains(msg, " 401") || strings.Contains(msg, " 403"):
			return "key_refused", "the provider refused the key (" + shortErr(msg) + ")"
		}
		return "bad_answer", shortErr(msg)
	}
	switch status {
	case 401, 403:
		return "key_refused", fmt.Sprintf("the provider refused the key (HTTP %d)", status)
	case 404:
		return "bad_answer", "HTTP 404: the base URL has no /models (it ends before /chat/completions, usually with /v1)"
	}
	return "bad_answer", fmt.Sprintf("HTTP %d from the provider", status)
}

func shortErr(s string) string {
	if len(s) > 240 {
		s = s[:240] + "…"
	}
	return s
}

// scrub removes the key from a message (a provider may echo it).
func scrub(msg, key string) string {
	if k := strings.TrimSpace(key); len(k) >= 4 {
		msg = strings.ReplaceAll(msg, k, "[key]")
	}
	return msg
}
