# Modes, editions and licenses

This page explains, in plain terms, the switches that shape a VibeChat install. The file formats are in
[edition.json](../reference/edition-json.md) and [contour.json](../reference/contour-json.md).

## The words

| Term | What it means | Where it is set |
| --- | --- | --- |
| **Edition** | A packaged configuration: profile, contour, providers, templates, branding, legal pages, license tier. | `edition.json` ([configurator](https://buildytech.github.io/configurator/)) |
| **Profile** | How the product is delivered: `private-server` (desktop app plus your server), `private-browser` (the same server, used from a browser at your domain), `saas-ru` / `saas-eu` (many tenants, run by the control plane). | `edition.json` `profile` |
| **Contour** | Which coding agent and model providers the server uses: Cursor or Pi. | `contour.json`, written by `edition apply` or by hand ([contours](contours.md)) |
| **License tier** | `regular` or `extended`: what you bought. | the signed `license.json` and `edition.json` `license` |
| **Managed mode** | One project's switch from SQLite to its own PostgreSQL database, with a content API and MCP. | Project settings, per project ([managed mode](managed-mode.md)) |
| **Network mode** | How much internet the agent's shell gets in one project: `closed`, `allowlist`, `open`. | Project settings → Network & tools, per project |

## Regular and Extended

| | Regular | Extended |
| --- | --- | --- |
| Profiles | `private-server`, `private-browser` | the SaaS profiles `saas-ru`, `saas-eu`, and the private ones |
| Users | 1 (the owner) | unlimited: the operator decides between a free team and paid external users |
| Cursor | the owner's own Cursor key on the owner's own server (`cursorSdk: owner`) | each tenant brings their own key (`byok`, planned); a SaaS profile may not list the `cursor-sdk` runtime, so tenants use Pi |
| Runs on | one `vibechat-server` | the control plane ([buildytech/control-plane](https://github.com/buildytech/control-plane)) with one cell per tenant |

The prices and the full rules are in [ADR 0004](../adr/0004-licenses-security-deploy.md).

**A "team"** means several people sharing one install. A single `vibechat-server` has one owner and one host token;
there are no user accounts on it. Several users are an Extended feature of the control plane.

**SaaS** profiles are refused by `vibechat-server edition check` ("runs on the control plane, not on one server"):
their cells get `contour.json` from the control plane.

## What happens without a license

There are two different answers, depending on the program:

- **`vibechat-server` (the desktop app's server and the private-browser Studio) does not read or verify a license.**
  `edition.json` may name a tier (`"license": "regular"`), and `edition check` only checks that the word is `regular`
  or `extended`. A server without any license file works fully. The license is an agreement, not a technical lock, on
  this program today.
- **The control plane** verifies `license.json` (from `CP_LICENSE`) at start. A missing, invalid, foreign-host or
  unknown-key license, or a binary released after the license's `updatesUntil`, puts it into **base mode**, which
  never stops the product: one user, no Cursor SDK (`cursorSdk: none`), no features (no updates, support or paid
  content channel). The log says `license: BASE MODE (<reason>)`.

The control plane embeds only a test public key (`TEST-2026-1`); licenses signed with it are for test stands and are
never sold. The production public key is added before the first sale.

How to produce and apply a Regular license: [operations/licenses.md](../operations/licenses.md).

## Managed mode on and off

- **Off** (the default): the starter keeps its data in SQLite inside the project. The agent and you edit the code; the
  data travels with the project folder. Nothing else can reach it.
- **On**: the site uses its own PostgreSQL database and offers a read API, tokens and (Go starter) MCP and REST writes.
  Use it when the site's content must be edited by other people or agents while the code keeps changing. It needs a
  PostgreSQL cluster set on the server. Rollback to SQLite is one button.

## Network modes

Per project, read at the start of every agent run:

- **closed** (default): the agent's shell has no network. The host can still install packages, kit components and
  fonts on the agent's request (Network & tools → tools), so a closed project is not a dead end.
- **allowlist**: only the listed hosts (exact names or `*.example.com`, at most 64). Cursor: the SDK's own network
  policy. Pi: a host egress proxy that allows only those hosts.
- **open**: the shell has the network.

These modes are about the agent's shell only. Project tools run by the host (`bun install`, builds) use the network
through the official registries, and the container's own egress allowlist still limits everything
([server setup](../getting-started/server.md)). Design: [ADR 0015](../adr/0015-network-and-tools.md).

## Cursor or Pi

See [contours](contours.md). In short: Cursor when you have a Cursor subscription and may use it (the default);
Pi with OpenAI-compatible or Russian providers when Cursor is not an option or data must stay local.
