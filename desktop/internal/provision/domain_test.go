package provision

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func testDomain() *DomainSetup {
	return &DomainSetup{PreviewSuffix: "preview.example.net", SitesTarget: "sites.example.net", Addresses: []string{"203.0.113.10"}}
}

func TestNormalizeDomainSetup(t *testing.T) {
	d, err := NormalizeDomainSetup(DomainSetup{PreviewSuffix: " *.Preview.Example.NET. ", SitesTarget: "https://sites.example.net/", StudioHost: "App.example.net",
		Addresses: []string{"203.0.113.10", "203.0.113.10", "2001:db8::1", "x"}})
	if err != nil {
		t.Fatal(err)
	}
	if d.PreviewSuffix != "preview.example.net" || d.SitesTarget != "sites.example.net" || d.StudioHost != "app.example.net" || !slices.Equal(d.Addresses, []string{"203.0.113.10"}) {
		t.Errorf("%+v", d)
	}
	bad := map[string]DomainSetup{
		"empty":             {},
		"no target":         {PreviewSuffix: "preview.example.net"},
		"ip":                {PreviewSuffix: "preview.example.net", SitesTarget: "203.0.113.10"},
		"bare domain":       {PreviewSuffix: "example.net", SitesTarget: "sites.example.net"},
		"target in preview": {PreviewSuffix: "preview.example.net", SitesTarget: "sites.preview.example.net"},
		"studio in preview": {PreviewSuffix: "preview.example.net", SitesTarget: "sites.example.net", StudioHost: "app.preview.example.net"},
		"studio = target":   {PreviewSuffix: "preview.example.net", SitesTarget: "sites.example.net", StudioHost: "sites.example.net"},
		"shell":             {PreviewSuffix: "preview.example.net", SitesTarget: "sites.example.net;reboot"},
		"label":             {PreviewSuffix: "preview.example.net", SitesTarget: "-sites.example.net"},
	}
	for name, in := range bad {
		if _, err := NormalizeDomainSetup(in); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestCaddyfileAndDropIn(t *testing.T) {
	d := *testDomain()
	c := d.Caddyfile()
	for _, want := range []string{
		"ask http://127.0.0.1:18121/.well-known/vibechat/preview-tls-ask",
		"*.preview.example.net {", `frame-ancestors 'none'`, "https:// {", "http:// {", "redir https://{host}{uri} 308",
		"reverse_proxy 127.0.0.1:18121", `Strict-Transport-Security "max-age=86400"`, "respond @internal 404",
	} {
		if !strings.Contains(c, want) {
			t.Errorf("Caddyfile lacks %q", want)
		}
	}
	if !strings.HasPrefix(c, CaddyMarker) || strings.Contains(c, "18120") || strings.Contains(c, "includeSubDomains") {
		t.Errorf("Caddyfile:\n%s", c)
	}
	di := d.DropIn()
	if !strings.Contains(di, "Environment=VIBECHAT_PREVIEW_PUBLIC_SUFFIX=preview.example.net\n") || !strings.Contains(di, "Environment=VIBECHAT_SITES_TARGET=sites.example.net\n") ||
		strings.Contains(di, "ALLOWED_HOSTS") || strings.Contains(di, "BROWSER_LOGIN") {
		t.Errorf("drop-in:\n%s", di)
	}
	d.StudioHost = "app.example.net"
	c, di = d.Caddyfile(), d.DropIn()
	if !strings.Contains(c, "app.example.net {") || !strings.Contains(c, "reverse_proxy 127.0.0.1:18120") || !strings.Contains(c, "frame-ancestors https://app.example.net") {
		t.Errorf("Caddyfile with a Studio name:\n%s", c)
	}
	if !strings.Contains(di, "Environment=VIBECHAT_ALLOWED_HOSTS=app.example.net\n") || !strings.Contains(di, "Environment=VIBECHAT_BROWSER_LOGIN=1\n") {
		t.Errorf("drop-in with a Studio name:\n%s", di)
	}
	if got := strings.Join(d.DomainRecords("203.0.113.10"), "; "); got != "sites.example.net A 203.0.113.10; *.preview.example.net A 203.0.113.10; app.example.net A 203.0.113.10" {
		t.Errorf("records %s", got)
	}
	// With a caddy binary on PATH (CI has none), the file must validate.
	if caddy, err := exec.LookPath("caddy"); err == nil {
		f := filepath.Join(t.TempDir(), "Caddyfile")
		_ = os.WriteFile(f, []byte(c), 0o644)
		if out, err := exec.Command(caddy, "validate", "--adapter", "caddyfile", "--config", f).CombinedOutput(); err != nil {
			t.Errorf("caddy validate: %v\n%s", err, out)
		}
	}
}

// The wizard with names: the domain step runs after the lockdown, once; the second run changes nothing.
func TestRunWithDomain(t *testing.T) {
	f := newFake(t)
	a := &app{}
	c := cfg()
	c.DomainSetup = testDomain()
	if err := Run(context.Background(), c, a.hooks(f)); err != nil {
		t.Fatal(err)
	}
	got := f.applied()
	if len(got) == 0 || got[len(got)-1] != StepDomain || got[len(got)-2] != StepLockdown {
		t.Fatalf("applied %v", got)
	}
	if a.states[StepDomain] != Done {
		t.Errorf("domain %s", a.states[StepDomain])
	}
	var apply string
	for i, call := range f.calls {
		if call == "domain:apply" {
			apply = f.scripts[i]
		}
	}
	for _, want := range []string{"CADDYFILE='" + CaddyMarker, "DROPIN='# VibeChat setup", "NAMES='sites.example.net vibechat-dns-check.preview.example.net'", "APP_ADDRS='203.0.113.10'", "sub dns\n", "sub firewall\n"} {
		if !strings.Contains(apply, want) {
			t.Errorf("apply lacks %q", want)
		}
	}
	f.calls = nil
	if err := Run(context.Background(), c, a.hooks(f)); err != nil {
		t.Fatal(err)
	}
	if got := f.applied(); len(got) != 0 {
		t.Fatalf("second run applied %v", got)
	}
	bad := cfg()
	bad.DomainSetup = &DomainSetup{PreviewSuffix: "preview.example.net"}
	var pe *Error
	if err := Run(context.Background(), bad, a.hooks(newFake(t))); !errors.As(err, &pe) || pe.Code != ProblemBadInput {
		t.Errorf("bad names: %v", err)
	}
}

// ApplyDomain on a server set up before: connect, domain, verify; its record is domain-state.json.
func TestApplyDomainRunsOnlyItsSteps(t *testing.T) {
	f := newFake(t)
	a := &app{token: "tok"}
	c := Config{DomainSetup: testDomain()}
	if err := ApplyDomain(context.Background(), c, a.hooks(f)); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(f.applied(), ","); got != "domain" {
		t.Fatalf("applied %s", got)
	}
	for _, call := range f.calls {
		id := strings.SplitN(call, ":", 2)[0]
		if id != StepDomain && id != StepVerify && id != "state" {
			t.Errorf("ran %s", call)
		}
	}
	for i, call := range f.calls {
		if call == "state:write" && !strings.Contains(f.scripts[i], "F='domain-state.json'") {
			t.Errorf("state written to the wizard's file")
		}
	}
	var pe *Error
	if err := ApplyDomain(context.Background(), Config{}, a.hooks(newFake(t))); !errors.As(err, &pe) || pe.Code != ProblemBadInput {
		t.Errorf("no names: %v", err)
	}
}

// domainHost runs the real apply script against stub commands: getent answers names from a map, ss a listener list,
// nft a ruleset; caddyFile, when set, is the Caddyfile already on the host. caddy validate always refuses, so a run
// that gets past the refusals stops there with nothing changed.
func domainHost(t *testing.T, a map[string]string, listeners, ruleset, caddyFile string) (int, string) {
	t.Helper()
	dir := t.TempDir()
	stub := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/bash\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	var cases strings.Builder
	for n, ips := range a {
		cases.WriteString("\t" + n + ")")
		for _, ip := range strings.Fields(ips) {
			cases.WriteString(" echo '" + ip + " STREAM " + n + "';")
		}
		cases.WriteString(" ;;\n")
	}
	stub("getent", "[ \"$1\" = ahostsv4 ] || exit 2\ncase \"$2\" in\n"+cases.String()+"\t*) exit 2 ;;\nesac\n")
	stub("ip", "[ \"$1\" = -4 ] && echo '2: eth0    inet 10.0.0.5/24 brd 10.0.0.255 scope global eth0'\nexit 0\n")
	stub("resolvectl", "exit 0\n")
	stub("ss", "printf '%s' '"+listeners+"'\n")
	stub("nft", "printf '%s\\n' "+quote(ruleset)+"\n")
	stub("caddy", "echo 'stub: invalid'; exit 1\n")
	w := &wizard{cfg: Config{Container: "vibechat-owner", DomainSetup: testDomain()}}
	vars := w.domainVars()
	vars["CADDY_FILE"] = filepath.Join(dir, "etc-caddy", "Caddyfile")
	if caddyFile != "" {
		if err := os.MkdirAll(filepath.Dir(vars["CADDY_FILE"]), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(vars["CADDY_FILE"], []byte(caddyFile), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	sc := script(StepDomain, "apply", w.vars(vars), subPrelude+domainApply)
	cmd := exec.Command("bash", "-c", sc)
	cmd.Env = []string{"PATH=" + dir + ":/usr/bin:/bin"}
	out, _ := cmd.CombinedOutput()
	return cmd.ProcessState.ExitCode(), string(out)
}

func TestDomainApplyDNSAndRefusals(t *testing.T) {
	code, out := domainHost(t, map[string]string{"sites.example.net": "198.51.100.7"}, "", "", "")
	if code != dnsExit || !strings.Contains(out, "DNS is not ready yet: sites.example.net points at 198.51.100.7, not at this server (203.0.113.10)") ||
		!strings.Contains(out, "*.preview.example.net has no A record yet") || !strings.Contains(out, "sites.example.net A 203.0.113.10; *.preview.example.net A 203.0.113.10") {
		t.Errorf("wrong DNS: exit %d\n%s", code, out)
	}
	ok := map[string]string{"sites.example.net": "203.0.113.10", "vibechat-dns-check.preview.example.net": "10.0.0.5"}
	code, out = domainHost(t, ok, `LISTEN 0 511 0.0.0.0:80 0.0.0.0:* users:(("nginx",pid=1,fd=6))`, "", "")
	if code != refuseExit || !strings.Contains(out, `another program listens on port 80 or 443 on this server: "nginx"`) {
		t.Errorf("busy port: exit %d\n%s", code, out)
	}
	code, out = domainHost(t, ok, "", "table ip edge {\n\tchain pre {\n\t\ttcp dport { 80, 443 } dnat to 10.0.0.9\n\t}\n}", "")
	if code != refuseExit || !strings.Contains(out, "forwards port 80 or 443 elsewhere") {
		t.Errorf("dnat: exit %d\n%s", code, out)
	}
	code, out = domainHost(t, ok, "", "", "example.com {\n\treverse_proxy 127.0.0.1:8080\n}\n")
	if code != refuseExit || !strings.Contains(out, "has its own configuration") {
		t.Errorf("foreign Caddyfile: exit %d\n%s", code, out)
	}
	// A re-run finds its own file (and Caddy's caddy listener) and goes on to validate the new one.
	own := testDomain().Caddyfile()
	code, out = domainHost(t, ok, `LISTEN 0 4096 *:443 *:* users:(("caddy",pid=9,fd=7))`, "", own)
	if code != 1 || !strings.Contains(out, "caddy validate refused the configuration; nothing changed: stub: invalid") {
		t.Errorf("re-run: exit %d\n%s", code, out)
	}
	code, out = domainHost(t, ok, "", "", "# Debian default\n:80 {\n\troot * /usr/share/caddy\n\tfile_server\n}\n")
	if code != 1 || !strings.Contains(out, "caddy validate refused") {
		t.Errorf("Debian default: exit %d\n%s", code, out)
	}
	// The error reaches the app as ProblemDNS with the last line.
	f := newFake(t)
	w := &wizard{cfg: Config{Container: "vibechat-owner", DomainSetup: testDomain()}, h: Hooks{Log: func(string) {}}, r: dnsRunner{f}}
	var pe *Error
	if err := w.domainStepApply(context.Background()); !errors.As(err, &pe) || pe.Code != ProblemDNS || !strings.HasPrefix(pe.Message, "DNS is not ready yet") {
		t.Errorf("%v", err)
	}
}

type dnsRunner struct{ *fakeHost }

func (dnsRunner) Run(context.Context, string, []byte) (Result, error) {
	return Result{Code: dnsExit, Stderr: []byte(SubMarker + " dns\nDNS is not ready yet: sites.example.net has no A record yet.\n")}, nil
}

// firewallRules: without the Domain step's file the filter is the one the lockdown always wrote (existing servers'
// lockdown check still passes); with it, one accept line for 80 and 443 after SSH.
func TestFirewallWebPorts(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the firewall rules run on a Linux host (stub commands on PATH)")
	}
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "ip"), []byte("#!/bin/bash\n[ \"$1\" = -4 ] && echo 'default via 192.0.2.1 dev eth0'\nexit 0\n"), 0o755)
	_ = os.MkdirAll(filepath.Join(dir, "usr/sbin"), 0o755)
	sshd := filepath.Join(dir, "sshd")
	_ = os.WriteFile(sshd, []byte("#!/bin/bash\necho 'port 22'\n"), 0o755)
	run := func(web string) string {
		webf := filepath.Join(dir, "web")
		_ = os.Remove(webf)
		if web != "" {
			_ = os.WriteFile(webf, []byte(web+"\n"), 0o644)
		}
		fw := filepath.Join(dir, "fw.nft")
		body := strings.ReplaceAll(firewallRules, "/usr/sbin/sshd", sshd)
		cmd := exec.Command("bash", "-c", "set -euo pipefail\nFW_FILE="+quote(fw)+" FW_TABLE=vibechat_host\n"+body)
		cmd.Env = []string{"PATH=" + dir + ":/usr/bin:/bin", "VIBECHAT_FW_WEB=" + webf}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		b, _ := os.ReadFile(fw + ".new")
		return string(b)
	}
	plain := run("")
	if strings.Contains(plain, "80, 443") || !strings.Contains(plain, "\t\ttcp dport { 22 } accept\n\t\tmeta l4proto") {
		t.Errorf("without the web file:\n%s", plain)
	}
	web := run(WebPorts)
	if web != strings.Replace(plain, "\t\ttcp dport { 22 } accept\n", "\t\ttcp dport { 22 } accept\n\t\ttcp dport { 80, 443 } accept\n", 1) {
		t.Errorf("with the web file:\n%s", web)
	}
	if run("80;reboot") != plain {
		t.Error("a malformed web file changed the filter")
	}
}
