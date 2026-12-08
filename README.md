# BuildY

BuildY is an AI website builder that runs on your own server. You describe a change in chat and a coding agent edits
the site's code in a sandbox, and the result appears in a live preview. Every chat works on its own git branch.
Projects, agents, keys and previews all stay on one Debian 13 server that you control. You open it through the
desktop app (a thin window over SSH) or a login-gated web Studio in the browser.

This repository holds the desktop app, `vibechat-server` (the host that runs projects, agents and previews) and
the release tooling. The interface itself, BuildY Studio, comes in as a submodule from
[buildytech/studio](https://github.com/buildytech/studio).

> Status: preview releases (0.2.x). Server OS: **Debian 13 "trixie", x86_64** only.

## Features

- **Chat with a coding agent** that edits the project in a sandbox: the Cursor SDK by default, or Pi with providers
  you choose (for example Cloud.ru or OpenRouter) on servers where Cursor is not an option.
- **Live preview** of every project behind a gateway: Vite (Svelte, React), Go (templ, Laravel-style Go starter) and
  Rust (Cargo) sites, rebuilt on change, with build status and `build.log`.
- **Import a ZIP** of an existing site (Svelte, React, Go templ, Go, Rust), checked before anything runs.
- **Managed mode**: move a starter-based site from SQLite to its own PostgreSQL database. It then gets a content API,
  an MCP endpoint, API tokens, a content editor in Studio, a site graph, dumps and restore.
- **One server, two front doors**: the desktop app for Linux, Windows and macOS, and the same Studio in a browser
  (the `private-browser` profile).
- **Safe by default**: every request needs the host token, keys stay on the server, the agent's network is closed
  unless the project opens it, and the server updates from GitHub releases checked against `SHA256SUMS`.

## Quick start

1. **Get a server**: a Debian 13 x86_64 VPS with at least 2 GiB RAM and 18 GiB free disk (3 GiB RAM or more if you
   build large Go sites, see [Troubleshooting](docs/operations/troubleshooting.md#go-build-killed-out-of-memory);
   4 GiB RAM or swap and 5 GiB more free disk for Rust sites, see the [server guide](docs/getting-started/server.md#requirements)).
2. **Install the desktop app** from the
   [latest release](https://github.com/buildytech/vibechat-desktop/releases/latest):
   [desktop guide](docs/getting-started/desktop.md).
3. **Set up the server**: on the start screen choose **Set up a new server**, enter the VPS address and the root
   password once, and the wizard installs everything. You can also install the `.deb` by hand:
   [server guide](docs/getting-started/server.md).
4. **Add a key**: Studio → Settings → the Cursor key (or a Pi contour with provider keys):
   [contours](docs/concepts/contours.md).
5. **Create a project** from a template or import a ZIP, then open the preview:
   [first project](docs/getting-started/first-project.md).

## Documentation

Start at the [documentation index](docs/README.md).

| Topic | Where |
| --- | --- |
| Install and first steps | [docs/getting-started](docs/getting-started/) |
| How it fits together | [Architecture](docs/concepts/architecture.md), [desktop and web](docs/concepts/desktop-and-web.md), [runners and adapters](docs/concepts/runners-and-adapters.md) |
| Agents and providers | [Contours: Cursor and Pi](docs/concepts/contours.md), [keys and the sandbox](docs/concepts/security-and-keys.md) |
| Sites with a database | [Managed mode, PostgreSQL and MCP](docs/concepts/managed-mode.md) |
| Editions and licenses | [Editions and licenses](docs/concepts/editions-and-licenses.md), [issuing a license](docs/operations/licenses.md) |
| Reference | [server CLI](docs/reference/server-cli.md), [contour.json](docs/reference/contour-json.md), [edition.json](docs/reference/edition-json.md), [environment variables](docs/reference/env.md) |
| Running a server | [updates](docs/operations/updates.md), [backups](docs/operations/backups.md), [diagnostics](docs/operations/diagnostics.md), [troubleshooting](docs/operations/troubleshooting.md) |
| Design decisions | [ADR index](docs/adr/README.md) |
| Changes | [CHANGELOG](CHANGELOG.md) |

## Repository layout

| Path | What |
| --- | --- |
| `desktop/` | the desktop app (`desktop/cmd/vibechat`, Wails 3): start screen, SSH connection, setup wizard |
| `server/` | `vibechat-server` (`server/cmd/vibechat-server`) and everything that runs projects, agents and previews |
| `protocol/` | what both sides share: the pinned host seam contract and the token / ticket / session auth |
| `internal/` | small shared packages: app identity, log file, private files, toolchain pins |
| `third_party/studio` | submodule [buildytech/studio](https://github.com/buildytech/studio): the Studio and the host seam contract |
| `server/third_party/templates` | submodule [buildytech/templates](https://github.com/buildytech/templates): project templates |
| `build/`, `scripts/` | packaging assets, build, package and CI scripts |

Building from source, tests and the release process are covered in [CONTRIBUTING.md](CONTRIBUTING.md). To report a
vulnerability, see [SECURITY.md](SECURITY.md).

## License

Apache-2.0, see [LICENSE](LICENSE). The commercial Regular and Extended licenses cover rights, support, updates and
the content channel; they hide no code ([editions and licenses](docs/concepts/editions-and-licenses.md)).
