# Preview domain

On a private-browser server (the Studio opened at `https://app.example.com`) previews can also open at
`https://<projectId>.<suffix>/` behind the same TLS edge ([ADR 0018](../adr/0018-public-preview-gateway.md)). This page
is about choosing `<suffix>`.

## Same site or a separate domain

Browsers group origins into **sites** by registrable domain (eTLD+1): `x.preview.app.example.com` and
`app.example.com` are the same site, `x.example-preview.net` is another one.

| Suffix | Example | What project code on a preview can do to the Studio |
| --- | --- | --- |
| under the Studio's domain | `preview.app.example.com` | its requests to the Studio are same-site, so the browser sends the Studio's `SameSite=Strict` session cookie along. The server refuses them (Fetch Metadata guard, `sameSiteGuard`), but that guard is the only line |
| a separate registrable domain (recommended) | `example-preview.net` | its requests are cross-site: the session cookie is never sent, and the guard is a second line |

The server logs at start when the suffix shares a site with one of `VIBECHAT_ALLOWED_HOSTS`.

## How the preview opens cross-site

Nothing changes in the grant flow: the Studio asks for a one-time grant URL `https://<id>.<suffix>/?__buildy_grant=...`
and frames it; the gateway trades the grant for its cookies:

- `vibechat_preview` (`SameSite=None; Secure; Partitioned`): the one a **cross-site iframe** uses. Partitioned cookies
  (CHIPS) are kept per top-level site, so third-party-cookie blocking does not drop them in Chrome, Edge and Firefox.
- `vibechat_preview_lax` (`SameSite=Lax; Secure`): the one a preview opened in its **own tab** uses.

Limits:

- A browser that blocks every third-party cookie and has no CHIPS (older Safari, or a strict privacy setting) does not
  keep the iframe's cookie: the first page loads (the grant), its scripts and styles do not. Use **Open in new
  window** in the Preview panel; a top-level tab works everywhere.
- A managed site's own sign-in cookie (for example the Go starter's `site_session`, usually `SameSite=Lax`) is not
  sent inside a cross-site iframe. Sign in to the site in its own window.
- The Studio's CSP allows frames from `https://*.<suffix>` only for the configured suffix.

## Setup

A server set up by the desktop app gets steps 2 to 4 from Settings → Server → **Domain and HTTPS**
([ADR 0028](../adr/0028-domain-https.md)): add the wildcard record, enter the suffix, run. By hand:

1. Register a domain that is not a subdomain of the Studio's (for example `example-preview.net`). Give previews a
   sub-label of it (`*.preview.example-preview.net`, suffix `preview.example-preview.net`); the rest of the domain
   stays free for other things.
2. DNS: a wildcard record pointing at the edge. A plain wildcard `*.example-preview.net` also covers the sub-label;
   a narrower `*.preview.example-preview.net` is enough and keeps other names off the server.

   ```
   *.example-preview.net.  A     <edge IPv4>
   *.example-preview.net.  AAAA  <edge IPv6>   (only if the edge has IPv6)
   ```

   Also set a CAA record that allows your CA (for Let's Encrypt: `0 issue "letsencrypt.org"`).
3. Edge (Caddy): copy the `*.preview.app.example` block of ADR 0018 to the new name, keep
   `frame-ancestors https://app.example.com` (the Studio's origin), `on_demand` TLS with the `ask` endpoint, and
   reload (`caddy validate`, then `systemctl reload caddy`).
4. Server: set the suffix in the unit drop-in and restart (a restart ends the web sessions):

   ```ini
   # /etc/systemd/system/vibechat-server.service.d/preview-public.conf
   [Service]
   Environment=VIBECHAT_PREVIEW_PUBLIC_SUFFIX=preview.example-preview.net
   ```

5. Check: open a project's preview from the Studio; `curl -sI https://<id>.preview.example-preview.net/` without a
   grant answers 403; the start log has no "same site as the Studio" line. The Studio's CSP `frame-src` and the
   gateway's ask both follow the configured suffix, so nothing else has to change.

## Certificates: one per preview, only for a running one

A wildcard DNS record is not a wildcard certificate. Without a DNS API token for DNS-01, the edge orders a certificate
for each preview name on its first visit (Caddy on-demand TLS) and asks the gateway first
(`/.well-known/vibechat/preview-tls-ask`). The gateway answers 200 only for `<project id>.<suffix>` of a preview that
runs, so a name nobody created never gets a certificate. Any other name under the domain has no certificate and no
route: the TLS handshake fails, so the rest of the domain stays free for other sites.

Mind the CA's rate limits: Let's Encrypt allows 50 new certificates per registered domain per week, and every project's
preview is a new name. For many projects use a wildcard certificate (DNS-01 with a DNS provider module) instead of
on-demand TLS.

## The domain's own pages

The preview suffix takes only its own sub-label. The apex and `www` can serve a small static page from the same
edge. Keep it free of anything of value, because for the browser it is the same site as the previews: no sign-in, no
cookies, no scripts, no forms. A stub with `default-src 'none'` and HSTS (no `preload`) is enough; send `www` to the
apex with a 301.

## Moving from the old suffix

Switch cleanly: change the Caddy block and the server suffix together, so new grant URLs use the new name at once (a
grant lives 60 seconds, so none is lost). Leave a block for the old suffix that answers 410 until its certificates
expire, then remove it; the gateway no longer approves certificates for the old names.
