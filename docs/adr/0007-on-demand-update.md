# ADR 0007: On-demand official server update, without giving the service user root

Status: accepted (owner decision of 2026-12-04). Builds on the daily official updater (`vibechat-update.timer` →
`vibechat-update.service` → `vibechat-server update`) and the host-token-only remote routes of
[ADR 0006](0006-server-admin-key.md). Ships after 0.2.18.

## Context

The server already updates itself daily from official GitHub releases (the `.deb` is checked against that release's
`SHA256SUMS` before `dpkg -i`). Settings warned when the server was older than the app and told the owner to run
`sudo vibechat-server update`. Owners wanted an "Update now" button in Settings → Server that uses the same
installer, over the tunnel, without giving the `vibechat` service user or the sandboxed agents root or sudo.

## Decision

### 1. The existing root updater, started by a narrow trigger

- The installer is unchanged: `vibechat-update.service` runs `/usr/bin/vibechat-server update` as root, with no
  arguments. It still takes only the latest official tag, checks the `.deb` against `SHA256SUMS`, and installs it.
- The service user never runs the installer and is not in sudoers. A systemd path unit `vibechat-update-now.path`
  watches `/var/lib/vibechat/update-request` (in the service's data folder, 0600). When the file exists, it starts
  the existing `vibechat-update.service`. The update unit's `ExecStartPre` removes the request file so the path unit
  does not loop.
- The request file's contents are a fixed marker (`now`); anything the client would have sent is ignored. There is no
  way to ask for a tag, a URL or an unsigned package.
- The `.deb` installs and enables the path unit on a fresh install. The same postinstall runs on a package upgrade, so
  a server that updates through the daily timer (or a one-off `sudo vibechat-server update`) gains the trigger for the
  next on-demand request.

### 2. Host-token-only routes, rate-limited

- `POST /host/update` and `GET /host/update/status` are remote routes (the desktop app calls them with the Bearer host
  token). A session cookie is not enough. The body and the query string must be empty (or `{}`); anything else is 400.
- POST writes the status file (`requested`) and the request file. It answers 409 if an update is already running, 429
  if the last request was less than five minutes ago (a failed request may be retried sooner). A stuck `running` older
  than 20 minutes can be requested again.
- The root updater writes `running`, then `up_to_date`, `installed` or `failed`, into `/var/lib/vibechat/update-status.json`.
- The Studio never sees the host token: it calls `GET`/`POST /desktop/update`, and the app's Go side talks to the
  server. After `installed`, the app signs the window in again (`/auth/session` with a new ticket, `/settings`) and
  shows the new version.

### 3. Rust after an update

- When `/opt/vibechat/rust` is already present, the package postinstall runs `ensure-rust` after `ensure-go`, so a
  pinned toolchain that this release bumped is refreshed. A first-time lazy install in the data folder is left to the
  next Cargo project, as before.

### 4. Servers too old for the route

- A server before this change (0.2.18 and earlier) has no `/host/update`. Settings shows the existing console command
  `sudo vibechat-server update` (the same wording as the previous "older than the app" help) instead of starting a
  request that cannot work.

## Consequences

- Update now cannot be used until a server has been upgraded once (daily timer, or the console command) so the path
  unit is installed. After that, the button is enough.
- The trigger is only as strong as the data folder: a process that can write `/var/lib/vibechat/update-request` can
  start the official updater. The agents do not see that folder; even if they did, they still could not choose a
  package, only the latest official one, and the route is rate-limited.
- Journal and GitHub must be reachable from the container for a real upgrade; a same-version request finishes as
  `up_to_date` once GitHub answers.

## Tests

`server/cmd/vibechat-server` (the request file, rate limits, the status the updater writes, the path unit and
postinstall in the package), `server/internal/host` (Bearer, no arguments, 501, 429), `desktop/internal/remote`
(connected flow, a missing route shows the command), the Studio's DOM tests (confirm, progress, the old-server and
browser fallbacks), and the e2e `TestE2E` (Update now on the real Debian VM, same-version no-op, waits until
`up_to_date` or `installed`).
