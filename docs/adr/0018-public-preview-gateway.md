# ADR 0018: Public preview gateway for the private-browser profile

Status: accepted (owner decision of 2026-12-06: previews of the private edition at app.buildy.tw open from a remote
browser at `https://<projectId>.preview.app.buildy.tw`; the owner pointed `*.preview.app.buildy.tw` at the server).
Extends [ADR 0003](0003-editions.md) (private-browser profile) and the preview gateway of `server/internal/preview`.
Note of 2026-12-08 ([ADR 0019](0019-security-hardening.md)): a suffix on a separate registrable domain is supported and
recommended; see [preview domain](../operations/preview-domain.md).

## Context

- vibechat-server serves previews on its gateway listener (127.0.0.1:18121) by Host, `<id>.preview.localhost:18121`.
  `*.localhost` resolves to loopback, so this only works through the desktop app's SSH tunnel.
- The private-browser profile (Studio at `https://app.example` behind the owner's TLS edge, browser sign-in) had no
  way to show a preview: the grant URL pointed at `*.preview.localhost`.
- The gateway's access rules were written for loopback: a request passes with a one-time grant (60 s, single use), the
  preview's session cookie, **or** a browser same-origin mark (`Sec-Fetch-Site: same-origin`, an Origin or Referer
  equal to the preview origin). On the internet those headers are whatever a client writes, so the third rule would
  open every public preview to `curl -H 'Sec-Fetch-Site: same-origin'`.
- Previews on `<id>.preview.app.example` are the **same site** (registrable domain) as the Studio on `app.example`.
  Browsers send the Studio's `SameSite=Strict` session cookie on requests a preview page (project code, written by the
  agent) makes to `app.example`.

## Decision

1. **Opt-in public suffix.** `vibechat-server serve --preview-public-suffix preview.app.example`
   (`VIBECHAT_PREVIEW_PUBLIC_SUFFIX`). Empty by default: nothing changes for the desktop app and the tunnel. The
   listener stays on loopback; the edge reaches it through the operator's own forwarder.
2. **Names.** With a suffix the gateway also answers `<id>.<suffix>` (no port, or `:443`); `<id>` is the project id
   (lower-case hex). Other names and ports get 404, as before.
3. **Grant URL by the way the Studio came in.** `POST /projects/:id/preview/grant` returns
   `https://<id>.<suffix>/?__buildy_grant=...` when the request's Host is not loopback (the Studio was opened through the
   owner's domain) and the gateway has a suffix (`host.PublicPreview`); a loopback Host (the tunnel, the desktop app's Go
   side) keeps `http://<id>.preview.localhost:<port>/`. The status URL stays the tunnel one.
