package provision

import (
	"context"
	"errors"
	"fmt"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Domain and HTTPS (ADR 0028): the optional last step of the wizard and, on a server set up before, ApplyDomain. It
// puts the owner's names on the server: Caddy on the host (Debian's package) as the TLS edge with on-demand
// certificates asked from the preview gateway, 80 and 443 in the wizard's inbound filter, and the server's preview
// suffix and sites target in a unit drop-in in the container. Then Studio's Project settings > Domain appears.

// Fixed names of the step.
const (
	StepDomain      = "domain"
	CaddyFile       = "/etc/caddy/Caddyfile"
	CaddyMarker     = "# VibeChat setup: Domain and HTTPS (ADR 0028)."
	FirewallWebFile = "/etc/vibechat/host-firewall.web" // the extra inbound TCP ports of the filter ("80,443")
	DomainDropIn    = "/etc/systemd/system/vibechat-server.service.d/50-vibechat-domain.conf"
	DomainStateFile = "domain.json" // StateDir: the names of the last applied run (for people and for Settings)
	WebPorts        = "80,443"
)

// DomainSteps are the steps of ApplyDomain on a server set up before: root by the admin key, the domain step, verify.
var DomainSteps = []string{StepConnect, StepDomain, StepVerify}

// ProblemDNS: the owner's names do not point at the server yet (DesktopProvisionProblemCodeSchema).
const ProblemDNS = "dns"

// dnsExit is the domain apply script's "DNS is not ready"; refuseExit its "this host cannot take it".
const dnsExit = 6

// DomainSetup are the owner's names. PreviewSuffix (required): previews at https://<project>.<suffix>/, DNS
// *.<suffix> A -> server. SitesTarget (required): the name custom domains CNAME to, DNS <target> A -> server.
// StudioHost (optional): the Studio in a browser at https://<host>/ (browser sign-in with the host token).
// Addresses: the server's public IPv4 addresses as the app knows them (the address it connects to); the host adds
// its own global addresses.
type DomainSetup struct {
	PreviewSuffix string
	SitesTarget   string
	StudioHost    string
	Addresses     []string
}

var hostNameRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)+$`)

// NormalizeDomainSetup lower-cases and checks the names (the app's input and the run's).
func NormalizeDomainSetup(d DomainSetup) (DomainSetup, error) {
	norm := func(s string) string {
		s = strings.ToLower(strings.TrimSpace(s))
		s = strings.TrimPrefix(strings.TrimPrefix(s, "https://"), "http://")
		s = strings.TrimPrefix(s, "*.")
		return strings.TrimSuffix(strings.TrimSuffix(s, "/"), ".")
	}
	d.PreviewSuffix, d.SitesTarget, d.StudioHost = norm(d.PreviewSuffix), norm(d.SitesTarget), norm(d.StudioHost)
	check := func(what, s string) error {
		if len(s) > 200 || !hostNameRe.MatchString(s) || net.ParseIP(s) != nil {
			return fmt.Errorf("%s %q is not a DNS name such as %s", what, s, map[string]string{"preview suffix": "preview.example.net", "sites name": "sites.example.net", "Studio name": "app.example.net"}[what])
		}
		return nil
	}
	if d.PreviewSuffix == "" || d.SitesTarget == "" {
		return d, errors.New("enter the preview suffix and the sites name (for example preview.example.net and sites.example.net)")
	}
	if err := check("preview suffix", d.PreviewSuffix); err != nil {
		return d, err
	}
	if err := check("sites name", d.SitesTarget); err != nil {
		return d, err
	}
	if d.StudioHost != "" {
		if err := check("Studio name", d.StudioHost); err != nil {
			return d, err
		}
	}
	under := func(name, suffix string) bool { return name == suffix || strings.HasSuffix(name, "."+suffix) }
	switch {
	case under(d.SitesTarget, d.PreviewSuffix):
		return d, errors.New("the sites name must not be under the preview suffix (every name there is a preview)")
	case d.StudioHost != "" && under(d.StudioHost, d.PreviewSuffix):
		return d, errors.New("the Studio name must not be under the preview suffix (every name there is a preview)")
	case d.StudioHost != "" && d.StudioHost == d.SitesTarget:
		return d, errors.New("the Studio name and the sites name must differ")
	case strings.Count(d.PreviewSuffix, ".") < 2:
		return d, errors.New("give previews a sub-label of a domain, for example preview.example.net, not the domain itself")
	}
	var addrs []string
	for _, a := range d.Addresses {
		if ip := net.ParseIP(strings.TrimSpace(a)); ip != nil && ip.To4() != nil && !slices.Contains(addrs, ip.String()) {
			addrs = append(addrs, ip.String())
		}
	}
	d.Addresses = addrs
	return d, nil
}

// frameAncestors: only the Studio in a browser may frame a preview; without one, nobody (the desktop app opens
// previews through its tunnel, not under the public names).
func (d DomainSetup) frameAncestors() string {
	if d.StudioHost == "" {
		return "'none'"
	}
	return "https://" + d.StudioHost
}

// Caddyfile is the edge's configuration for the names (ADR 0018 previews, ADR 0020 custom domains): on-demand
// certificates only for what the preview gateway approves (a running preview, a verified and published domain), the
// Studio's name with a normal certificate, HTTP to HTTPS.
func (d DomainSetup) Caddyfile() string {
	var b strings.Builder
	gw := "127.0.0.1:" + strconv.Itoa(PreviewPort)
	fmt.Fprintf(&b, `%s Written by the setup wizard: its next run
