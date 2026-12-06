package netpolicy

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestDefaultIsClosedWithToolsOn(t *testing.T) {
	d := Default()
	if d.Mode != Closed || d.ShellNetwork() || !d.Tools.UI8Kit || !d.Tools.BunAdd || !d.Tools.Fonts || !d.AllowsFont("ibm-plex-sans") || d.AllowsPackage("zod") {
		t.Fatalf("%+v", d)
	}
	if n, err := Normalize(d); err != nil || !reflect.DeepEqual(n, d) {
		t.Fatalf("Normalize(Default) = %+v, %v", n, err)
	}
}

func TestNormalize(t *testing.T) {
	p, err := Normalize(Policy{Mode: Allowlist, Hosts: []string{" Registry.NPMJS.org ", "*.buildy.tw", "registry.npmjs.org"},
		Packages: []string{"zod", "@fontsource/*", "ZOD"}, Fonts: []string{"inter", "IBM-Plex-Sans"}})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(p.Hosts, []string{"*.buildy.tw", "registry.npmjs.org"}) || !reflect.DeepEqual(p.Packages, []string{"@fontsource/*", "zod"}) ||
		!reflect.DeepEqual(p.Fonts, []string{"ibm-plex-sans", "inter"}) {
		t.Fatalf("%+v", p)
	}
	for _, bad := range []Policy{
		{Mode: "wide"},
		{Mode: Allowlist},
		{Mode: Allowlist, Hosts: []string{"https://example.com"}},
		{Mode: Open, Hosts: []string{"exa mple.com"}},
		{Mode: Open, Packages: []string{"../evil"}},
		{Mode: Open, Fonts: []string{"inter;rm"}},
	} {
		if _, err := Normalize(bad); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
	if p, err := Normalize(Policy{}); err != nil || p.Mode != Closed {
		t.Fatalf("empty mode: %+v %v", p, err)
	}
}

func TestAllowsPackage(t *testing.T) {
	p := Policy{Packages: []string{"zod", "@fontsource/*"}}
	for name, want := range map[string]bool{"zod": true, "zod2": false, "@fontsource/inter": true, "@fontsource-variable/inter": false, "@other/x": false} {
		if p.AllowsPackage(name) != want {
			t.Errorf("%s: %v", name, !want)
		}
	}
	if !(Policy{Packages: []string{"*"}}).AllowsPackage("anything") {
		t.Fatal("* must allow any package")
	}
}

func TestCommand(t *testing.T) {
	p := Default()
	p.Packages = []string{"zod"}
	p.Fonts = []string{"ibm-plex-sans"}
	all := NoteFacts{UI8Kit: true, NPM: true}
	ok := map[string][]string{
		"ui8kit add input textarea label": {"bun", "x", UI8KitCLI, "add", "input", "textarea", "label", "--yes", "--no-cache"},
		"bun add zod@3.23.8":              {"bun", "add", "zod@3.23.8"},
		"bun add --dev zod":               {"bun", "add", "--dev", "zod"},
		"font ibm-plex-sans":              {"bun", "add", "@fontsource/ibm-plex-sans"},
		"font ibm-plex-sans --variable":   {"bun", "add", "@fontsource-variable/ibm-plex-sans"},
	}
	for in, want := range ok {
		got, err := p.Command(strings.Fields(in), all)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %v, %v", in, got, err)
		}
	}
	bad := map[string]string{
		"":                       "usage",
		"ui8kit remove input":    "usage",
		"ui8kit add ../x":        "invalid item",
		"bun add left-pad":       "not on this project's allowlist",
		"bun add zod;rm":         "unsupported argument",
		"font inter":             "not on this project's font allowlist",
		"npm install zod":        "unknown tool",
		"bun add --registry=x y": "invalid package",
	}
	for in, want := range bad {
		if _, err := p.Command(strings.Fields(in), all); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v (want %q)", in, err, want)
		}
	}
	off := p
	off.Tools = Tools{}
	for _, in := range []string{"ui8kit add input", "bun add zod", "font ibm-plex-sans"} {
		if _, err := off.Command(strings.Fields(in), all); !errors.Is(err, ErrToolOff) {
			t.Errorf("%s with the tool off: %v", in, err)
		}
	}
	if _, err := p.Command(strings.Fields("ui8kit add input"), NoteFacts{NPM: true}); err == nil || !strings.Contains(err.Error(), "ui8kit.config.json") {
		t.Errorf("no config: %v", err)
	}
	if _, err := p.Command(strings.Fields("bun add zod"), NoteFacts{UI8Kit: true}); err == nil || !strings.Contains(err.Error(), "package.json") {
		t.Errorf("no package.json: %v", err)
	}
}

