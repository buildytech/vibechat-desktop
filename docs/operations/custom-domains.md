# Custom domains

A project's own domain serves its **published** site: the production build of a managed site, never the preview.
Design: [ADR 0020](../adr/0020-custom-domains.md). The private edition at app.buildy.tw uses the sites target
`sites.buildy.tw`.

## Server setup (once)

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