4. **Authentication on a public name: grant or cookie, nothing else** (the site's API, point 5, aside). The one-time
   grant is traded for the preview's session cookies, now `Secure` (both), `HttpOnly`, host-only on `<id>.<suffix>`, random per preview run; the
   same-origin marks are ignored on public names (they still count on the tunnel names). Module imports, the HMR
   WebSocket and reloads carry the cookie: the Studio (`app.example`) and the preview are the same site, so the cookie is
   first-party even inside the Studio iframe (no third-party cookie blocking). A request without grant or cookie gets 403
   ("This preview link has expired"), never the dev server. Considered and not taken: a session cookie on the parent
   domain (`Domain=app.example`) would give every preview (project code) the Studio's session; a signed long-lived
   token in the URL leaks through Referer and logs. The existing grant (60 s, single use, stripped by the Studio and by
   the gateway before the dev server) is the short-lived token exchanged for a host-only cookie.
5. **The site's own API is not behind the preview's auth** (owner decision of 2026-12-06). On a public name,
   `/mcp` and `/api/v1` (exact, or below) go straight to the site without the grant or cookie: the site enforces its
   own bearer tokens (managed mode, [ADR 0017](0017-managed-mode.md), phase 2) and its own rules for public `GET
   /api/v1` reads. Only a clean path counts: `..` segments, `//`, a backslash or an encoded slash, dot or backslash
   keep the request behind the preview's auth, so a later normalization by the site cannot turn `/api/v1/../admin`
   into an unauthenticated `/admin`. The preview's cookies are still stripped before the site. Everything else on the
   preview name stays behind the grant or cookie. Since 0.2.38 the same holds on the local names
   (`<id>.preview.localhost:<port>`, a per-project `127.0.0.1` port), after the Host check: an MCP client on the desktop
   posts there with a bearer token and no grant, cookie or Origin. Consequence: an agent with a site
   token reaches `https://<id>.<suffix>/mcp` while the preview runs (the site lives in the dev server).
6. **HMR.** With a suffix the dev server's HMR client uses port 443 over `wss` (`{hmrPort}`, `{hmrProtocol}` in the run
   profile's DevEnv); a page opened through the tunnel on such a server loads without HMR.
7. **Same-site guard on the Studio's origin.** On the private-browser profile (allowed hosts or browser sign-in set)
   the API refuses a request the browser marks `Sec-Fetch-Site: same-site` or `cross-site` unless it is a top-level
   GET/HEAD navigation, and, without Fetch Metadata, a POST/PUT/PATCH/DELETE whose Origin is not the request's Host.
   This keeps preview pages from driving the Studio's API with the owner's session (CSRF from a sibling name). Bearer
   clients send none of these headers and are not affected.
8. **On-demand TLS ask.** `GET /.well-known/vibechat/preview-tls-ask?domain=<name>` on the gateway answers 200 only
   when `<name>` is `<id>.<suffix>` of a preview that runs (or starts), else 404. It is served only when the Host is not
   a preview name, so the edge's preview route cannot reach it. The edge asks before it orders a certificate, so random
   names never get one (and never spend the ACME rate limit).

## Edge (Caddy) for the preview names

```
{
	on_demand_tls {
		ask http://<server>:18121/.well-known/vibechat/preview-tls-ask
	}
}
*.preview.app.example {
	tls { on_demand }
	header {
		defer
		Strict-Transport-Security "max-age=31536000"
		X-Content-Type-Options "nosniff"
		Referrer-Policy "strict-origin-when-cross-origin"
		+Content-Security-Policy "frame-ancestors https://app.example"
		Cross-Origin-Opener-Policy "same-origin-allow-popups"
		-X-Frame-Options
		-Server
	}
	# The site's API (point 5): streamed answers (MCP streamable HTTP, SSE) are passed on as they come, never
	# compressed or buffered by the edge.
	@siteapi path /mcp /mcp/* /api/v1 /api/v1/*
	handle @siteapi {
		reverse_proxy <server>:18121 {
			flush_interval -1
		}
	}
	handle {
		encode zstd gzip
		reverse_proxy <server>:18121 {
			flush_interval -1
		}
	}
}
```

- **Streaming.** `/mcp` and `/api/v1` skip `encode` (a compressor may hold SSE chunks) and flush at once
  (`flush_interval -1`). The edge sets no read, write or response timeout on them; idle keep-alive connections close
  after the server's idle timeout. WebSockets (HMR) pass through `reverse_proxy` as they are.
- **Rate limiting.** Stock Caddy has no rate limiter (the `rate_limit` handler is a third-party module that needs a
  custom build), and an nft meter can only count connections per source address, not paths. Not added for now: the
  site's bearer tokens are the gate, and the edge's connection limits apply. The next step, if abuse shows, is a
  per-token limit in the site's API (it knows the token) or a Caddy build with the rate-limit module.

- **Framing.** `X-Frame-Options: SAMEORIGIN` would block the Studio iframe (`app.example` is another origin), so the
  edge sends `frame-ancestors https://app.example` instead: only the Studio may frame a preview. The gateway already
  strips the app's own frame headers for dev servers that are not PublicOrigin; a PublicOrigin app keeps its own policy
  and opens in its own window. The edge adds its CSP header after the upstream's (`defer`, `+`), so an app's own CSP
  stays and both apply.
- **COOP** is `same-origin-allow-popups` instead of `same-origin`: a preview opened in its own tab from the Studio is
  still cut off from its opener, and an app's own popups (OAuth sign-in in a dev site) keep working.
- The grant query (`__buildy_grant`) is dropped from the edge's access log.
- One certificate per preview name (Let's Encrypt): project ids appear in Certificate Transparency logs and each new
  previewed project spends one order of the registered domain's weekly limit. The ids are random and open nothing by
  themselves (point 4). A wildcard certificate over DNS-01 avoids both and needs a DNS API token at the edge; it is the
  better choice once the domain's DNS provider has one.

## Consequences

- The private edition shows previews in the Studio iframe and in a new tab from any browser, with TLS, behind the same
  one-time grant as the desktop app.
- Residual risk: a preview page can set cookies for the parent domain (cookie tossing), which can at most sign the
  owner out of the Studio or break another preview's session (values are random; a wrong one is refused). A separate
  registrable domain for previews removes this; the Extended edition's published sites should use one.