func TestRepoSandboxRoundTrip(t *testing.T) {
	for _, p := range []Policy{Default(), {Mode: Allowlist, Hosts: []string{"registry.npmjs.org"}}, {Mode: Open}} {
		raw := RepoSandboxJSON(p)
		mode, ok := ParseRepoSandbox(raw)
		if !ok || mode != p.Mode {
			t.Fatalf("%s: %s %v\n%s", p.Mode, mode, ok, raw)
		}
		var v map[string]any
		_ = json.Unmarshal(raw, &v)
		for _, k := range []string{"readBoundary", "additionalReadPaths", "additionalReadwritePaths", "networkAccess", "type"} {
			if _, has := v[k]; has {
				t.Fatalf("the workspace file must carry the network policy only, has %s", k)
			}
		}
	}
	np := CursorNetworkPolicy(Policy{Mode: Allowlist, Hosts: []string{"a.example.com"}})
	if np.Default != "deny" || !reflect.DeepEqual(np.Allow, []string{"a.example.com"}) {
		t.Fatalf("%+v", np)
	}
	if _, ok := ParseRepoSandbox([]byte(`{"networkPolicy":{"default":"allow"}}`)); ok {
		t.Fatal("a file without the marker passed")
	}
}

func TestNote(t *testing.T) {
	all := NoteFacts{PerHostFilter: true, UI8Kit: true, NPM: true}
	closed := Note(Default(), all)
	for _, want := range []string{"[VibeChat host note]", "no network", "do not hand-write", "sh " + InstallScript + " ui8kit add", "bun add", "font <family>", "any @fontsource family", "none yet"} {
		if !strings.Contains(closed, want) {
			t.Errorf("closed note lacks %q:\n%s", want, closed)
		}
	}
	if !strings.HasSuffix(closed, "\n\n") {
		t.Fatal("the note must end with a blank line")
	}
	al := Policy{Mode: Allowlist, Hosts: []string{"registry.npmjs.org"}, Tools: Tools{UI8Kit: true}}
	if n := Note(al, all); !strings.Contains(n, "only these hosts") || !strings.Contains(n, "registry.npmjs.org") || !strings.Contains(n, "bun add is turned off") {
		t.Errorf("allowlist note:\n%s", n)
	}
	if n := Note(al, NoteFacts{UI8Kit: true}); !strings.Contains(n, "no network") || !strings.Contains(n, "cannot filter by host") {
		t.Errorf("allowlist without a per-host filter must read closed:\n%s", n)
	}
	if n := Note(Policy{Mode: Open}, NoteFacts{PerHostFilter: true}); !strings.Contains(n, "network is open") || strings.Contains(n, InstallScript) {
		t.Errorf("open note for a project without package.json or ui8kit:\n%s", n)
	}
}

func TestInstallHelperUsageLines(t *testing.T) {
	lines := strings.Split(InstallHelper, "\n")
	for _, i := range []int{2, 3, 4} { // sed -n '3,5p'
		if !strings.Contains(lines[i], InstallScript) {
			t.Fatalf("usage line %d: %q", i+1, lines[i])
		}
	}
}

func TestAllowsHost(t *testing.T) {
	al := Policy{Mode: Allowlist, Hosts: []string{"registry.npmjs.org", "*.example.com"}}
	for host, want := range map[string]bool{
		"registry.npmjs.org": true, "REGISTRY.NPMJS.ORG:443": true, "cdn.npmjs.org": false,
		"foo.example.com": true, "example.com": false, "not.example.org": false,
		"127.0.0.1": false, "localhost": false, "169.254.169.254": false, "": false,
	} {
		if al.AllowsHost(host) != want {
			t.Errorf("%s: %v", host, !want)
		}
	}
	if !((Policy{Mode: Open}).AllowsHost("example.com")) || (Policy{Mode: Open}).AllowsHost("127.0.0.1") || (Policy{Mode: Closed}).AllowsHost("example.com") {
		t.Fatal("open/closed")
	}
}

func TestOpenIsEveryTLDBehindADeny(t *testing.T) {
	np := CursorNetworkPolicy(Policy{Mode: Open})
	allow := OpenAllow()
	if np.Default != "deny" || len(np.Allow) != len(allow) || len(allow) < 1000 || slices.Contains(allow, "*") || !slices.Contains(allow, "*.com") {
		t.Fatalf("open: %s, %d entries", np.Default, len(np.Allow))
	}
	if mode, ok := ParseRepoSandbox(RepoSandboxJSON(Policy{Mode: Open})); !ok || mode != Open {
		t.Fatalf("the host's own open file: %v %v", mode, ok)
	}
}
