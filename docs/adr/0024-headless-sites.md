# ADR 0024: Headless sites and the admin panel switch

Status: accepted (owner decisions of 2026-12-09: the mode comes from `mode` in the template's `buildy.template.json`,
with no global default; leads are deferred; only step 1, the host, is approved now). Builds on managed mode
([ADR 0017](0017-managed-mode.md)), the publish path ([ADR 0020](0020-custom-domains.md)) and the starters' headless
builds (fastyrusty/starter `b2a72ea`, fastygo/laravel-starter `a07aa83` and `d15b641`).

## Context

- Both Laravel starters can now leave their admin panel out at build time: Rust with the Cargo feature `headless`
  (`--no-default-features --features headless,<preset>`), Go with the build tag `headless` (`-tags headless,<preset>`).
  The public site, `/media/{file}`, the admin tables, `/api/v1` and `/mcp` stay. `crm` and `kanban` are panel apps
  (their screens sign in through `/admin`), so a headless build of them fails on purpose with a message.
- A headless export (`HEADLESS=1 scripts/export-preset.sh <preset> <out>`) writes `"mode": "headless"` and
  `"admin": null` into `buildy.template.json`. Its plain build is already headless (Rust: `headless` is a default
  feature; Go: the export deletes the panel files). The full repositories say `"mode": "full"`.
- A full build reads `ADMIN_ENABLED=false` at run time: `/admin` answers 404, the API and `/media` keep working.
- Without a panel, the site is managed only over its API. The starters mount the API only on PostgreSQL
  (`BUILDY_MANAGED=1`), so a headless site without managed mode has no way to edit its content.

## Decision

1. **Headless means the admin is remote, not part of the site.** A headless site ships without its embedded `/admin`.
   Administration moves to a separate remote admin app (the owner's cabinet; future work, out of scope here) that
   talks to the site over `/api/v1` with a token and its scopes. The Studio stays the editor: its content editor, Connect
   agent and MCP work as before. This ADR plans no Studio admin screens.
2. **The mode comes from the template.** At import the host reads `mode` from the ZIP's `buildy.template.json`
   (`full` or `headless`; a missing field or file is `full`; any other value is a 400) and keeps it per project in
   `<data>/sitemode.json` (`store.SiteMode`: mode, the preset at import, the admin panel setting). It lives apart from
   `managed.json`, so a rollback to SQLite keeps it. There is no route to change the mode; a new import decides it.
3. **The flags.** Every build of a headless project passes the mode's flags; a full project builds as before.

   | Build | Full | Headless |
   | --- | --- | --- |
   | Import check, preview on SQLite (Rust) | `cargo build` | `--no-default-features --features headless,<preset>` |
   | Managed preview, console commands, managed switch, release build (Rust) | `--features laravel-rust/database-postgres,fasty-admin/postgres` | `--no-default-features --features headless,<preset>,laravel-rust/database-postgres,fasty-admin/postgres` |
   | Import check, preview, console binary, release build (Go) | `go build` | `go build -tags headless,<preset>` |

   The dev loops get the flags through their environment (`VIBECHAT_CARGO_FEATURES`,
   `VIBECHAT_CARGO_NO_DEFAULT_FEATURES=1`, `VIBECHAT_GO_TAGS`). The site process also gets `APP_PRESET=<preset>`.
   The preset is the project's own (`APP_PRESET` in `.env`, then `PRESET ?=` in the Makefile, the rule the Go dev loop
   already uses), then the template's `preset`. The same flags fit a headless export, whose defaults already match.
4. **Guards before any long build (409).** A headless project builds only:
   - on a Laravel starter with its managed-mode add-on (`crates/managed/src/lib.rs` or `internal/managed/managed.go`);
   - on a server with managed mode (a PostgreSQL cluster configured): the import is refused before the build otherwise;
   - with the preset `corporate`, `blog` or `shop`, narrowed by the template's own `headless.presets` at import
     (`crm`, `kanban` and no preset are refused).

   The import checks this before it writes a file. The preview start, the managed switch (a failed `mode` check) and
   Publish check it again before they build, so an agent that changes the preset to `crm` gets a 409, not a build
   that fails after minutes. On SQLite, before the switch, the preview runs headless with the demo content: that run
   creates the SQLite file the switch copies. The site can be edited only after the switch to PostgreSQL.
5. **The admin panel switch of a full build.** `GET|PUT /projects/:id/admin-panel` (`{ enabled }`) keeps a
   per-project setting. While it is off, the preview and the production process get `ADMIN_ENABLED=false`. A change
   restarts the running preview and replaces the running production process with the same binary (`live.Start` swaps
   it after the health check), so nothing is rebuilt. The answer says what restarted. A headless project answers the
   route read only (`mode: headless`, `adminEnabled: false`, `canToggle: false`) and refuses `PUT` with 409. The Studio
   shows the switch in Project settings → Managed mode, and a headless project as "headless (remote admin)".

## Consequences

- Rust headless builds compile only the chosen preset, which saves some time and disk compared with the five presets
  of a full build. Switching a project between full and headless is a new import for now.
- The host passes `fasty-admin/postgres` in every Rust managed build. If the starter renames or removes the
  `fasty-admin` crate or that feature, `managedCargoFeatures` (`server/internal/host/managed.go`) must change with it.
- Later steps, not part of this ADR: MCP contract tools for what only the panel does today (content types, revision
  restore, media delete, settings keys, in buildytech/mcp), host proxy routes for them, and the remote admin app.
  Leads (form submissions) have no API yet and are deferred: a headless site stores them but cannot show them.
