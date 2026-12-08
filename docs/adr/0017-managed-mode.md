# ADR 0017: BuildY managed mode, phase 1 (a project's own PostgreSQL database)

Status: accepted (owner decision of 2026-12-06, "go on" on the managed-mode plan with its recommended answers:
the agent never gets network, managed mode is server-only, the contract locale is set per project in the switch
wizard with `en` by default, and only the immediate rollback is in scope).

Update 2026-12-08: later phases shipped after phase 1: tokens (2), writes and MCP (3, 4), the site graph (5), the
content editor (6), data dumps and restore (7) and the Rust starter's host side (8b; the Rust starter has the read API
and tokens only). See the phase notes below and [managed mode](../concepts/managed-mode.md).

## Context

- The Go Laravel starter (fastygo/laravel-starter) keeps its data in SQLite (`storage/app/database.sqlite`). That is
  right for a project being built, but a site whose content is served to other clients needs a real database and a
  stable read API.
- The contract the content follows is codex v0.4.0 (schema.buildy.tw, github.com/ui8kit/contract): entries, terms,
  taxonomies, comments, menus, settings and the dictionary.
- The server runs every project's tools in a jail without network and keeps its own data folder out of the
  projects' reach; the agent bridge inherits the server's environment.

## Decision

1. **Server only.** vibechat-server turns managed mode on when a PostgreSQL cluster admin URL is stored in
   `<data>/secrets/postgres-admin-url` (0600; `vibechat-server set-postgres-admin` reads it from stdin and checks
   it; `VIBECHAT_POSTGRES_ADMIN_URL` given to `serve` is stored there and removed from the environment). The admin
   role needs SUPERUSER or CREATEDB + CREATEROLE on PostgreSQL 13+ (17 is tested). The desktop app has no cluster:
   `GET /projects/:id/managed` answers `available: false` and the Studio hides the feature.
2. **One database and one role per project**, both `p_<project id>`: LOGIN, no superuser, no CREATEDB/CREATEROLE,
   no replication, no BYPASSRLS, 32 connections; the database is owned by the role, `CONNECT` revoked from PUBLIC.
   A random 32-byte password; the project URL is kept in `<data>/secrets/managed/<id>.url` (0600) and is never in
   an answer, the store, the project folder, git or a log (errors are scrubbed, logs redact URL passwords).
3. **The switch** (`POST /projects/:id/managed/switch { locale }`, async, `GET .../managed` follows `step`): stop the
   preview; back the SQLite file up with `VACUUM INTO` to `.vibechat/backups/managed-<stamp>/` with a manifest of
   row counts (the preview-data pruner never touches `managed-*`); drop leftovers and provision; run the starter's
   own `site migrate --force` in the tools jail with the URL in its environment only; copy every table but
   `sessions` and `migrations` in one transaction (pgx COPY, types from the PostgreSQL schema); verify the counts
   and a sample of rows against the manifest; only then store the URL, mark the project `on` and start the preview
   with `DB_CONNECTION=postgres`, `DATABASE_URL`, `BUILDY_MANAGED=1`, `BUILDY_LOCALE`, `SEED_DEMO=false`. A site
   that does not become ready is rolled back. Any failure, and a server stopped halfway (undone at start), drops
   the database and leaves the project on SQLite: the switch never writes the SQLite file.
4. **Rollback** (`POST .../managed/rollback`): the project is marked off first, the backup replaces the SQLite file
   (WAL and journal removed), the URL is forgotten and `p_<id>` is dropped. Deleting a project drops its database.
   Rows written on PostgreSQL after the switch are not carried back (phase 1 has no long-term eject).
5. **The read API is the starter's** (`internal/managed`, only when `BUILDY_MANAGED=1` and the database is
   PostgreSQL; 404 otherwise): `GET /api/v1/{manifest, openapi.json, entries, terms, taxonomies, comments, menus,
   settings, dictionary}`, published content only, records valid against the codex v0.4.0 schemas.
6. While a project is managed, the SQLite preview-data reset does not apply, and the preview is refused (409)
   while a switch runs.

## Consequences

- Phase 1 is read-only from outside: content is still edited in the project (admin, seeds, the agent). Host-side
  content tools, write APIs and the Rust starter's add-on are later phases.
- The cluster is the operator's: the server provisions inside it but never installs, opens or tunes it.

## Later phases (2026-12-06)

- **Phase 2, API tokens.** The site issues `bty_` tokens (SHA-256 at rest, scopes, expiry); the Studio's Project
  settings > Managed mode > Connect agent lists, issues and revokes them through `/projects/:id/managed/tokens` and
  shows the public origin (`https://<id>.<public suffix>`, ADR 0018) when the server has one.
- **Phases 3 and 4, writes and MCP.** The starter serves REST writes, media uploads, revisions and a stateless MCP
  endpoint (`POST /mcp`). The policy for the Regular license is last write wins across MCP, REST, the Studio editor
  and the site admin; every save from any source bumps the entry's version and keeps a revision. A strict mode
  (409 on a stale `If-Match`/`version`) exists behind `BUILDY_STRICT_VERSIONS=1`, reserved for Extended, off by
  default.
- **Phase 6, the content editor** (studio ADR 0011). The host relays `/projects/:id/managed/{entries, terms,
  media, entries/:entry/revisions}` to the running site with its own token ("BuildY Studio editor", kept in
  `<data>/secrets/managed/<id>.studio-token`, 0600, reissued once on 401) and marks each save
  `X-Buildy-Source: studio` or `agent`. Images are proxied by name (`media/:file`, raster only). The built-in agent
  never gets network: the Studio writes the article to `.vibechat/content/<entry>.md` in the agent session's
  worktree (`drafts/:sid/:entry`, excluded from git), prompts the coding agent, reads the file back and shows the
  difference as suggestions to accept or reject; with "Allow editing" on they are applied and saved as `agent`.
