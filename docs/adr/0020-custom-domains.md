# ADR 0020: Custom domains and published sites

Status: accepted (owner decision of 2026-12-08: "custom domain via CNAME", milestone alexy-os/chaosbun#166 step 2;
the CNAME target of app.buildy.tw is `sites.buildy.tw`; the domain serves the production build, published with a
Publish button, never the preview). Extends [ADR 0003](0003-editions.md) (`branding.publishDomain`),
[ADR 0017](0017-managed-mode.md) (managed sites) and [ADR 0018](0018-public-preview-gateway.md) (the gateway and its
on-demand TLS ask).

## Context

- A project ran only as a preview: the dev loop (`go-dev`, `cargo-dev`, Vite) behind the preview gateway, with
  `APP_ENV=local`, debug pages, build-log pages and live rebuilds of whatever the agent writes. That must never be the
  public site.
- A managed site (ADR 0017) keeps its content in its own PostgreSQL database, so a second process can serve the same
  content.
- The edge (Caddy) already orders certificates on demand behind the gateway's ask, and there is one ask URL per edge.

## Decision

1. **One domain per project** (Regular license, last write wins); an apex also answers on `www`, which redirects
   (308) to the apex. Extended adds wildcard names and one container per site later; not in this record.
2. **DNS.** The owner adds a CNAME to the server's sites target (`vibechat-server serve --sites-target`, e.g.
   `sites.buildy.tw`, whose A record is the server; DNS only, no proxy) or, at an apex, A records to the server's
   address (or an ALIAS/ANAME to the target). No AAAA: the server has no IPv6, and an AAAA record is reported.
3. **Ownership: a TXT token**, `_buildy-verify.<domain> = buildy-verify=<random 128 bit>`, per project and domain. A
   CNAME match alone is not proof: a domain that still points at the server after its owner left would be taken by
   anyone. The host checks the TXT record and that the name resolves to the server's addresses only (via the target's
   A records, or `--sites-addresses`), on demand (`POST domains/verify`) and by itself (every minute in the first hour,
   then less; verified domains every six hours; three failed checks in a row turn a verified domain into an error and it
   stops serving). Verification of the same domain by another project moves it there and unpublishes the old one.
4. **Refused names:** IP literals, single labels, public suffixes, `localhost`, the Studio's own domains and their
   subdomains, the preview suffix and its names, and the sites target itself. A domain on the Studio's registrable
   domain is allowed with a note (weaker isolation, the same residual risk as ADR 0018).
5. **Publish = a production process** (package `live`), only for a managed site of the Laravel starters: the host
   builds the release binary (`go build -trimpath` with `CGO_ENABLED=0`, or `cargo build --release` with the PostgreSQL
   features) into `.vibechat/live/site` (out of git, through a temporary name so a running site keeps its file), and
   runs `site serve` in the tools jail with the managed database and `APP_ENV=production`, `APP_DEBUG=false`,
   `APP_URL=https://<domain>`, `AUTO_MIGRATE=false` (the preview migrates), `SEED_DEMO=false`, `TRUSTED_PROXIES` =
   loopback, on its own loopback port. It counts as live when `/healthz` answers 200 for the domain's Host. A new
   Publish replaces the running process only when the new one is healthy; a failure keeps the old one. Content changes
   show at once (the database is shared); code changes after the next Publish. A published site starts again after a
   server restart (no rebuild) and on its first request. Unpublish stops it at once.
6. **Routing.** The gateway asks the host first for every Host that is not a preview name (`preview.SiteRouter`): a
   verified, published domain goes to its production process (Host kept, `X-Forwarded-Proto: https`); its `www`
   redirects; a known but unpublished or unverified domain gets a neutral 404 page; any other name is left to the
   gateway as before. The preview, its grant and its cookie are never involved, and `/.well-known/vibechat/*` on a
   custom domain is a 404.
7. **TLS.** The existing ask (`/.well-known/vibechat/preview-tls-ask`) also answers 200 for a verified domain of a
   published site, and for its `www` when that name points at the server. Nothing else gets a certificate, so failed
   ACME orders (5 per name per hour) and the weekly limits are not spent on strangers' names.
8. **Edge.** A catch-all `https://` site with `tls { on_demand }` proxies to the gateway with the Host passed on; the
   more specific blocks (the Studio, the previews, the stub domain) win. Headers: HSTS `max-age=86400` without
   `includeSubDomains` or `preload` (the owner's domain has other names, and HSTS cannot be taken back), `nosniff`,
   `Referrer-Policy`; the site's own headers stay. Plain HTTP redirects to HTTPS for names (an IP literal is closed).
9. **Studio:** Project settings > Domain (only when `GET domains` says `available`): the domain field, the DNS records
   with copy buttons, the check status, Publish and Unpublish. The desktop app has no sites target: the section is
   hidden.

## Consequences

- A published site is a second long-running process per project (memory and CPU on a small server).
- Production refuses the starters' demo admin password: the owner sets a real one before publishing.
- The SQLite (unmanaged) projects cannot publish: two processes on one SQLite file with migrations on boot are not
  safe. Switch to managed mode first.
- Moderation of what a published site shows stays an open item of ADR 0003.
