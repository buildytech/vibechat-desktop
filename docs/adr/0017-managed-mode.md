# ADR 0017: BuildY managed mode, phase 1 (a project's own PostgreSQL database)

Status: accepted (owner decision of 2026-12-06, "go on" on the managed-mode plan with its recommended answers:
the agent never gets network, managed mode is server-only, the contract locale is set per project in the switch
wizard with `en` by default, and only the immediate rollback is in scope).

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
