package preview

import (
	"net/http"
	"strings"
)

// publicOrigin is the URL the browser opened: the preview gateway, or a TLS reverse proxy in front of it (its
// X-Forwarded-Proto and X-Forwarded-Host win). The gateway listens on loopback only.
func publicOrigin(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if p := strings.ToLower(firstForwarded(r.Header, "X-Forwarded-Proto")); p == "http" || p == "https" {
		scheme = p
	}
	host := firstForwarded(r.Header, "X-Forwarded-Host")
	if host == "" {
		host = r.Host
	}
	return scheme + "://" + host
}

func publicScheme(origin string) string {
	if strings.HasPrefix(origin, "https://") {
		return "https"
	}
	return "http"
}

func firstForwarded(h http.Header, name string) string {
	v := h.Get(name)
	if i := strings.IndexByte(v, ','); i >= 0 {
		v = v[:i]
	}
	return strings.TrimSpace(v)
}
