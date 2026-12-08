# Architecture

BuildY has three parts:

- **Studio** ([buildytech/studio](https://github.com/buildytech/studio)) is the interface: chat, editor, preview,
  settings. It is a static SolidJS app and talks to a host only through the **host seam**, the HTTP routes under
  `/runtime/v1` that are described in the pinned `packages/agent-contract/host-seam.json`.
- **`vibechat-server`** (`server/`) is the host. It serves the built Studio, answers the seam, stores projects and
  chats, runs the coding agents in sandboxes, builds and serves the previews, and in managed mode talks to PostgreSQL.
- **Front doors**: the **desktop app** (`desktop/`, Wails 3) connects to the server over SSH and shows the server's
  Studio in its window. A **browser** can open the same Studio over HTTPS when the server runs the `private-browser`
  profile. See [desktop and web](desktop-and-web.md).

```mermaid
flowchart LR
  subgraph pc["User's computer"]
    app["Desktop app (Wails 3)"]
    browser["Browser (private-browser profile)"]
  end
  subgraph srv["Debian 13 server, Incus container vibechat-owner"]
    seam["vibechat-server: host seam /runtime/v1 and Studio (127.0.0.1:18120)"]
    gw["Preview gateway (127.0.0.1:18121)"]
    store["Projects, chats, worktrees (/var/lib/vibechat)"]
    secrets["Secrets folder (0600 files)"]
    cursor["Cursor agent: cursor-sdk-bridge and SDK sandbox"]
    pi["Pi agent: bubblewrap jail"]
    pgw["Provider gateway"]
    runners["Runners: vite-bun, go-dev, cargo-dev (tools jail)"]
  end
  pg["PostgreSQL cluster (managed mode)"]
  providers["Model providers (Cloud.ru, OpenRouter, ...)"]
  cursorapi["Cursor API"]
  app -->|"SSH tunnel, host token"| seam
  app -->|"SSH tunnel"| gw
  browser -->|"HTTPS via TLS proxy, login form"| seam
  browser -->|"HTTPS preview suffix"| gw
  seam --> store
  seam --> secrets
  seam --> cursor
  seam --> pi
  seam --> runners
  gw --> runners
  pi -->|"Unix socket per run"| pgw
  pgw --> providers
  cursor --> cursorapi
  runners -->|"managed sites only"| pg
```

## Request flow

1. The Studio calls `fetch("/runtime/v1/...")` on the server's origin. Every route except `GET /runtime/v1/host/hello`
   needs the host token (`Authorization: Bearer`) or the session cookie that a one-time ticket bought.
2. The host (`server/internal/host`) serves the seam route. A route that this build does not serve answers 501.
3. A chat message starts a run in the chat's **adapter**: Cursor SDK or Pi ([contours](contours.md)). The adapter
   streams Agent Contract v1 events back over SSE (`/agent/sessions/:sid/events`).
4. The run works in the chat's git worktree. When it ends, the host commits the run and merges it into `main`.
5. The preview **runner** of the project's template rebuilds from `main`. The gateway serves it to the Studio frame
   ([runners and adapters](runners-and-adapters.md)).

## Isolation layers

| Layer | What it isolates |
| --- | --- |
| Incus container | the whole server from the host, with CPU, memory and disk limits and an outbound allowlist |
| `vibechat` system user | the service never runs as root; updates run through a root systemd unit that the service only triggers |
| Tools jail (bubblewrap) | `bun install`, dev servers and builds: no data folder, an allowlisted environment, no secrets |
| Cursor SDK sandbox (Landlock and bubblewrap) | the Cursor agent's file tools and shell: workspace only, network per project mode |
| Pi jail (bubblewrap) | the Pi agent: no keys, the provider gateway through a per-run Unix socket, network per project mode |
| Preview gateway | previews are never reached directly: grants, cookies, Host checks |

Details: [keys and the sandbox](security-and-keys.md).

## Code map

| Package | Role |
| --- | --- |
| `server/cmd/vibechat-server` | the binary and its subcommands ([server CLI](../reference/server-cli.md)) |
| `server/internal/host` | the seam handlers: projects, chats, import, preview, managed mode, diagnostics |
| `server/internal/codingagent/{cursor,pi}` | the two agent adapters |
| `server/internal/bridge`, `sandbox` | the Cursor bridge process, its private home, hooks and sandbox policy |
| `server/internal/isolate`, `netpolicy`, `egressproxy` | jails, network modes, the allowlist proxy |
| `server/internal/providergw`, `contour` | the provider gateway and `contour.json` |
| `server/internal/godev`, `cargodev`, `preview`, `buildstate` | runners, the preview gateway, build state |
| `server/internal/managed` | PostgreSQL provisioning, copy, dumps |
| `desktop/internal/remote`, `provision` | the SSH connection and the setup wizard |
| `protocol/auth` | token, ticket and session auth shared by both sides |

The desktop binary links none of `server/`; `scripts/check-desktop.sh` checks this in CI.
