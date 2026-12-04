package preview

import (
	"io"
	"net/http"
	"strconv"
	"strings"
)

type publicOriginKey struct{}

// publicOrigin is the URL the browser opened (the preview gateway, or a TLS proxy in front of it).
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

// rewriteDevOrigin replaces the loopback dev-server origin with the browser's preview origin in
// redirects and text bodies. The Studio iframe cannot reach 127.0.0.1:<devPort>, so a stylesheet
// or Location that points there arrives unstyled or broken.
func rewriteDevOrigin(res *http.Response, pub string, backends ...string) error {
	if pub == "" || res == nil || res.StatusCode == http.StatusSwitchingProtocols {
		return nil
	}
	rew := func(s string) string {
		for _, b := range backends {
			if b != "" && b != pub {
				s = strings.ReplaceAll(s, b, pub)
			}
		}
		return s
	}
	for _, name := range []string{"Location", "Content-Location", "Refresh"} {
		if v := res.Header.Get(name); v != "" {
			if out := rew(v); out != v {
				res.Header.Set(name, out)
			}
		}
	}
	if !rewritableType(res.Header.Get("Content-Type")) {
		return nil
	}
	body, err := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if err != nil {
		res.Body = io.NopCloser(strings.NewReader(""))
		return err
	}
	out := rew(string(body))
	res.Body = io.NopCloser(strings.NewReader(out))
	res.ContentLength = int64(len(out))
	res.Header.Set("Content-Length", strconv.FormatInt(res.ContentLength, 10))
	res.Header.Del("Content-Encoding")
	return nil
}

func rewritableType(ct string) bool {
	ct = strings.ToLower(strings.TrimSpace(strings.SplitN(ct, ";", 2)[0]))
	switch ct {
	case "text/html", "text/css", "text/javascript", "application/javascript", "application/x-javascript",
		"application/json", "application/ld+json", "application/problem+json",
		"text/plain", "text/xml", "application/xml", "image/svg+xml", "application/xhtml+xml":
		return true
	}
	return strings.HasPrefix(ct, "text/")
}
