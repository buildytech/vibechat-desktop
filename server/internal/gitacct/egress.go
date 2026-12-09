package gitacct

import (
	"context"
	"errors"
	"net"
	"net/url"
	"strings"
	"syscall"
)

// EgressHosts are the names (name:port when not 443) the container's egress allowlist needs for this provider: the
// API host that checks tokens and lists repositories, and the web host git pushes and pulls over https (ADR 0026).
func (p *Provider) EgressHosts() []string {
	switch p.Kind {
	case GitHub:
		return []string{"github.com", "api.github.com"}
	case GitVerse:
		return []string{"gitverse.ru", "api.gitverse.ru"}
	}
	host := hostPort(p.BaseURL)
	if host == "" {
		host = "gitlab.com"
	}
	return []string{host}
}

// hostPort is the host of an https URL, with ":port" when the port is not 443 (the egress allowlist format).
func hostPort(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return ""
	}
	h := strings.ToLower(u.Hostname())
	if port := u.Port(); port != "" && port != "443" {
		return h + ":" + port
	}
	return h
}

// EgressBlocked reports whether err is a network failure of the kind the container's egress ACL produces: it rejects
// TCP to addresses outside the allowlist, so the dial fails with "connection refused" (or times out, is unreachable).
// A provider that answered (401, 4xx) is never blocked.
func EgressBlocked(err error) bool {
	if err == nil || errors.Is(err, ErrUnauthorized) {
		return false
	}
	for _, e := range []error{syscall.ECONNREFUSED, syscall.ENETUNREACH, syscall.EHOSTUNREACH, syscall.ETIMEDOUT} {
		if errors.Is(err, e) {
			return true
		}
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return true
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	s := strings.ToLower(err.Error())
	for _, m := range []string{"connection refused", "network is unreachable", "no route to host", "i/o timeout", "connection timed out", "operation timed out"} {
		if strings.Contains(s, m) {
			return true
		}
	}
	return false
}
