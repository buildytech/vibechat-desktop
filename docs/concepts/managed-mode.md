# Managed mode: PostgreSQL, content API and MCP

While you build a site, a starter keeps its data in a SQLite file. **Managed mode** moves the site to its own
PostgreSQL database. The site then serves a stable content API that other clients and agents can use. Managed mode is
**off** for every project until you switch it on in Project settings → Managed mode.

## When it is available

- **Server**: a PostgreSQL cluster admin URL is stored with `vibechat-server set-postgres-admin` (stdin; checked, then
  kept in `<data>/secrets/postgres-admin-url`, 0600). If `VIBECHAT_POSTGRES_ADMIN_URL` is given to `serve`, it is stored
  the same way and removed from the environment. The role needs SUPERUSER, or CREATEDB and CREATEROLE, on
  PostgreSQL 13 or newer (17 is tested). The server provisions inside the cluster but never installs or tunes it.
- **Project**: one of the Laravel-style starters with its managed add-on:

  | Starter | `buildy.template.json` `name` | Add-on file | Runner |
  | --- | --- | --- | --- |
  | [fastygo/laravel-starter](https://github.com/fastygo/laravel-starter) (Go) | `fastygo-laravel-starter` | `internal/managed/managed.go` | `go-templ` (profile `go`) |
  | [fastyrusty/starter](https://github.com/fastyrusty/starter) (Rust) | `fastyrusty-starter` | `crates/managed/src/lib.rs` | `cargo` |

  The check looks at the adapter and the add-on file, not at the `name` field, so a site made from a starter (a
  fork under another name) keeps managed mode. Without a cluster the Studio hides the feature (`available: false`).

## What switching on does

`POST /projects/:id/managed/switch { locale }`, followed with `GET …/managed`:

1. stops the preview and backs the SQLite file up with `VACUUM INTO` to `.vibechat/backups/managed-<stamp>/`, with row
   counts;
2. creates the database and role `p_<project id>`: LOGIN, no superuser, no CREATEDB / CREATEROLE, no replication, no
   BYPASSRLS, 32 connections, `CONNECT` revoked from PUBLIC, a random 32-byte password;
3. runs the starter's own `site migrate --force` in the tools jail, with the URL only in its environment;
4. copies every table except `sessions` and `migrations` in one transaction, then checks the counts and a sample of rows;
5. only then stores the project URL (`<data>/secrets/managed/<id>.url`, 0600) and starts the preview with
   `DB_CONNECTION=postgres`, `DATABASE_URL`, `BUILDY_MANAGED=1`, `BUILDY_LOCALE`, `SEED_DEMO=false`.

Any failure drops the new database and leaves the project on SQLite. **Rollback** restores the SQLite backup and drops
`p_<id>`. Rows written on PostgreSQL after the switch are not carried back. Deleting a project drops its database.

## What a managed site offers

| Feature | Go starter | Rust starter |
| --- | --- | --- |
| Read API `GET /api/v1/{manifest, openapi.json, entries, terms, taxonomies, comments, menus, settings, dictionary}` (published content, codex v0.4.0 schemas) | yes | yes |
| API tokens (`bty_…`, SHA-256 at rest in the site, scopes, expiry 90 days by default, at most 365) | yes | yes |
| REST writes, media, revisions | yes | yes |
| MCP endpoint `POST /mcp` (stateless; tools, scopes and presets from the shared contract [buildytech/mcp](https://github.com/buildytech/mcp)) | yes | yes |
| Site graph `GET /api/v1/graph` | yes | yes |
| Studio content editor | yes | yes (checked live on 0.2.45) |
| Dumps, import, restore, reset (Project settings → Managed mode → Data) | yes | host side has no Go-only check; not verified live on a Rust site |

Token scopes: `entries:read|write`, `terms:read|write`, `comments:read|write`, `menus:read|write`,
`settings:read|write`, `media:write`, `graph:read`, `revisions:read`, `tokens:write`. A `:write` scope implies the
matching `:read`. The scopes, the MCP tools and the token presets come from the shared contract
[buildytech/mcp](https://github.com/buildytech/mcp) (`contract/tools.json`); both starters pin a tag of it and the host
reads its scopes and presets from the same Go module.

**Token presets.** Connect agent preselects **Recommended**: write entries and upload images, read terms, comments, the
menu, settings, revisions and the graph (20 of the 28 tools). **Full editor** adds terms, comments, the menu and
settings writes; **Read only** changes nothing; **Custom** picks scopes one by one. No preset grants `tokens:write`.

**Conflicts.** With the Regular license, the last save wins across MCP, REST, the Studio editor and the site admin.
Every save bumps the entry's version and keeps a revision. A strict mode answers 409 on a stale `If-Match` or
`version`; it exists behind `BUILDY_STRICT_VERSIONS=1` in the site, is reserved for Extended and is off by default.

## Connecting an agent over MCP

Project settings → Managed mode → **Connect agent** issues, lists and revokes tokens and shows a ready MCP
configuration. The site must be reachable by the agent: on a web Studio with `--preview-public-suffix` its public
origin is `https://<projectId>.<suffix>`, so the endpoint is `https://<projectId>.<suffix>/mcp`. Send the token as
`Authorization: Bearer <token>`. Keep it in an environment variable of the client, not in a config file. On the
desktop, a client on the same machine (Cursor) can use the local preview name, `http://<projectId>.preview.localhost:<port>/mcp`
(since 0.2.38: `/mcp` and `/api/v1` pass there without the preview's grant; the site checks the token).

Example for a client that reads TOML (Codex style):

```toml
[mcp_servers.my-site]
url = "https://<projectId>.<suffix>/mcp"
bearer_token_env_var = "MY_SITE_MCP_TOKEN"
startup_timeout_sec = 60   # a managed site may still be starting after a server restart
```

Managed sites start by themselves after a server restart or update (unless you stopped them), and the gateway holds a
request until the site is ready, for up to a minute.

The built-in coding agent never gets network access to the site. The Studio editor writes drafts into the agent's
worktree instead and shows the agent's changes as suggestions.

## Data

- **Dump now** saves the site's rows (a CSV per table, made with `COPY` by the project's own role in one snapshot) and
  its images as one gzip tar in `.vibechat/pg-backups/<id>` (0600, outside git, the newest 5).
- **Restore** empties every table except `migrations` and copies the dump back in one transaction. **Reset** empties
  the content and runs the starter's `db:seed` with the demo data. Both dump the current data first.
- The SQLite **Reset preview data** action does not apply while a project is managed.

## Headless sites and the admin panel

A starter's `buildy.template.json` says `"mode": "full"` (the default when the field is missing) or `"headless"`.
The host reads it at import and keeps it for the project.

- **Headless** sites ship without the embedded `/admin`. The public site, `/media`, `/api/v1` and `/mcp` stay.
  Administration is a separate remote admin app over `/api/v1` with a token (the owner's cabinet, future work); the
  Studio editor works as before. The host builds Rust with `--no-default-features --features headless,<preset>` (plus
  the PostgreSQL features once managed) and Go with `-tags headless,<preset>`. A headless site needs managed mode on
  the server and the preset `corporate`, `blog` or `shop`. Otherwise the import, the preview, the switch and Publish
  answer 409 before they build. Make a headless ZIP with the starter's `HEADLESS=1 scripts/export-preset.sh <preset>
  <out>`, or set `"mode": "headless"` in a full repository. Switch it to PostgreSQL after the first preview, as any
  managed site; until then it shows its demo content and cannot be edited.
- **Full** sites can turn their panel off at run time: Project settings → Managed mode → **Admin panel**. While it is
  off, the preview and the published site run with `ADMIN_ENABLED=false` and `/admin` answers 404. The running
  processes restart with the setting; nothing is rebuilt. Studio shows a headless site as "headless (remote admin)",
  read only.

Design: [ADR 0017](../adr/0017-managed-mode.md), [ADR 0018](../adr/0018-public-preview-gateway.md), [ADR 0024](../adr/0024-headless-sites.md).
