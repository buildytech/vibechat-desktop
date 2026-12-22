# Desktop app and web Studio

Both front doors show the **same Studio**, served by the same `vibechat-server`. The difference is how the browser
engine reaches the server and how it signs in.

| | Desktop app | Web Studio (`private-browser` profile) |
| --- | --- | --- |
| Example | the app on your laptop | a login-gated address such as `app.buildy.tw` |
| Transport | SSH tunnel built into the app (`golang.org/x/crypto/ssh`), no open ports on the server | HTTPS through your TLS reverse proxy (for example Caddy) to the loopback ports |
| Sign-in | the app holds the host token in the OS keychain and buys a one-time ticket for its window | a login form (`/auth/login`) where you paste the host token |
| Previews | `http://<id>.preview.localhost:<port>/` through the tunnel (a local port per project on macOS) | `https://<id>.<preview suffix>/` with wildcard DNS and on-demand TLS ([ADR 0018](../adr/0018-public-preview-gateway.md)) |
| Server settings in Studio | Settings → Server: connection, update, admin key, diagnostics | the routes the app itself answers (`/runtime/v1/desktop/*`) are not there |
| Good for | the owner's daily work, no exposed web surface | any device, demos, no install |

## How the desktop app connects

1. SSH as `vibechat-tunnel` with the app's ed25519 key. That key may only forward `127.0.0.1:18120` and
   `127.0.0.1:18121`. The server's host key is pinned on first use (TOFU); a different key afterwards is
   `host_key_changed`.
2. `GET /runtime/v1/host/hello` through the tunnel. This checks the protocol: the app accepts servers down to the
   pinned seam's `minClientProtocol` and shows an update screen otherwise.
3. `POST /runtime/v1/auth/ticket` with `Authorization: Bearer <host token>`, sent from the app's Go side. The token
   never enters the webview.
4. A local reverse proxy on `http://127.0.0.1:<L>` (the same port across restarts, so local storage survives). The
   window opens `/v1/auth/session?ticket=…`, which sets an `HttpOnly`, `SameSite=Strict` session cookie.

## How the web Studio connects

Run the server with the browser flags (all off by default):

```sh
vibechat-server serve --allowed-host studio.example.com --browser-login \
  --preview-public-suffix preview.example-preview.net
```

- `--allowed-host` accepts that domain besides loopback (comma-separated list). The server still listens on loopback
  only; your TLS proxy forwards to it.
- `--browser-login` adds `/auth/login`. The form takes the host token (`vibechat-server token new`) and sets the same
  session cookie, with `Secure` when the request came over HTTPS. Cross-site posts are refused.
- `--preview-public-suffix` also serves previews at `https://<projectId>.<suffix>/`. The edge asks
  `/.well-known/vibechat/preview-tls-ask` before it orders a certificate. Put the suffix on a separate registrable
  domain from the Studio's ([preview domain](../operations/preview-domain.md)).

Things to know about the web profile:

- Anyone who has the host token can sign in. Treat it like a password, and make a new one with `token new` if it leaks
  (the old one stops working).
- The login limit is **5 attempts a minute for the whole server**, not per client. That stops guessing, but repeated
  bad attempts also lock the owner out for that minute.
- Sessions live in memory: they last 12 hours without use and end when the server restarts.
- A preview origin is a sibling of the Studio origin (or, on a separate preview domain, another site), so on this
  profile the API refuses requests that a site's origin sends.

## Which to use

- **Desktop** when you are the owner working from your own machine: nothing faces the internet except SSH, and the
  wizard sets the server up for you.
- **Web** when you need Studio on any device or want to show it without an install. Put it behind TLS and keep the token
  safe.
- Both can point at the same server. Sessions are separate; projects and chats are shared.
