// Package netpolicy is a project's "Network & tools" setting (ADR 0015): whether the coding agent's shell has network
// (closed, the default; allowlist: listed hosts only; open), and which host-side install tools the agent may call while
// its shell stays offline (ui8kit add from the registry, bun add of allowlisted packages, fonts from @fontsource). The
// host keeps it per project (store), turns it into the sandbox of each runtime (the Cursor SDK's per-workspace
// .cursor/sandbox.json, Pi's network namespace) and states it in the agent's host note (note.go). No secret is in it.
package netpolicy

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// Mode is the network of the agent's shell.
type Mode string

const (
	// Closed: no network at all; dependencies come in through the host tools. The default.
	Closed Mode = "closed"
	// Allowlist: only Hosts (and their subdomains when written as *.example.com), through the sandbox's proxy. The
	// Cursor SDK sandbox enforces it; Pi has no per-host filter, so its shell stays closed in this mode.
	Allowlist Mode = "allowlist"
	// Open: any host.
	Open Mode = "open"
)

// Tools switches the host-side install tools on or off.
type Tools struct {
	UI8Kit bool `json:"ui8kit"` // `ui8kit add <items>` from the project's registry (registry.buildy.tw)
	BunAdd bool `json:"bunAdd"` // `bun add <packages>` for Packages
	Fonts  bool `json:"fonts"`  // `bun add @fontsource/<family>` for Fonts
}

// Policy is one project's setting.
type Policy struct {
	Mode Mode `json:"mode"`
	// Hosts are the domains the agent's shell may reach in Allowlist mode ("registry.npmjs.org", "*.example.com").
	Hosts []string `json:"hosts"`
	// Packages may be added with the bun tool: exact npm names ("zod"), a scope ("@fontsource/*") or "*" (any).
	Packages []string `json:"packages"`
	// Fonts are the @fontsource families the font tool may add ("ibm-plex-sans"), or "*" (any family).
	Fonts []string `json:"fonts"`
	Tools Tools    `json:"tools"`
}

// Default is the setting of a project nobody changed: network closed, every tool on, any @fontsource family, no npm
// package until the owner lists one.
func Default() Policy {
	return Policy{Mode: Closed, Hosts: []string{}, Packages: []string{}, Fonts: []string{"*"}, Tools: Tools{UI8Kit: true, BunAdd: true, Fonts: true}}
}

// Limits of the lists.
const (
	MaxHosts    = 64
	MaxPackages = 200
	MaxFonts    = 100
)

