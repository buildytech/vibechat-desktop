package main

import (
	"errors"
	"fmt"
	"net"
	"strings"

	"github.com/buildytech/vibechat-desktop/server/internal/host"
	"github.com/buildytech/vibechat-desktop/server/internal/live"
)

// sitesOptions turns custom domains on (ADR 0020) when a sites target is set: the public preview gateway must be on
// (the TLS edge and its on-demand ask are what serve the domains). An empty target keeps the feature off.
func sitesOptions(target, addrs, previewSuffix string, studioHosts []string, logf func(string)) (*host.SitesOptions, error) {
	target = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(target), "."))
	if target == "" {
		return nil, nil
	}
	if previewSuffix == "" {
		return nil, errors.New("--sites-target needs --preview-public-suffix (the TLS edge serves custom domains through the preview gateway)")
	}
	if !strings.Contains(target, ".") || net.ParseIP(target) != nil {
		return nil, fmt.Errorf("--sites-target %q: a DNS name such as sites.example.com", target)
	}
	var list []string
	for _, a := range strings.Split(addrs, ",") {
		a = strings.TrimSpace(a)
		if a == "" {
			continue
		}
		if ip := net.ParseIP(a); ip == nil || ip.To4() == nil {
			return nil, fmt.Errorf("--sites-addresses %q: IPv4 addresses only", a)
		}
		list = append(list, a)
	}
	logf(fmt.Sprintf("sites: custom domains CNAME to %s (ADR 0020)", target))
	return &host.SitesOptions{Target: target, Addresses: list, StudioHosts: studioHosts, PreviewSuffix: previewSuffix,
		Tier: "regular", Live: live.New(logf)}, nil
}
