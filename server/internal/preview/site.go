package preview

import (
	"strings"

	"golang.org/x/net/publicsuffix"
)

// SameSiteAsStudio answers the Studio host that shares a registrable domain (eTLD+1, the browser's "site") with the
// public preview suffix, or "". On the same site (preview.app.example.com next to app.example.com) project code on a
// preview is same-site with the Studio: browsers send SameSite=Lax/Strict cookies of the Studio's site along with its
// requests, so the Studio relies on its Fetch Metadata guard (ADR 0018). A suffix on a separate registrable domain
// (previews.example.net) makes every preview cross-site to the Studio, which is the stronger setup; the Studio iframe
// then opens a preview with its Partitioned SameSite=None cookie (CHIPS).
func SameSiteAsStudio(suffix string, studioHosts []string) string {
	sfx, err := publicsuffix.EffectiveTLDPlusOne(strings.TrimSuffix(strings.ToLower(suffix), "."))
	if err != nil || sfx == "" {
		return ""
	}
	for _, h := range studioHosts {
		if site, err := publicsuffix.EffectiveTLDPlusOne(strings.TrimSuffix(strings.ToLower(h), ".")); err == nil && site == sfx {
			return h
		}
	}
	return ""
}
