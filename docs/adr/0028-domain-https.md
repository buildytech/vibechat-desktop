# ADR 0028: Domain and HTTPS from the desktop app

Status: accepted (BUI-61, 2026-12-09). Automates the manual edge setup of the public preview gateway
([ADR 0018](0018-public-preview-gateway.md)) and custom domains ([ADR 0020](0020-custom-domains.md)) on a server set
up by the desktop wizard.

## Context

- Custom domains and public previews need three things the wizard did not do: a TLS edge on 80/443, those ports open
  in the lockdown's firewall, and the names in the server's environment (`VIBECHAT_PREVIEW_PUBLIC_SUFFIX`,
  `VIBECHAT_SITES_TARGET`). Without the sites target, Project settings → Domain stays hidden (`available: false`).
- Doing it by hand meant root on the host, a Caddyfile, nftables and a systemd drop-in in the container. The owner asked
  for it in the app, on an installed server, without losing anything.
- The container's egress is an allowlist (ADR 0026); the host's is not. Let's Encrypt must be reached from where the
  certificates are ordered.

## Decision

1. **An optional twelfth step, `domain`**, after lockdown, with substeps `dns`, `caddy`, `firewall`, `server`. Its
   input is a preview suffix (at least three labels, wildcard DNS), a sites target and an optional Studio name (the
   private-browser edition). Without names it is skipped. The setup start screen has the fields; Settings → Server →
   **Domain and HTTPS** (`GET|POST /desktop/domain`) runs the step alone with the admin key (connect, domain, verify).
2. **DNS first.** Every name (the target, a probe name under the suffix, the Studio name) must resolve to an IPv4
   address of this server, and none may have an AAAA record when the server has no IPv6. Otherwise the step stops
   with problem code `dns`, the names that are wrong and the exact records to add; nothing has changed, and the owner
   runs it again later. Caddy never asks Let's Encrypt for a name that does not point here.
3. **Caddy on the host**, Debian's package. The Caddyfile is generated whole: global `on_demand_tls { ask }` at the
   server's preview gateway (`127.0.0.1:18121`, the container's proxy device), the `*.<suffix>` block of ADR 0018
   (`frame-ancestors` the Studio name or `'none'`), an optional Studio block to `127.0.0.1:18120`, the catch-all
   `https://` block of ADR 0020 (HSTS one day, 50 MB bodies, internal paths 404) and `http://` → 308. The new file is
   checked with `caddy validate` before it replaces the old one (kept as `Caddyfile.prev`; the package's original as
   `Caddyfile.vibechat-orig`), then Caddy reloads. Certificates are ordered from the host, outside the container's
   egress allowlist.
4. **Refuse rather than fight.** The step changes nothing on a host where another program listens on 80/443, an
   nftables rule forwards 80/443 elsewhere, or `/etc/caddy/Caddyfile` is neither ours (first-line marker) nor the
   package default (problem `unsupported`).
5. **80/443 in the lockdown's own table.** nftables drops are final in every base chain, so a second table cannot
   open what `vibechat_host` drops. The step writes `/etc/vibechat/host-firewall.web` (`80,443`); the lockdown's rule
   generator adds one `tcp dport { 80, 443 } accept` line when that file exists, and the table is replaced in one
   transaction after `nft -c`. Without the file the rules are byte for byte what they were; SSH is never touched.
6. **The server's names** go in `/etc/systemd/system/vibechat-server.service.d/50-vibechat-domain.conf` in the
   container: the suffix, the target, `VIBECHAT_TRUSTED_PROXIES=127.0.0.1`, and with a Studio name
   `VIBECHAT_ALLOWED_HOSTS` and `VIBECHAT_BROWSER_LOGIN=1`. The server restarts only when the drop-in changed, then
   the step waits for hello. Projects, sites, the token and the tunnel stay.
7. **Idempotent.** The check compares every artifact (Caddyfile, Caddy running, the web file and the live chain, the
   drop-in, the server started after it, `domain.json` in the provision state); a run with nothing to change skips.

## Consequences

- One click gives an installed server public previews and custom domains; the owner adds DNS records only.
- With a suffix set, live reload of a preview goes to the public name on 443, which the desktop tunnel does not carry:
  a preview opened through the tunnel works but needs a reload to show changes.
- A Studio name for the browser edition also needs the host token in the browser (the desktop app keeps it in its
  keychain); for the desktop app leave it empty.
- A host that already runs its own edge (another web server, a dnat of 80/443) keeps it; such a host is set up by hand
  as in ADR 0018 and ADR 0020.
- Let's Encrypt's limit of 50 certificates per registered domain per week applies to the preview suffix (one per
  running preview name).
