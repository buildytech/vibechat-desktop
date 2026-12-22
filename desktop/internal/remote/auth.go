package remote

import (
	"fmt"
	"html"
	"net"
	"net/netip"
	"strings"
)

// FactorY Execution Plane client contract constants (buildytech/factory spec/openapi.yaml).
const (
	// APIPrefix is the language-neutral FactorY HTTP API prefix.
	APIPrefix = "/v1"
	// SessionPath is the interactive session exchange endpoint.
	SessionPath = APIPrefix + "/auth/session"
	// TicketParam is the query parameter carrying a one-time session ticket.
	TicketParam = "ticket"
	// NextParam is the optional query parameter on SessionPath naming the path to open after sign-in.
	NextParam = "next"
	// GatewayKeyEnv is the environment variable name carrying the FactorY gateway Bearer key.
	GatewayKeyEnv = "FACTORY_GW_KEY"
	// AppProtocol and MinServerProtocol define the client/server compatibility window.
	AppProtocol       = 1
	MinServerProtocol = 1
	// TunnelUser is the restricted SSH tunnel user on the provisioned host.
	TunnelUser = "vibechat-tunnel"
)

// SignedInHTML is the client-side redirect page served after exchanging a session ticket.
// A 200 page with meta refresh keeps the webview on the same origin so SameSite=Strict cookies stick.
const SignedInHTML = `<!doctype html><html><head><meta charset="utf-8"><meta http-equiv="refresh" content="0;url=/"><title>VibeChat</title></head><body><a href="/">Continue</a></body></html>`

// SafeNext checks an open-redirect target: only an absolute path on this origin ("/…", never "//…") is allowed.
func SafeNext(next string) string {
	if !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") || strings.ContainsAny(next, "\r\n\\") {
		return "/"
	}
	return next
}

// SignedInPage is SignedInHTML targeting SafeNext(next).
func SignedInPage(next string) string {
	target := SafeNext(next)
	if target == "/" {
		return SignedInHTML
	}
	esc := html.EscapeString(target)
	return fmt.Sprintf(`<!doctype html><html><head><meta charset="utf-8"><meta http-equiv="refresh" content="0;url=%s"><title>VibeChat</title></head><body><a href="%s">Continue</a></body></html>`, esc, esc)
}

// LoopbackHost reports whether hostport names a loopback address or localhost.
func LoopbackHost(hostport string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.IsLoopback()
}
