# ADR 0012: Reset the preview data

Status: accepted (owner request of 2026-12-06, epic item 4 from the session audit of 2026-12-05). Extends
[ADR 0009](0009-build-state.md) (the reset shows in the build state); host routes and Studio, no change to the catalog.

## Context

A starter keeps the data of its preview in a database next to the project, out of git, and fills it from its seeds only
while its tables are empty: PocketBase's `pb_data` for the templ starter (`site dev` migrates and seeds a collection that is
empty), SQLite in `storage/app` for the Rust starter and for a Go project with `main.go` at the root (`site` runs
`migrate --force` and `db:seed --force` before it serves, and a seed fills a table only while it is empty). After the first run the seeds never run again. In the audit session the agent
could not see that database, could not reset it, and so wrote the demo cards into templates and code: the admin (the
database) and the site (the code) diverged.

## Decision

### The host resets the data; the agent edits the seeds

No agent tool exists (the agent has no channel to the host, only files in its work folder), so the agent is told, in a
host note in front of its prompt, where the seed source of this layout is (PocketBase templ: `internal/seed`; Go
laravel-starter: `database/seeders`; Rust: `database/seeders` and the preset's `seed()` in `src/presets`), that it cannot
see or reset the preview database, that it must change seeds and never hardcode demo content, and that the person resets
the data from the Studio. `.vibechat/preview-status.json` gets a
`data` object (kind, number of backups, last reset) for projects that have a database.

### What has a database

Decided by the template's runner (`server/internal/host/previewdata.go`, `previewDataSpecFor`):

| Runner | Kind | Data | Wiped as |
| --- | --- | --- | --- |
| `go-templ` (profile `templ`) | `pocketbase` | `.vibechat/pb_data/` (data.db, auxiliary.db, WAL and SHM files, `storage/` uploads) | the folder's content, except PocketBase's own `backups/` |
| `go-templ` (profile `go`) and `cargo` | `sqlite` | `storage/app/database.sqlite` and its `-wal`, `-shm`, `-journal` files | those files; `app.key`, `media/` and the rest of `storage/app` stay |
| `vite-bun`, `none` | none | | the action is hidden; the routes answer `{ supported: false }` (GET) or 409 (POST) |

A Rust or Go (laravel-starter) project that points the database elsewhere (`DATABASE_URL`, `APP_DATA_DIR` in its `.env`, PostgreSQL) is not
covered: the reset would find no files and only restart the preview. A Vite project, and a project with PostgreSQL,
have nothing to reset here.

### Routes (in the studio seam, `packages/agent-contract/src/host.ts`)

- `GET /projects/:id/preview-data` → `supported`, `kind`, `seed`, `hasData`, `bytes`, `tooLarge`, `keep` (5), `backups`
  (`id`, `createdAt`, `reason`, `files`, `bytes`; newest first), `last`.
- `POST /projects/:id/preview-data/reset` `{}`.
- `POST /projects/:id/preview-data/restore` `{ backupId? }` (default: the newest).
- `GET /projects/:id/status` carries `data` (`supported`, `kind`, `backups`, `last`) for a project with a database, so
  the Studio shows the action without another request.

Both POST routes answer `{ ok, action, backup, removed, restarted, restartError?, status, previewUrl, build? }`. Errors:
404 no such backup; 409 no database for this template, an agent run is active in the project, an import is open, or
another change is running, or (restore) the backup is incomplete; 413 the data is over 512 MiB or 20000 files (nothing is changed); 500 a step failed (the
message says what; a backup is kept and the preview is restarted).

### Order of a reset

1. Refuse early (above; a restore also checks that the backup's manifest only names data of the template and that every
   file it lists is there), then make sure the toolchain and dependencies are ready (`waitSetup`), so nothing is removed
   when the restart would fail on them.
2. Stop the preview (the dev loop and the site, in their process group; the database files are closed).
3. Back up: copy the data into `.vibechat/backups/<id>/data/<project-relative path>`, then write `manifest.json` (the
   backup exists only with its manifest: an unfinished folder is never offered, never restored, and is removed by the
   next prune). `<id>` is `YYYYMMDD-HHMMSS-mmm` (UTC). The newest 5 backups are kept (`dataBackupsKeep`); no data, no
   backup.
4. Wipe the data. A restore then copies the chosen backup's files back; before that it has backed up what it replaces
   (`reason: "before-restore"`), so a restore can be undone with another restore.
5. Write `.vibechat/build.log` a line (`=== preview data reset: ... backup <id> (<time>) ===`), and
   `.vibechat/backups/last.json` (the action, the time and the backup id).
6. Start the preview again, as `POST /projects/:id/ensure` does. The starter migrates and seeds on its start; the build
   state of ADR 0009 goes `idle`, `building` (the build number moves on), `ready`, which is what the Studio's phase
   strip and the agent's `build.phase` show. The response already carries the build object (`phase: idle`).

The preview is restarted whether or not it was running: the seeds only run when the site starts, and a stopped project
would otherwise show nothing for the action.

### Safety

- Every file operation goes through `os.Root` on the project folder: a link planted in the project (`pb_data` itself, a
  file in it, `.vibechat`) never leads out. Links are not data: they are not copied into a backup and are removed (the
  link, never its target) by a wipe. A manifest is not trusted: a restore refuses a path that is not data of the template
  (`ownedFile`), so a tampered backup cannot write `src/main.rs`.
- Refused while an agent run or an import is active in the project, and one change at a time per project (the lock of the
  editor's file operations).
- Backups sit in `.vibechat`, which is hidden from the agent's work folder, protected from file operations (ADR 0008),
  out of git and out of the project ZIP. They hold the preview's demo data, which for Go includes the demo cabinet
  credentials; they never leave the project folder and are not logged.
- The reset does not touch project files, so there is no git commit.

### Studio

A database icon in the Preview toolbar, shown only when the status has `data.supported`. It opens a confirm dialog that
says what happens, that edits made in the site's admin are lost, which seed source runs, and the newest backup; a switch
turns the same dialog into "restore the latest backup". After the host answers, the panel drops the old frame and follows
the start like a normal preview start. Words are in `preview.en.json` / `preview.ru.json`.

## Consequences

- A changed seed can be seen by the person without deleting files by hand; the agent has a rule that keeps demo content
  out of templates.
- A backup of a Go project is a copy of `pb_data` (about 1 MB for the starter, more with uploads); five of them are
  bounded by the 512 MiB limit per backup.
- On Windows the files are removed after the preview's process group has exited; a site that is slow to release a file
  fails the wipe with a message, and the next attempt works.
- Not done: PostgreSQL (the maintenance mode of the plan), a per-collection reset, an agent-callable tool (needs a host
  channel for the agent).