# replaces this file (Settings > Server > Domain and HTTPS). The names: previews *.%s, custom domains CNAME to %s.
{
	on_demand_tls {
		ask http://%s/.well-known/vibechat/preview-tls-ask
	}
}

# Previews (ADR 0018): a certificate per running preview, on its first visit.
*.%s {
	tls {
		on_demand
	}
	header {
		defer
		Strict-Transport-Security "max-age=31536000"
		X-Content-Type-Options "nosniff"
		Referrer-Policy "strict-origin-when-cross-origin"
		+Content-Security-Policy "frame-ancestors %s"
		Cross-Origin-Opener-Policy "same-origin-allow-popups"
		-X-Frame-Options
		-Server
	}
	@siteapi path /mcp /mcp/* /api/v1 /api/v1/*
	handle @siteapi {
		reverse_proxy %s {
			flush_interval -1
		}
	}
	handle {
		encode zstd gzip
		reverse_proxy %s {
			flush_interval -1
		}
	}
}
`, CaddyMarker, d.PreviewSuffix, d.SitesTarget, gw, d.PreviewSuffix, d.frameAncestors(), gw, gw)
	if d.StudioHost != "" {
		fmt.Fprintf(&b, `
# The Studio in a browser (VIBECHAT_ALLOWED_HOSTS, browser sign-in with the host token).
%s {
	header {
		Strict-Transport-Security "max-age=31536000"
		X-Content-Type-Options "nosniff"
		Referrer-Policy "strict-origin-when-cross-origin"
		-Server
	}
	reverse_proxy 127.0.0.1:%d {
		flush_interval -1
	}
}
`, d.StudioHost, APIPort)
	}
	fmt.Fprintf(&b, `
# Custom domains of published sites (ADR 0020): any other name, a certificate only for a verified, published domain.
https:// {
	tls {
		on_demand
	}
	header {
		defer
		Strict-Transport-Security "max-age=86400"
		X-Content-Type-Options "nosniff"
		Referrer-Policy "strict-origin-when-cross-origin"
		-Server
		-Via
	}
	request_body {
		max_size 50MB
	}
	@internal path /.well-known/vibechat/*
	respond @internal 404
	encode zstd gzip
	reverse_proxy %s {
		header_up Host {host}
		flush_interval -1
	}
}

http:// {
	@ip header_regexp Host ^[0-9.:\[\]]+$
	abort @ip
	redir https://{host}{uri} 308
}
`, gw)
	return b.String()
}

// DropIn is the container's vibechat-server unit drop-in: the preview suffix, the sites target, the edge as the
// trusted proxy (the host's proxy device connects from the container's loopback) and, with a Studio name, the browser
// profile.
func (d DomainSetup) DropIn() string {
	var b strings.Builder
	b.WriteString("# VibeChat setup: Domain and HTTPS (ADR 0028). Written by the setup wizard; its next run replaces this file.\n[Service]\n")
	fmt.Fprintf(&b, "Environment=VIBECHAT_PREVIEW_PUBLIC_SUFFIX=%s\n", d.PreviewSuffix)
	fmt.Fprintf(&b, "Environment=VIBECHAT_SITES_TARGET=%s\n", d.SitesTarget)
	b.WriteString("Environment=VIBECHAT_TRUSTED_PROXIES=127.0.0.1\n")
	if d.StudioHost != "" {
		fmt.Fprintf(&b, "Environment=VIBECHAT_ALLOWED_HOSTS=%s\n", d.StudioHost)
		b.WriteString("Environment=VIBECHAT_BROWSER_LOGIN=1\n")
	}
	return b.String()
}

// DNSNames are the names the DNS check resolves: the sites name, a random-looking preview name (the wildcard) and the
// Studio name.
func (d DomainSetup) DNSNames() []string {
	out := []string{d.SitesTarget, "vibechat-dns-check." + d.PreviewSuffix}
	if d.StudioHost != "" {
		out = append(out, d.StudioHost)
	}
	return out
}

// DomainRecords are the DNS records the owner adds, one per line, for messages and the docs.
func (d DomainSetup) DomainRecords(ip string) []string {
	if ip == "" {
		ip = "<server IPv4>"
	}
	out := []string{d.SitesTarget + " A " + ip, "*." + d.PreviewSuffix + " A " + ip}
	if d.StudioHost != "" {
		out = append(out, d.StudioHost+" A "+ip)
	}
	return out
}

func (w *wizard) domainVars() map[string]string {
	d := *w.cfg.DomainSetup
	return map[string]string{
		"CADDYFILE": d.Caddyfile(), "CADDY_FILE": CaddyFile, "CADDY_MARKER": CaddyMarker,
		"DROPIN": d.DropIn(), "DROPIN_FILE": DomainDropIn,
		"FW_FILE": FirewallFile, "FW_TABLE": FirewallTable, "WEB_FILE": FirewallWebFile, "WEB_PORTS": WebPorts,
		"NAMES": strings.Join(d.DNSNames(), " "), "APP_ADDRS": strings.Join(d.Addresses, " "),
		"RECORDS": strings.Join(d.DomainRecords(firstOr(d.Addresses, "")), "; "),
		"DSTATE":  DomainStateFile, "DSTATE_BODY": d.stateJSON(),
	}
}

func (d DomainSetup) stateJSON() string {
	return fmt.Sprintf("{\n  \"previewSuffix\": %q,\n  \"sitesTarget\": %q,\n  \"studioHost\": %q\n}\n", d.PreviewSuffix, d.SitesTarget, d.StudioHost)
}

func firstOr(l []string, def string) string {
	if len(l) > 0 {
		return l[0]
	}
	return def
}

// domainCheck: Caddy runs this file, the inbound filter has 80/443, the container's drop-in is this one and the
// server started after it.
const domainCheck = `
command -v caddy >/dev/null 2>&1 || exit 3
printf '%s' "$CADDYFILE" | cmp -s - "$CADDY_FILE" || exit 3
systemctl is-active -q caddy.service || exit 3
[ "$(cat "$WEB_FILE" 2>/dev/null)" = "$WEB_PORTS" ] || exit 3
if nft list table inet "$FW_TABLE" >/dev/null 2>&1; then
	# Captured, not piped into grep -q: under pipefail an early-exiting grep fails the pipeline (SIGPIPE).
	case "$(nft list chain inet "$FW_TABLE" wan 2>/dev/null)" in *"tcp dport { 80, 443 } accept"*) ;; *) exit 3 ;; esac
	` + firewallRules + `
	cmp -s "$FW_FILE.new" "$FW_FILE" || { rm -f "$FW_FILE.new"; exit 3; }
	rm -f "$FW_FILE.new"
fi
cur="$(incus exec "$C" -- cat "$DROPIN_FILE" 2>/dev/null </dev/null)" || exit 3
[ "$cur" = "${DROPIN%$'\n'}" ] || exit 3
incus exec "$C" -- systemctl is-active -q vibechat-server.service </dev/null || exit 3
mt="$(incus exec "$C" -- stat -c %Y "$DROPIN_FILE" </dev/null)" || exit 3
st="$(incus exec "$C" -- systemctl show --timestamp=unix -p ActiveEnterTimestamp --value vibechat-server.service </dev/null)" || exit 3
st="${st#@}"
[ -n "$st" ] && [ "${st%%.*}" -ge "$mt" ] || exit 3
[ "$(cat "$STATE/$DSTATE" 2>/dev/null)" = "${DSTATE_BODY%$'\n'}" ] || exit 3
`

const domainApply = `
refuse() { echo "$*" >&2; exit 4; }
# ours: the file starts with this step's marker line (a prefix of its first line).
ours() { l="$(head -n 1 "$1")"; case "$l" in "$CADDY_MARKER"*) return 0 ;; esac; return 1; }
sub dns
# The names must point at this server before Caddy asks Let's Encrypt for a certificate.
command -v resolvectl >/dev/null 2>&1 && resolvectl flush-caches >/dev/null 2>&1 || true
mine=" $APP_ADDRS $({ ip -4 -o addr show scope global 2>/dev/null || true; } | awk '{sub(/\/.*/, "", $4); print $4}' | paste -sd' ' -) "
v6="$({ ip -6 -o addr show scope global 2>/dev/null || true; } | grep -c . || true)"
me="$(echo $mine | awk '{print $1}')"
bad=""
for n in $NAMES; do
	got="$({ getent ahostsv4 "$n" 2>/dev/null || true; } | awk '{print $1}' | sort -u | paste -sd' ' -)"
	shown="$n"
	case "$n" in vibechat-dns-check.*) shown="*.${n#vibechat-dns-check.}" ;; esac
	if [ -z "$got" ]; then
		bad="$bad; $shown has no A record yet"
		continue
	fi
	for ip in $got; do
		case "$mine" in *" $ip "*) ;; *) bad="$bad; $shown points at $ip, not at this server ($me)" ;; esac
	done
	six="$({ getent ahostsv6 "$n" 2>/dev/null || true; } | awk '$1 !~ /^::ffff:/ && $1 ~ /:/ {c++} END {print c+0}')"
	if [ "$v6" = 0 ] && [ "$six" != 0 ]; then
		bad="$bad; $shown has an AAAA record, but this server has no IPv6: remove it"
	fi
