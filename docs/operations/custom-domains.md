# Custom domains

A project's own domain serves its **published** site: the production build of a managed site, never the preview.
Design: [ADR 0020](../adr/0020-custom-domains.md). The private edition at app.buildy.tw uses the sites target
`sites.buildy.tw`.

## Server setup with the desktop app (recommended)

On a server set up by the desktop wizard, Settings → Server → **Domain and HTTPS** (or the same fields on the setup
start screen) does all of the manual setup below ([ADR 0028](../adr/0028-domain-https.md)):

1. Add the DNS records first, DNS only (no proxy), for the server's public IPv4, and no AAAA unless the server has IPv6:

   ```
   sites.example.net.       A    <server IPv4>
   *.preview.example.net.   A    <server IPv4>
   example.net.             CAA  0 issue "letsencrypt.org"   (optional)
   ```

2. Enter the preview suffix `preview.example.net` and the sites target `sites.example.net` (a Studio name only for the
   private-browser edition; leave it empty for the desktop app) and run. The step stops with the missing records if
   DNS has not caught up yet; run it again later.
3. It writes `/etc/caddy/Caddyfile` on the host (the original is kept as `Caddyfile.vibechat-orig`, the previous one
   as `Caddyfile.prev`), opens 80/443 (`/etc/vibechat/host-firewall.web` plus one accept line in the `vibechat_host`
   table), and sets the names in `/etc/systemd/system/vibechat-server.service.d/50-vibechat-domain.conf` in the
   container. Let's Encrypt is reached from the host, so the container's egress allowlist does not matter.
4. It refuses, with nothing changed, a host where another program listens on 80/443, an nftables rule forwards them
   elsewhere, or Caddy already has a configuration of its own.

Then Project settings → **Domain** appears in the Studio. Once a suffix is set, previews opened through the desktop
app's tunnel keep working, but their live reload (HMR) connects to the public name on port 443, which the tunnel does
not carry: reload the preview to see a change.

## Server setup by hand (once)

1. **A sites target.** One DNS name whose A record is the server, DNS only (no proxy, no AAAA unless the server has
   IPv6), for example `sites.example.com A 203.0.113.10`. It serves nothing itself: it is what owners CNAME to.
2. **The server.** It needs the public preview gateway ([preview domain](preview-domain.md)) and the target:

   ```ini
   # /etc/systemd/system/vibechat-server.service.d/sites.conf
   [Service]
   Environment=VIBECHAT_SITES_TARGET=sites.example.com
   # Optional, when the target's A records are not the server's public address:
   # Environment=VIBECHAT_SITES_ADDRESSES=203.0.113.10
   ```

   The start log says `sites: custom domains CNAME to sites.example.com (ADR 0020)`.
3. **The edge (Caddy).** The same `on_demand_tls { ask … }` as the previews (the ask now also approves verified,
   published domains), plus a catch-all site after the specific ones, and HTTP to HTTPS for names:

   ```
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
   	reverse_proxy <server>:18121 {
   		header_up Host {host}
   		flush_interval -1
   	}
   }

   http:// {
   	@ip header_regexp Host ^[0-9.:\[\]]+$
   	abort @ip
   	redir https://{host}{uri} 308
   }
   ```

   HSTS is one day and never `includeSubDomains` or `preload`: the domain belongs to the site's owner, who may run
   other names on it, and a browser keeps HSTS for the whole max-age. Validate (`caddy validate`) before a reload.

## Attaching a domain (the site's owner)

1. The project must be a managed site (Project settings > Managed mode) of the Laravel starters, with a real admin
   password (production refuses the demo one).
2. Project settings > Domain: enter the domain. The Studio lists the records to add at the domain's DNS provider:
   - a subdomain (`blog.example.org`): `CNAME blog.example.org -> sites.example.com`;
   - an apex (`example.org`): `A example.org -> <server IPv4>` (or ALIAS/ANAME to the target), and optionally
     `CNAME www.example.org -> sites.example.com` (www then redirects to the apex); remove any AAAA record;
   - always `TXT _buildy-verify.<domain> = buildy-verify=<token>` (proves the domain is yours).
3. Check DNS now (the server also checks by itself). When the status is Verified, press **Publish**: the server builds
   the production version and starts it; the first HTTPS request orders the certificate (a few seconds).
4. **Unpublish** stops the site at once; **Remove domain** also forgets the domain. Remove the DNS records afterwards.

## Checks

- `curl -sI https://<domain>/` answers the site (200) with the edge's HSTS header; the certificate issuer is Let's
  Encrypt.
- A name that is not a verified, published domain gets no certificate (the TLS handshake fails).
- `curl -s 'http://<server>:18121/.well-known/vibechat/preview-tls-ask?domain=<domain>'` from the edge: 200 only for a
  published domain.