- **Phase 5, the site graph** (studio ADR 0012, 2026-12-07). The site answers `GET /api/v1/graph` (`graph:read`):
  routes, record types, entries and terms, with parent, type, menu, category, tag and internal-link edges. The host
  relays it as `GET /projects/:id/managed/graph`; the Studio token now carries `graph:read`, and a token issued before
  is reissued once when the graph answers 403. Sites on a starter from before phase 5 answer 404 there.
- **Phase 7, data** (2026-12-07). `GET|POST /projects/:id/managed/backups`, `POST .../backups/import`,
  `GET .../backups/:backup/file`, `POST .../backups/:backup/restore`, `POST /projects/:id/managed/reset`. A dump is a
  gzip tar (manifest, one CSV per table by `COPY` with the project's own role in one snapshot, the site's images from
  `storage/app/media`), not `pg_dump`: no client binary to match the cluster's version, no superuser, and the schema
  is the starter's migrations anyway. `sessions` are never dumped; `migrations` are listed, never restored. Restore
  empties every table but `migrations` and copies back parents first in one transaction (a table or column the target
  lacks refuses it before anything changes), then moves serial sequences. Reset empties all but `migrations`,
  `api_tokens` and `admin_users` and runs `site db:seed --force` with `SEED_DEMO=true`. Both dump what they replace
  first and restart the preview; refused while the agent works. Dumps live in `.vibechat/pg-backups/<id>` (0600,
  out of git), the newest 5. The SQLite preview-data reset stays off for a managed project.
- **Phase 8b, Rust starter host side** (2026-12-07). `starterSupported` also accepts `fastyrusty-starter` (`buildy.template.json`)
  with `crates/managed/src/lib.rs` on a cargo-runner project. A managed Rust project passes
  `laravel-rust/database-postgres,fasty-admin/postgres` everywhere it runs: the preview (`cargo-dev` reads
  `VIBECHAT_CARGO_FEATURES` and adds `--features` to `cargo build` and `cargo run`), the release build argv, and the
  console commands (`siteBin` builds the debug `site` with the features first). Unmanaged and Go projects are unchanged,
  so a default `cargo run -- dev` stays on SQLite with no `/api/v1`. The Rust add-on serves the read API and tokens only
  (fastyrusty/starter d6c90d5): writes, revisions, media, the site graph and `/mcp` are still Go only, so Studio's
  content editor, graph and agent connection are not usable on a Rust site yet.
- **Auto-revive after a restart** (2026-12-07). A server restart or update used to leave every managed site down (the
  gateway answered 404 until someone called `ensure`), which cut the owner's agent off `/mcp` after each update. The
  intent is the managed record itself plus `stopped` (set by the owner's Stop, cleared by the next ensure; the update
  itself stops previews without touching it). A site is wanted up when its state is `on`, it is not `stopped` and no
  switch is running. Two paths bring it back, both through `Host.ReviveManaged` (one lock per project, 60 s wait for
  readiness): a boot pass after `recoverManaged` that starts the wanted sites one after another (a Rust build is heavy),
  and the gateway, which on a request for a project that does not run (or exited) asks the hook first and serves the
  request when the site comes up; while a start is still going it answers 503 with `Retry-After` and a short page. The
  TLS-ask endpoint revives too, so certificate issuance and renewal work right after a restart. Unmanaged projects keep
  the old behavior: nothing starts without the owner opening it.
  A request that reaches a preview which is still starting waits on the hook as well (until the server was seen ready once),
  so an agent calling right after an update gets its answer instead of the building page.
- **Wake on a token request** (2026-12-09). A site the owner stopped stays down for visitors, but a request to its own
  API (`/mcp` or `/api/v1`, on a clean path) with `Authorization: Bearer bty_...` starts it: `Host.WakeManaged` checks
  the token against the site's `api_tokens` (prefix lookup, SHA-256 compared in constant time, not revoked, not
  expired; read only, with the project's own database URL), clears `stopped` as Play does, and revives the site the same
  way (60 s wait). A malformed token never reaches the database; a refused one puts the project on a 10 s cooldown, so
  made-up tokens cannot keep the host querying. The site still checks the token and its scopes itself. The Connect agent
  card shows full addresses even while the site is stopped (`http://<id>.preview.localhost:<port>` on the gateway).
- **Detection by adapter** (2026-12-09). A project is switchable when its runner is the Go templ runner with
  `internal/managed/managed.go` or the cargo runner with `crates/managed/src/lib.rs`; the `buildy.template.json` name
  no longer matters, so sites made from a starter (fastygo/goitgarage, fastyrusty/goitgarage) switch and publish
  under their own names.
- **A cluster on every new server** (2026-12-09). `vibechat-server ensure-postgres` (root) installs Debian's
  PostgreSQL (17 on Debian 13, localhost only), creates or resets the role `vibechat_admin` (LOGIN, CREATEDB,
  CREATEROLE, no superuser; the password on psql's stdin) and stores its URL like `set-postgres-admin`; a stored URL
  that answers is kept. The setup wizard runs it in the server step, so a fresh server has managed mode on.
- **Host-independent API address** (2026-12-09). Windows resolves `*.localhost` only in browsers, so Node and Python
  MCP clients there could not reach `http://<id>.preview.localhost:<port>/mcp`. The gateway also routes
  `http://127.0.0.1:<port>/p/<id>/mcp` and `/p/<id>/api/v1/...` to the site's API (the same clean-path rule, nothing else
  of the site), only for direct requests: one carrying `X-Forwarded-*` or `Forwarded` (the TLS edge) is refused. The
  Connect agent card shows it as `mcpLoopback` when the Studio is not on a public name.
