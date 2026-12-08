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

1. Register a domain that is not a subdomain of the Studio's (for example `example-preview.net`).
2. DNS: a wildcard record pointing at the edge:

   ```
   *.example-preview.net.  A     <edge IPv4>
   *.example-preview.net.  AAAA  <edge IPv6>   (only if the edge has IPv6)
   ```

   Use a sub-label (`*.p.example-preview.net`, suffix `p.example-preview.net`) if the apex serves something else.
3. Edge (Caddy): copy the `*.preview.app.example` block of ADR 0018 to the new name, keep
   `frame-ancestors https://app.example.com` (the Studio's origin), `on_demand` TLS with the `ask` endpoint, and
   reload (`caddy validate`, then `systemctl reload caddy`).
4. Server: set the suffix in the unit drop-in and restart:

   ```ini
   # /etc/systemd/system/vibechat-server.service.d/preview-public.conf
   [Service]
   Environment=VIBECHAT_PREVIEW_PUBLIC_SUFFIX=example-preview.net
   ```

5. Check: open a project's preview from the Studio; `curl -sI https://<id>.example-preview.net/` without a grant answers
   403; the start log has no "same site as the Studio" line.

Keep the old suffix's DNS and Caddy block until no open Studio tab uses it; then remove them.
