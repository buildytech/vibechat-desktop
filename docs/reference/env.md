# Environment variables

Every name the code reads, by name only. Values are never shown here. Keys belong in credential files
(`/etc/vibechat/credentials/<NAME>`, see [hardening](../operations/hardening.md)), never in a repository or on a
command line.

## Server: paths and listeners

| Name | Default | Meaning |
| --- | --- | --- |
| `VIBECHAT_DATA_DIR` | `/var/lib/vibechat` (set in the service unit) | data folder: secrets, auth, state, projects |
| `VIBECHAT_PROJECTS_DIR` | `<data>/projects` | projects folder |
| `VIBECHAT_LISTEN` | `127.0.0.1:18120` | `serve --listen` |
| `VIBECHAT_PREVIEW_LISTEN` | `127.0.0.1:18121` | `serve --preview-listen` |
| `VIBECHAT_ALLOWED_HOSTS` | empty | `serve --allowed-host` |
| `VIBECHAT_PREVIEW_PUBLIC_SUFFIX` | empty | `serve --preview-public-suffix` |
| `VIBECHAT_SITES_TARGET` | empty | `serve --sites-target`: the CNAME target of custom domains ([ADR 0020](../adr/0020-custom-domains.md)) |
| `VIBECHAT_SITES_ADDRESSES` | empty | `serve --sites-addresses`: the server's public IPv4 address(es) for apex domains (default: the target's A records) |
| `VIBECHAT_BROWSER_LOGIN` | off | `1` = `serve --browser-login` |
| `VIBECHAT_TRUSTED_PROXIES` | empty | `serve --trusted-proxies`: comma-separated addresses or CIDR prefixes of the TLS edge; only from them is `X-Forwarded-For` used for the sign-in limit (`127.0.0.1` behind a local forwarder) |
| `VIBECHAT_TOOLS_ISOLATION` | empty (`require` in the service unit) | `require`: never run project tools without bubblewrap |

## Server: agents and providers

| Name | Meaning |
| --- | --- |
| `VIBECHAT_CONTOUR_FILE` | path of `contour.json` (default `<data>/contour.json`) |
| `VIBECHAT_PI_NODE` | Node binary for Pi (else `node` on `PATH`) |
| `VIBECHAT_PI_DIR` | folder of the installed Pi |
| `VIBECHAT_YANDEX_API_KEY` | key of the Yandex preset (secret; a credential file of that name) |
| `VIBECHAT_GIGACHAT_AUTH_KEY` | authorization key of the GigaChat preset (secret; a credential file of that name) |
| `VIBECHAT_GITVAULT_KEY` | 64 hex characters: the key that seals the git account tokens (secret; a credential file of that name; without it `<data>/git/vault.key`, [ADR 0021](../adr/0021-git-accounts.md)) |
| `VIBECHAT_<NAME>_KEY` | key of an OpenAI-compatible provider, as named by its `keyEnv` (secret), for example `VIBECHAT_CLOUDRU_KEY`, `VIBECHAT_OPENROUTER_KEY`. Read from `$CREDENTIALS_DIRECTORY/<NAME>` or `/etc/vibechat/credentials/<NAME>`; an environment variable of the name still works but is moved into memory, removed from the environment and logged |
| `CREDENTIALS_DIRECTORY` | set by systemd with `LoadCredential=`; read before `/etc/vibechat/credentials` (cleared inside Incus/LXC containers) |
| `VIBECHAT_BRIDGE_DIR` | where to look first for the Cursor bridge (`manifest.json`); else next to the executable |

The Cursor key is **not** read from the environment: it comes only from `set-key` or Settings.

## Server: managed mode and builds

| Name | Meaning |
| --- | --- |
| `VIBECHAT_POSTGRES_ADMIN_URL` | PostgreSQL admin URL given to `serve` (secret); stored in `<data>/secrets/postgres-admin-url` and removed from the environment. Prefer `set-postgres-admin` |
| `VIBECHAT_CARGO_FEATURES` | Cargo features the `cargo` runner adds (set by the host for managed Rust projects) |
| `VIBECHAT_GO_CACHE` | shared Go module and build cache (default `~/.cache/vibechat-go` of the service user) |
| `VIBECHAT_RUST_CACHE` | Rust toolchain and shared Cargo home (default under the service user's cache) |
| `VIBECHAT_TOOLS_CACHE` | cache of the agent tools (default `~/.cache/vibechat-tools`) |

## Internal (set by the server for its children)

`VIBECHAT_GW_SOCK`, `VIBECHAT_GW_PORT` (the Pi provider gateway inside the jail), and
`CURSOR_SANDBOX_LINUX_BACKEND=bubblewrap` (the Cursor bridge and its sandbox preflight: the agent shell's own PID
namespace). Do not set them. The bridge's environment never carries `CURSOR_API_KEY`, other inherited `CURSOR_*` /
`__CURSOR_*` names, or `VIBECHAT_*_KEY`.

## Desktop app

| Name | Meaning |
| --- | --- |
| `VIBECHAT_DATA_DIR` | overrides the app's data folder (`<UserConfigDir>/tw.buildy.vibechat`) |
| `VIBECHAT_PREVIEW_PORTS` | `1` / `0` forces one local port per preview on or off (on by default on macOS) |

## Build, packaging and tests

| Name | Meaning |
| --- | --- |
| `VIBECHAT_VERSION` | version stamped by the packaging scripts |
| `VIBECHAT_HOOK_EXE` | the hook executable for live Cursor tests |
| `VIBECHAT_TEST_POSTGRES_ADMIN_URL` | PostgreSQL for the managed-mode tests (secret) |
| `VIBECHAT_LIVE*`, `VIBECHAT_E2E_*` | live and end-to-end tests (see the test files and `scripts/ci-provision-e2e.sh`) |
