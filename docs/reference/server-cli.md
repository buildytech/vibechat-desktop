# vibechat-server command line

Source: `server/cmd/vibechat-server/main.go`. On a packaged server, run the commands that touch the data folder as the
service user: `sudo -u vibechat vibechat-server …`. Commands that install software (`update`, `ensure-go`,
`ensure-rust`) run as root.

| Command | What it does |
| --- | --- |
| `serve [flags]` | runs the API, the Studio and the preview gateway (the systemd service runs this) |
| `version` | prints the version |
| `token new` | makes a new host token, prints it once, stores only its SHA-256 hash (`<data>/auth/token.sha256`); the old token stops working |
| `set-key` (or `--set-key`) | reads the Cursor API key from stdin, checks its format, stores it in `<data>/secrets/cursor-key` (0600) |
| `forget-key` (or `--forget-key`) | removes the stored Cursor key |
| `--check-key` (or `check-key`) | checks the stored Cursor key against Cursor through the real bridge, and says when it is the wrong type of key |
| `set-postgres-admin` | reads a PostgreSQL admin URL from stdin, tests it, stores it in `<data>/secrets/postgres-admin-url` (0600); enables [managed mode](../concepts/managed-mode.md) |
| `credentials list` | lists the Pi provider keys the server would load and where each comes from (names only) |
| `credentials import <envfile>` | as root: moves the `VIBECHAT_*_KEY` lines of an old EnvironmentFile into `/etc/vibechat/credentials/` (one 0600 file per key, owned by `vibechat`) ([hardening](../operations/hardening.md)) |
| `doctor` | checks the install, one line per check ([diagnostics](../operations/diagnostics.md)) |
| `edition check <edition.json>` | validates an edition for this server, fail-closed |
| `edition apply [--keys-stdin] [--pi-from DIR] [--no-pi] [--pi-root DIR] <edition.json>` | as root, idempotent: installs Pi when the edition runs it, writes the `contour.json` it implies and `<data>/edition.json`, stores the keys read from stdin (0600), names the keys still missing ([edition.json](edition-json.md)) |
| `ensure-pi [--root DIR] [--from DIR]` | installs the pinned Node (sha256) and Pi (sha512) into `/opt/vibechat/node` and `/opt/vibechat/pi`; `--from` takes the tarballs from a folder instead of downloading |
| `egress-domains` | prints the provider hosts of the contour (`host:port` when not 443), for the container's egress allowlist |
| `update [--check]` | installs the newest official release if it is newer (`--check`: only report) ([updates](../operations/updates.md)) |
| `ensure-go [--root DIR]` | installs the pinned Go toolchain (default `/opt/vibechat/go`) |
| `ensure-rust [--root DIR]` | installs the pinned Rust toolchain (default `/opt/vibechat/rust`) |
| `go-dev --port N` | the `go-templ` runner: build, run and rebuild a Go project in the current folder (started by the server) |
| `cargo-dev --port N` | the `cargo` runner for a Rust project (started by the server) |
| `--bridge-smoke` | starts the Cursor bridge once and checks that it answers (used by tests and packaging) |
| `--hook <event>` | the Cursor SDK permission hook (called by the SDK, not by people) |
| `--proxy-relay <unix> <listen>` | the TCP-to-Unix relay inside the Pi tool shell for the `allowlist` network mode (internal) |
| `help` | short usage |

## serve flags

| Flag | Environment | Default | Meaning |
| --- | --- | --- | --- |
| `--listen` | `VIBECHAT_LISTEN` | `127.0.0.1:18120` | API and Studio address (loopback only) |
| `--preview-listen` | `VIBECHAT_PREVIEW_LISTEN` | `127.0.0.1:18121` | preview gateway address (loopback only) |
| `--allowed-host` | `VIBECHAT_ALLOWED_HOSTS` | empty | private-browser: comma-separated domains served by your TLS reverse proxy |
| `--preview-public-suffix` | `VIBECHAT_PREVIEW_PUBLIC_SUFFIX` | empty | private-browser: previews also answer `https://<id>.<suffix>/` ([ADR 0018](../adr/0018-public-preview-gateway.md)) |
| `--sites-target` | `VIBECHAT_SITES_TARGET` | empty | private-browser: custom domains of published sites CNAME to this name, whose A record is the server ([ADR 0020](../adr/0020-custom-domains.md)); needs `--preview-public-suffix` |
| `--sites-addresses` | `VIBECHAT_SITES_ADDRESSES` | empty | private-browser: the server's public IPv4 address(es) for apex domains (default: the A records of `--sites-target`) |
| `--browser-login` | `VIBECHAT_BROWSER_LOGIN=1` | off | private-browser: sign in with the host token in a browser form (`/auth/login`) |
| `--trusted-proxies` | `VIBECHAT_TRUSTED_PROXIES` | empty | private-browser: addresses or CIDR prefixes of the TLS edge whose `X-Forwarded-For` names the client for the sign-in limit |

See [desktop and web](../concepts/desktop-and-web.md) for how these combine.
