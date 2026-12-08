# Security: keys, tokens and what the agent can see

This page lists where every secret lives, who can read it, and what is **not** protected. Each statement was checked
against the code (paths in parentheses). `<data>` is the server's data folder, `/var/lib/vibechat` on a packaged
server. The service runs as its own system user.

## Where secrets are stored

| Secret | Where | Protection at rest |
| --- | --- | --- |
| Cursor API key | `<data>/secrets/cursor-key` (`internal/secrets`) | file mode 0600 in a 0700 folder; a file readable by others is refused. **Not encrypted.** |
| Provider keys of the Pi contour (`VIBECHAT_<NAME>_KEY`, for example `VIBECHAT_YANDEX_API_KEY`) | one file per key in `/etc/vibechat/credentials/` (or systemd's `$CREDENTIALS_DIRECTORY`), read once at start into the server's memory (`internal/credentials`); never in the process environment | file mode 0600 (a looser file is refused), folder `root:vibechat` 0750, hidden from the tool jails. **Not encrypted.** A key still given through the environment is moved into memory and removed from the environment at start |
| PostgreSQL admin URL (managed mode) | `<data>/secrets/postgres-admin-url` | 0600, not encrypted. `VIBECHAT_POSTGRES_ADMIN_URL` given to `serve` is moved there and removed from the environment |
| One project's database URL | `<data>/secrets/managed/<id>.url` | 0600, not encrypted; passed only to that project's preview and site commands |
| Host token | `<data>/auth/token.sha256` on the server (a SHA-256 hash only); the OS keychain on the desktop | hash on the server |
| The app's SSH key, the admin key vault identity | OS keychain of the desktop (see [desktop](../getting-started/desktop.md)) | the keychain's own |
| Site API / MCP tokens (`bty_…`, managed mode) | inside the site's own database, as SHA-256 hashes | the plain token is shown once in Studio and never stored by the host |
| Web sessions | server memory | lost on restart |
| Two-factor secret (optional, browser sign-in) | `<data>/auth/totp.json` | 0600, not encrypted (the server has to compute the codes); the recovery codes in it are SHA-256 hashes, each usable once |

The desktop app itself holds no Cursor or provider key: agents run on the server.

## The key commands

| Command | Does |
| --- | --- |
| `vibechat-server set-key` | reads the Cursor key from **stdin** (never argv), checks its format, stores it (0600) |
| `vibechat-server forget-key` | deletes the stored Cursor key |
| `vibechat-server --check-key` | asks Cursor whether the stored key works, through the real bridge; says when the key is of the wrong type (for example a Grok API key) |
| `vibechat-server set-postgres-admin` | reads the cluster admin URL from stdin, tests it, stores it (0600) |
| `vibechat-server token new` | makes a new host token, prints it once, stores its hash; the old token stops working |
| `vibechat-server credentials import <envfile>` / `credentials list` | moves `VIBECHAT_*_KEY` lines of an old EnvironmentFile into credential files / lists the loaded names and where they came from (never values) |

Studio Settings → Models and keys does the same as `set-key` / `forget-key` over the API.

## What leaves the server

- **The browser sends the Cursor key once and never receives it back.** Saving it in Settings sends it to the
  server over the tunnel or your HTTPS proxy (`PUT /runtime/v1/me/credentials/…`); the Studio keeps no copy. Pi
  provider keys cannot be entered in the Studio at all. The API returns only a mask (the last four characters) and
  a status such as `no_key` or `provider_key_missing`. Keys are never logged and never put in argv or URLs (`internal/secrets`).
- **Cursor contour:** the key goes to the `cursor-sdk-bridge` child process inside each create/resume request
  (`apiKey`), and from there to the Cursor API. It is not in the bridge's environment, so the agent's shell (which the
  SDK starts with the bridge's environment) and the SDK's local store do not get it. The bridge's environment also
  drops every inherited `CURSOR_*`, `__CURSOR_*` and `VIBECHAT_*_KEY` name. Up to 0.2.36 the key was in that environment:
  see [hardening](../operations/hardening.md#after-a-key-may-have-leaked).
- **Pi contour:** the provider gateway (`internal/providergw`) adds the provider key to each upstream request. The
  Pi agent talks to the gateway over a Unix socket created for each run and never sees a key.

## What the agent can see

- **Pi** runs in a bubblewrap jail with a clean environment (an allowlist of names), the data folder hidden, and no
  network of its own unless the project's network mode is `open`. Its shell is a nested jail that also hides the gateway socket.
- **Cursor**: the agent's shell runs in the SDK's sandbox helper with its bubblewrap backend
  (`CURSOR_SANDBOX_LINUX_BACKEND=bubblewrap`, set by the server): its own PID namespace and a fresh `/proc`, so other
  processes (the server, the bridge) are not visible. The host writes the policy with a read boundary on the workspace
  (no `/proc` read path), so `<data>/secrets` and other projects are not readable. A permission hook refuses file
  reads, writes and shells outside the project, and writes under `.cursor/`. `vibechat-server doctor` runs a real
  shell in that sandbox and fails when it shares the host's PID namespace or finds a key in its environment; the live
  test `TestLiveAgentShellHasNoKey` checks the same through a real agent run.
- **Project tools** (`bun install`, the Vite dev server, Go and Cargo builds), which run code the agent can write, run
  in a separate bubblewrap jail: clean environment, data folder replaced by an empty tmpfs, private `/tmp`, own PID
  namespace (`internal/isolate`). The packaged service sets `VIBECHAT_TOOLS_ISOLATION=require`, so without bubblewrap
  they do not run at all. `vibechat-server doctor` probes this jail (secrets folder, the server's `/proc`, a key in the
  environment).

## Browser sign-in (private-browser profile)

- The form takes the host token; with two-factor sign-in on (Studio → Settings → Security) also a TOTP code or a
  one-time recovery code. The secret and the recovery codes are shown once.
- Attempts are limited to 5 a minute per client address and 300 a minute for the server. The client address comes from
  `X-Forwarded-For` only when the peer is listed in `VIBECHAT_TRUSTED_PROXIES` (the edge).
- Session cookie: `HttpOnly`, `SameSite=Strict`, `Secure` when the request came over HTTPS (directly or through the
  edge). **Sign out** ends this session on the server; **Sign out everywhere** ends every session.
- Without a session, `GET /runtime/v1/host/hello` on the owner's domain (the edge's `/healthz`) answers only
  `{"ok":true,"status":"ok"}`; through the desktop app's tunnel it stays the full hello the app needs.
- The Studio is served with a Content-Security-Policy: scripts only from the bundle (plus the hash of the inline theme
  snippet), API calls only to its own origin, frames only to the preview origins, no plugins, no `<base>`, not
  framable by other sites. Styles allow `'unsafe-inline'` (style attributes, user skins); images may come from `https:`.

## Network modes

Per project (`closed` by default, `allowlist` of at most 64 hosts, `open`); see
[modes and editions](editions-and-licenses.md#network-modes). On top of that, a container created by the wizard has
an egress allowlist (`vibechat-server egress-domains` prints the provider hosts to add).

## Site and MCP tokens

Tokens are issued per managed project in Project settings → Managed mode → Connect agent, with scopes
(`entries:read|write`, `terms:read|write`, `comments:read|write`, `menus:read|write`, `settings:read|write`,
`media:write`, `graph:read`, `revisions:read`, `tokens:write`) and an expiry (90 days by default, at most 365). The
Studio's own token for the content editor (named "BuildY Studio editor") lives 90 days, is reissued when the site
refuses it, and a reissue revokes the older ones. On a
public preview name, `/mcp` and `/api/v1` go to the site without the preview's grant or cookie: the site checks its own
tokens. Everything else on a preview name needs the one-time grant or the preview's own cookie. Give an agent the
narrowest scopes it needs and keep the token in an environment variable of the client.

## Known weak spots

Stated plainly so you can decide what to add around them:

1. **No encryption at rest.** The Cursor key, the database URLs and the two-factor secret are plain text in 0600 files;
   provider keys in 0600 credential files. Anyone with root on the container, or a copy of a snapshot or backup, can
   read them. Encrypt your backups. Why it is not encrypted: [hardening](../operations/hardening.md#not-done-on-purpose-encryption-at-rest).
2. **The Cursor key is in the bridge's memory and on its loopback channel.** It is no longer in any environment, but
   the bridge process (same user as the server) holds it while it runs. Keys stored by bridges before 0.2.37 stay in
   `agent-home/.cursor/projects/*/sdk-agent-store` until you delete that folder.
3. **The sign-in limit is per address, with a server-wide ceiling.** Attempts from many addresses can still use up the
   30-a-minute ceiling and keep the owner out for that minute. Two-factor sign-in is optional, not on by default.
   Sessions are in memory, so a restart signs everyone out.
4. **Previews under the Studio's own domain are same-site with it.** The Fetch Metadata guard refuses their requests;
   a preview suffix on a separate registrable domain removes the case (the server logs a line at start when they share a site) ([preview domain](../operations/preview-domain.md)).
5. **Releases are checked, not signed.** `vibechat-server update` and the installers verify `SHA256SUMS` from the same
   GitHub release; there is no separate signature.
6. **The license is not enforced by `vibechat-server`.** See [what happens without a license](editions-and-licenses.md#what-happens-without-a-license).
7. **Without bubblewrap on a development machine** (macOS, Windows, or Linux without `VIBECHAT_TOOLS_ISOLATION=require`)
   project tools run with a clean environment only.
8. **ptrace on the host** is a host setting: set `kernel.yama.ptrace_scope=2` ([hardening](../operations/hardening.md#host-ptrace)).

Report a vulnerability: [SECURITY.md](../../SECURITY.md).
