# Security: keys, tokens and what the agent can see

This page lists where every secret lives, who can read it, and what is **not** protected. Each statement was checked
against the code (paths in parentheses). `<data>` is the server's data folder, `/var/lib/vibechat` on a packaged
server. The service runs as its own system user.

## Where secrets are stored

| Secret | Where | Protection at rest |
| --- | --- | --- |
| Cursor API key | `<data>/secrets/cursor-key` (`internal/secrets`) | file mode 0600 in a 0700 folder; a file readable by others is refused. **Not encrypted.** |
| Provider keys of the Pi contour (`VIBECHAT_<NAME>_KEY`, for example `VIBECHAT_YANDEX_API_KEY`) | the server process environment only, typically from a root-owned 0600 `EnvironmentFile` of a systemd drop-in that you create | whatever that file has; never written by the server |
| PostgreSQL admin URL (managed mode) | `<data>/secrets/postgres-admin-url` | 0600, not encrypted. `VIBECHAT_POSTGRES_ADMIN_URL` given to `serve` is moved there and removed from the environment |
| One project's database URL | `<data>/secrets/managed/<id>.url` | 0600, not encrypted; passed only to that project's preview and site commands |
| Host token | `<data>/auth/token.sha256` on the server (a SHA-256 hash only); the OS keychain on the desktop | hash on the server |
| The app's SSH key, the admin key vault identity | OS keychain of the desktop (see [desktop](../getting-started/desktop.md)) | the keychain's own |
| Site API / MCP tokens (`bty_…`, managed mode) | inside the site's own database, as SHA-256 hashes | the plain token is shown once in Studio and never stored by the host |
| Web sessions | server memory | lost on restart |

The desktop app itself holds no Cursor or provider key: agents run on the server.

## The key commands

| Command | Does |
| --- | --- |
| `vibechat-server set-key` | reads the Cursor key from **stdin** (never argv), checks its format, stores it (0600) |
| `vibechat-server forget-key` | deletes the stored Cursor key |
| `vibechat-server --check-key` | asks Cursor whether the stored key works, through the real bridge; says when the key is of the wrong type (for example a Grok API key) |
| `vibechat-server set-postgres-admin` | reads the cluster admin URL from stdin, tests it, stores it (0600) |
| `vibechat-server token new` | makes a new host token, prints it once, stores its hash; the old token stops working |

Studio Settings → Models and keys does the same as `set-key` / `forget-key` over the API.

## What leaves the server

- **The browser sends the Cursor key once and never receives it back.** Saving it in Settings sends it to the
  server over the tunnel or your HTTPS proxy (`PUT /runtime/v1/me/credentials/…`); the Studio keeps no copy. Pi
  provider keys cannot be entered in the Studio at all. The API returns only a mask (the last four characters) and
  a status such as `no_key` or `provider_key_missing`. Keys are never logged and never put in argv or URLs (`internal/secrets`).
- **Cursor contour:** the key goes to the `cursor-sdk-bridge` child process in its environment (`CURSOR_API_KEY`),
  and from there to the Cursor API.
- **Pi contour:** the provider gateway (`internal/providergw`) adds the provider key to each upstream request. The
  Pi agent talks to the gateway over a Unix socket created for each run and never sees a key.

## What the agent can see

- **Pi** runs in a bubblewrap jail with a clean environment (an allowlist of names), the data folder hidden, and no
  network of its own unless the project's network mode is `open`. Its shell is a nested jail that also hides the gateway socket.
- **Cursor**: the agent's shell runs in the SDK's sandbox helper (Landlock and bubblewrap). The host writes the policy
  with a read boundary on the workspace, so `<data>/secrets`, other projects and other processes' `/proc` entries are
  not readable. A permission hook refuses file reads, writes and shells outside the project, and writes under `.cursor/`.
- **Project tools** (`bun install`, the Vite dev server, Go and Cargo builds), which run code the agent can write, run
  in a separate bubblewrap jail: clean environment, data folder replaced by an empty tmpfs, private `/tmp`, own PID
  namespace (`internal/isolate`). The packaged service sets `VIBECHAT_TOOLS_ISOLATION=require`, so without bubblewrap
  they do not run at all. `vibechat-server doctor` probes this jail (secrets folder, the server's `/proc`, a key in the
  environment).

## Network modes

Per project (`closed` by default, `allowlist` of at most 64 hosts, `open`); see
[modes and editions](editions-and-licenses.md#network-modes). On top of that, a container created by the wizard has
an egress allowlist (`vibechat-server egress-domains` prints the provider hosts to add).

## Site and MCP tokens

Tokens are issued per managed project in Project settings → Managed mode → Connect agent, with scopes
(`entries:read|write`, `terms:read|write`, `comments:read|write`, `menus:read|write`, `settings:read|write`,
`media:write`, `graph:read`, `revisions:read`, `tokens:write`) and an expiry (90 days by default, at most 365). On a
public preview name, `/mcp` and `/api/v1` go to the site without the preview's grant or cookie: the site checks its own
tokens. Everything else on a preview name needs the one-time grant or the preview's own cookie. Give an agent the
narrowest scopes it needs and keep the token in an environment variable of the client.

## Known weak spots

Stated plainly so you can decide what to add around them:

1. **No encryption at rest.** The Cursor key and the database URLs are plain text in 0600 files. Anyone with root on
   the container, or a copy of a snapshot or backup of `<data>`, can read them. Encrypt your backups.
2. **Provider keys reach the Cursor bridge.** The bridge inherits the server's environment except `CURSOR_*`, `HOME`
   and similar names (`internal/bridge/process.go`). On a server with both runtimes, the `VIBECHAT_*_KEY` provider
   keys are in the bridge's environment too. Keep provider keys off a server that does not run Pi.
3. **The Cursor agent's shell environment is decided by the Cursor SDK.** The sandbox blocks reading other processes'
   `/proc`, but whether the SDK passes its own environment (with `CURSOR_API_KEY`) to the agent's shell is not
   controlled or tested by this repository. `doctor` probes the tools jail, not the agent's shell.
4. **Web login limit is global.** 5 attempts a minute for the whole server, not per client: an attacker can keep the
   owner out. Sessions are in memory, so a restart signs everyone out.
5. **Releases are checked, not signed.** `vibechat-server update` and the installers verify `SHA256SUMS` from the same
   GitHub release; there is no separate signature.
6. **The license is not enforced by `vibechat-server`.** See [what happens without a license](editions-and-licenses.md#what-happens-without-a-license).
7. **Without bubblewrap on a development machine** (macOS, Windows, or Linux without `VIBECHAT_TOOLS_ISOLATION=require`)
   project tools run with a clean environment only.

Report a vulnerability: [SECURITY.md](../../SECURITY.md).