done
if [ -n "$bad" ]; then
	echo "DNS is not ready yet: ${bad#; }. Records to add at the DNS provider: $RECORDS. DNS changes can take up to an hour; run this step again then." >&2
	exit 6
fi
sub caddy
# Nothing else may serve 80/443 here: another web server, or a forward of these ports to a container.
busy="$(ss -Htlnp 2>/dev/null | awk '$4 ~ /:(80|443)$/' | grep -v '"caddy"' || true)"
[ -z "$busy" ] || refuse "another program listens on port 80 or 443 on this server: $(echo "$busy" | grep -o '"[^"]*"' | sort -u | paste -sd, -); stop it or use a server without a web server"
rules="$(nft list ruleset 2>/dev/null || true)"
if printf '%s\n' "$rules" | grep -E 'dport (\{[^}]*\b(80|443)\b[^}]*\}|(80|443)\b).*dnat' >/dev/null; then
	refuse "this server forwards port 80 or 443 elsewhere (an nftables dnat rule); the Domain step needs these ports for its own TLS edge"
fi
if [ -f "$CADDY_FILE" ] && ! ours "$CADDY_FILE"; then
	if ! grep -q 'root \* /usr/share/caddy' "$CADDY_FILE"; then
		refuse "Caddy on this server has its own configuration ($CADDY_FILE); the Domain step does not overwrite it"
	fi
fi
command -v caddy >/dev/null 2>&1 || { apt-get update -qq && apt-get install -y -qq caddy >/dev/null; }
install -d -m 755 "$(dirname "$CADDY_FILE")"
if [ -f "$CADDY_FILE" ] && ! ours "$CADDY_FILE" && [ ! -e "$CADDY_FILE.vibechat-orig" ]; then
	cp -p "$CADDY_FILE" "$CADDY_FILE.vibechat-orig"
fi
printf '%s' "$CADDYFILE" > "$CADDY_FILE.new"
if ! out="$(caddy validate --adapter caddyfile --config "$CADDY_FILE.new" 2>&1)"; then
	rm -f "$CADDY_FILE.new"
	echo "caddy validate refused the configuration; nothing changed: $(printf '%s\n' "$out" | tail -n 3)" >&2
	exit 1
fi
chmod 644 "$CADDY_FILE.new"
if ! cmp -s "$CADDY_FILE.new" "$CADDY_FILE"; then
	[ -f "$CADDY_FILE" ] && cp -p "$CADDY_FILE" "$CADDY_FILE.prev"
	mv "$CADDY_FILE.new" "$CADDY_FILE"
	systemctl enable -q caddy.service
	if systemctl is-active -q caddy.service; then systemctl reload caddy.service || systemctl restart caddy.service; else systemctl restart caddy.service; fi
else
	rm -f "$CADDY_FILE.new"
	systemctl enable -q caddy.service
	systemctl is-active -q caddy.service || systemctl restart caddy.service
fi
sub firewall
# 80 and 443 in the wizard's own inbound table: the whole table is replaced in one nft transaction (SSH stays).
install -d -m 755 "$(dirname "$WEB_FILE")"
printf '%s\n' "$WEB_PORTS" > "$WEB_FILE.tmp" && mv "$WEB_FILE.tmp" "$WEB_FILE"
if nft list table inet "$FW_TABLE" >/dev/null 2>&1; then
	` + firewallRules + `
	nft -c -f "$FW_FILE.new" || { rm -f "$FW_FILE.new"; echo "nft refused the inbound filter; nothing changed" >&2; exit 1; }
	nft -f "$FW_FILE.new" || { rm -f "$FW_FILE.new"; echo "nft could not load the inbound filter; nothing changed" >&2; exit 1; }
	chmod 644 "$FW_FILE.new" && mv "$FW_FILE.new" "$FW_FILE"
fi
sub server
cur="$(incus exec "$C" -- cat "$DROPIN_FILE" 2>/dev/null </dev/null || true)"
if [ "$cur" != "${DROPIN%$'\n'}" ] || ! incus exec "$C" -- systemctl is-active -q vibechat-server.service </dev/null; then
	printf '%s' "$DROPIN" | incus exec "$C" -- sh -c 'install -d -m 755 "$(dirname "$1")" && cat > "$1.tmp" && chmod 644 "$1.tmp" && mv "$1.tmp" "$1"' sh "$DROPIN_FILE"
	incus exec "$C" -- systemctl daemon-reload </dev/null
	incus exec "$C" -- systemctl restart vibechat-server.service </dev/null
fi
ok=0
for _ in $(seq 1 100); do
	if incus exec "$C" -- curl -fsS -o /dev/null http://127.0.0.1:18120/runtime/v1/host/hello >/dev/null 2>&1 </dev/null; then ok=1; break; fi
	sleep 0.3
done
[ "$ok" = 1 ] || { echo "vibechat-server does not answer after the restart: $(incus exec "$C" -- journalctl -u vibechat-server -n 3 --no-pager -o cat </dev/null 2>/dev/null | tail -n 3)" >&2; exit 1; }
install -d -m 700 "$STATE"
printf '%s' "$DSTATE_BODY" > "$STATE/$DSTATE.tmp" && mv "$STATE/$DSTATE.tmp" "$STATE/$DSTATE"
`

func (w *wizard) domainStepCheck(ctx context.Context) (bool, error) {
	if w.cfg.DomainSetup == nil {
		return true, nil // nothing asked: the step has nothing to do
	}
	return w.checkScript(ctx, script(StepDomain, "check", w.vars(w.domainVars()), domainCheck), nil)
}

func (w *wizard) domainStepApply(ctx context.Context) error {
	t := &subTracker{w: w, step: StepDomain}
	sc := script(StepDomain, "apply", w.vars(w.domainVars()), subPrelude+strings.TrimLeft(domainApply, "\n"))
	var res Result
	var err error
	if sr, ok := w.r.(StreamRunner); ok {
		res, err = sr.RunStream(ctx, sc, nil, t.line)
	} else {
		res, err = w.r.Run(ctx, sc, nil)
		for _, l := range strings.Split(string(res.Stderr), "\n") {
			t.line(l)
		}
	}
	if err != nil {
		t.fail()
		return err
	}
	switch res.Code {
	case 0:
		t.finish()
		return nil
	case dnsExit:
		t.fail()
		return &Error{Code: ProblemDNS, Message: lastLine(res.Stderr)}
	case refuseExit:
		t.fail()
		return &Error{Code: ProblemUnsupported, Message: lastLine(res.Stderr)}
	}
	t.fail()
	return fmt.Errorf("exit %d: %s", res.Code, tail(res.Stderr))
}

// domainDefaults are the defaults and checks of ApplyDomain.
func (c *Config) domainDefaults() error {
	if c.Container == "" {
		c.Container = "vibechat-owner"
	}
	if !nameRe.MatchString(c.Container) {
		return fmt.Errorf("%q is not an instance name", c.Container)
	}
	if c.DomainSetup == nil {
		return errors.New("no names")
	}
	d, err := NormalizeDomainSetup(*c.DomainSetup)
	if err != nil {
		return err
	}
	c.DomainSetup = &d
	return nil
}

// ApplyDomain puts the names on a server the wizard set up before (DomainSteps): Hooks.Connect opens root with the
// app's admin key; the domain step, then verify (doctor, the app's tunnel login, the snapshot). Projects, sites, the
// token and the tunnel stay; the server restarts once when its names change.
func ApplyDomain(ctx context.Context, cfg Config, h Hooks) error {
	if h.Progress == nil {
		h.Progress = func(string, string, string) {}
	}
	if h.Log == nil {
		h.Log = func(string) {}
	}
	if err := cfg.domainDefaults(); err != nil {
		return &Error{Step: StepConnect, Code: ProblemBadInput, Message: err.Error()}
	}
	h.Progress(StepConnect, Running, "")
	r, err := h.Connect(ctx)
	if err != nil {
		var pe *Error
		if errors.As(err, &pe) {
			h.Progress(StepConnect, Failed, pe.Message)
			return pe
		}
		h.Progress(StepConnect, Failed, err.Error())
		return &Error{Step: StepConnect, Code: ProblemUnreachable, Message: err.Error()}
	}
	h.Progress(StepConnect, Done, "")
	w := &wizard{cfg: cfg, h: h, r: r, stateFile: "domain-state.json"}
	for _, s := range w.steps() {
		if !slices.Contains(DomainSteps, s.id) {
			continue
		}
		if err := w.run(ctx, s); err != nil {
			return err
		}
	}
	return nil
}