var (
	hostRe = regexp.MustCompile(`^(\*\.)?([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z][a-z0-9-]{0,62}$`)
	// PackageNameRe is an npm package name (lowercase, optional scope).
	PackageNameRe = regexp.MustCompile(`^(@[a-z0-9][a-z0-9._-]{0,100}/)?[a-z0-9][a-z0-9._-]{0,213}$`)
	scopeRe       = regexp.MustCompile(`^@[a-z0-9][a-z0-9._-]{0,100}/\*$`)
	// FontFamilyRe is a @fontsource family id ("ibm-plex-sans", "inter").
	FontFamilyRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,80}$`)
)

// Normalize trims, lowercases, sorts and dedupes the lists and checks every value; it answers the clean policy or the
// first problem. An empty mode is Closed.
func Normalize(p Policy) (Policy, error) {
	switch p.Mode {
	case "":
		p.Mode = Closed
	case Closed, Allowlist, Open:
	default:
		return Policy{}, fmt.Errorf("unknown network mode %q (closed, allowlist or open)", p.Mode)
	}
	var err error
	if p.Hosts, err = clean(p.Hosts, MaxHosts, "host", func(s string) bool { return hostRe.MatchString(s) }); err != nil {
		return Policy{}, err
	}
	if p.Packages, err = clean(p.Packages, MaxPackages, "package", func(s string) bool {
		return s == "*" || scopeRe.MatchString(s) || PackageNameRe.MatchString(s)
	}); err != nil {
		return Policy{}, err
	}
	if p.Fonts, err = clean(p.Fonts, MaxFonts, "font", func(s string) bool { return s == "*" || FontFamilyRe.MatchString(s) }); err != nil {
		return Policy{}, err
	}
	if p.Mode == Allowlist && len(p.Hosts) == 0 {
		return Policy{}, errors.New("allowlist mode needs at least one host")
	}
	return p, nil
}

func clean(in []string, max int, what string, ok func(string) bool) ([]string, error) {
	seen := map[string]bool{}
	out := []string{}
	for _, s := range in {
		s = strings.ToLower(strings.TrimSpace(s))
		if s == "" || seen[s] {
			continue
		}
		if !ok(s) {
			return nil, fmt.Errorf("invalid %s %q", what, s)
		}
		seen[s] = true
		out = append(out, s)
	}
	if len(out) > max {
		return nil, fmt.Errorf("too many %ss (at most %d)", what, max)
	}
	sort.Strings(out)
	return out, nil
}

// AllowsPackage reports whether name (an npm name without version) is on the package allowlist.
func (p Policy) AllowsPackage(name string) bool {
	for _, a := range p.Packages {
		switch {
		case a == "*", a == name:
			return true
		case strings.HasSuffix(a, "/*") && strings.HasPrefix(name, strings.TrimSuffix(a, "*")):
			return true
		}
	}
	return false
}

// AllowsFont reports whether the @fontsource family is on the font allowlist.
func (p Policy) AllowsFont(family string) bool {
	for _, a := range p.Fonts {
		if a == "*" || a == family {
			return true
		}
	}
	return false
}

// ShellNetwork reports whether the agent's shell may open connections at all (Allowlist and Open).
func (p Policy) ShellNetwork() bool { return p.Mode == Allowlist || p.Mode == Open }

// The Cursor SDK (1.2.0) merges the network policies of the user-level ~/.cursor/sandbox.json and the per-workspace
// <workspace>/.cursor/sandbox.json: "deny" as the default wins over "allow", allow lists are joined, and with no
// network policy anywhere the default is deny. The host's user-level file therefore carries no network policy and the
// workspace file decides; a missing or unreadable workspace file stays closed (fail closed). The sandbox helper
// (cursorsandbox) enforces the allow list with its own proxy (HTTP_PROXY / HTTPS_PROXY in the shell).

// RepoSandboxMarker marks the per-workspace sandbox.json as the host's (CheckWorkspace refuses any other).
const RepoSandboxMarker = "vibechat-host-network-policy"

// RepoSandbox is the shape of the per-workspace sandbox.json the host writes.
type RepoSandbox struct {
	Comment       string        `json:"$comment"`
	Marker        string        `json:"$vibechat"`
	Mode          Mode          `json:"$mode"`
	NetworkPolicy NetworkPolicy `json:"networkPolicy"`
}

// NetworkPolicy is the SDK's sandbox.json networkPolicy.
type NetworkPolicy struct {
	Version int      `json:"version"`
	Default string   `json:"default"`
	Allow   []string `json:"allow,omitempty"`
}

// CursorNetworkPolicy is the SDK network policy of p.
func CursorNetworkPolicy(p Policy) NetworkPolicy {
	switch p.Mode {
	case Open:
		return NetworkPolicy{Version: 1, Default: "allow"}
	case Allowlist:
		return NetworkPolicy{Version: 1, Default: "deny", Allow: append([]string{}, p.Hosts...)}
	}
	return NetworkPolicy{Version: 1, Default: "deny"}
}

// RepoSandboxJSON is the per-workspace .cursor/sandbox.json of p (network only: the read boundary and paths stay the
// user-level file's).
func RepoSandboxJSON(p Policy) []byte {
	raw, _ := json.MarshalIndent(RepoSandbox{
		Comment: "Written by the VibeChat host before every agent run from the project's Network & tools setting; " +
			"not part of the repository (.git/info/exclude) and read-only for the agent.",
		Marker: RepoSandboxMarker, Mode: p.Mode, NetworkPolicy: CursorNetworkPolicy(p),
	}, "", "  ")
	return append(raw, '\n')
}

// ParseRepoSandbox reads a per-workspace sandbox.json: ok when it is the host's own file (the marker, and nothing but
// the network policy), with the mode it carries. Anything else is not ok (the caller refuses it or treats it as closed).
func ParseRepoSandbox(raw []byte) (Mode, bool) {
	var keys map[string]json.RawMessage
	if json.Unmarshal(raw, &keys) != nil {
		return Closed, false
	}
	for k := range keys {
		switch k {
		case "$comment", "$vibechat", "$mode", "networkPolicy":
		default:
			return Closed, false
		}
	}
	var rs RepoSandbox
	if json.Unmarshal(raw, &rs) != nil || rs.Marker != RepoSandboxMarker {
		return Closed, false
	}
	switch rs.Mode {
	case Open:
		if rs.NetworkPolicy.Default == "allow" {
			return Open, true
		}
	case Allowlist:
		if rs.NetworkPolicy.Default == "deny" && len(rs.NetworkPolicy.Allow) > 0 {
			return Allowlist, true
		}
	case Closed:
		if rs.NetworkPolicy.Default == "deny" && len(rs.NetworkPolicy.Allow) == 0 {
			return Closed, true
		}
	}
	return Closed, false
}
