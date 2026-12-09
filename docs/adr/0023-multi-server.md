# ADR 0023: Several saved servers in the desktop app, one connection at a time

Status: accepted (owner decisions of 2026-12-09: "step 1 with switching is enough"; multi-server mode is on by
default, with an Add server menu item and a toggle that turns it off; part of the Regular edition, no licence:
one person, no tenants). Builds on the desktop connection ([desktop and web](../concepts/desktop-and-web.md)) and the
admin key vault of [ADR 0006](0006-server-admin-key.md).

## Context

- Up to 0.2.43 the app knew exactly one server: `<data>/remote.json` (address, SSH user, pinned host key, the
  window's local port, active) and one keychain item `SERVER_HOST_TOKEN`. A second server meant Forget server on the
  first one, which also dropped its pin and its token.
- The owner runs servers in several places (an EU stand, an RU server, client servers) and wants to switch between them.
- A "module" loaded at run time was considered and rejected: Go's `plugin` package does not work on Windows, needs a
  byte-identical build and would bypass the signed release. The code ships in the signed app; a setting turns it on.
- Running several connections at once (a window per server) needs separate preview port ranges (the preview gateway
  port and `*.preview.localhost` would collide) and is a separate epic (chaosbun #165), out of scope here.

## Decision

1. **A store interface.** `remote.TargetStore` (`List`, `Get`, `Save`, `Remove`, `Active`, `SetActive`, `TokenName`)
   with two implementations; `Manager` reaches saved servers only through it.
   - `singleStore`: `remote.json` byte for byte as before (the new `id` and `label` fields are never written there)
     and the token in `SERVER_HOST_TOKEN`. Used when the toggle is off; the package's existing tests run in this mode
     unchanged, plus a regression test.
   - `multiStore`: `<data>/servers.json` (0600, no secrets): `{ version, current, servers: [Target…] }`, each entry
     with a stable random id (16 hex digits), a label, address, user, pinned host key, local port and active flag.
     The token of each server is in its own keychain item `host-token:<id>`. Entries with a malformed id are ignored,
     so a hand-edited file can never name another keychain item.
2. **The mode** is `<data>/desktop.json` (`multiServer`). Without that file the app's default applies: on since
   0.2.44 (`Options.MultiServerDefault`, set by the app).
3. **Migration** (on the first start with multi mode, and when the toggle is turned on): remote.json's server becomes
   the first entry (and the selected one), its token is copied to `host-token:<id>`; only then the old item and
   remote.json are removed. Turning the toggle off is refused (409, `ErrTooManyServers`) while more than one server
   is saved; with one, it goes back to remote.json and `SERVER_HOST_TOKEN` the same way. In both directions the order
   is: new data, then the mode, then removing the old data; every start finishes a move a crash or a locked keychain
   interrupted (an existing entry or a newer remote.json is never overwritten). The moves are idempotent.
4. **One connection at a time.** Connecting to another server first tears the live one down completely (SSH client,
   forwarded preview port or per-project preview ports, the local proxy; the delayed close of a Disconnect is waited
   for), then dials. The server left is no longer resumed at start: one server at most is active.
5. **Isolation per server.**
   - Each entry has its own host key pin: a changed key is refused (`host_key_changed`) and never re-pinned.
   - Each entry has its own token item, read only for the session of that id (`Manager.sessID`): ticket, admin key
     handoff, official update and Settings all use the live session's token.
   - Each entry has its own window port (picked so it is not another entry's), so the Studio's cookies and local
     storage of two servers never mix.
   - Forgetting or disconnecting one server does not touch the others' entries, tokens or the live session.
   - The admin key vault was already per server (`<data>/admin-keys/<server>`, by address); its age identity stays one
     keychain item for the app.
6. **Who may manage servers.** Only the app itself:
   - the native menu: File → **Switch server…** (closes the live connection and shows the start screen's list) and
     **Add server…** (the same with the Add form); on macOS in the app menu; localised (en, ru);
   - the start screen (the app's own origin), through `GET /desktop/servers`, `PUT /desktop/servers/mode`,
     `PUT /desktop/connection` with `id` or `label`, and `DELETE /desktop/connection?forget=1&id=…`. These answer only
     requests with no `Origin`, the app's `wails://` origin, `wails.localhost` or the request's own host; the toggle
     needs a JSON body (a cross-origin form cannot send it without a preflight).
   - The proxy in front of a server's Studio answers `GET /desktop/capabilities` (`manageServers: false`) and refuses
     the list and the toggle (403), a connect that names another id, a new address or a label, and forgetting another
     id. A compromised server can therefore not point the app at an address of its choosing or read the list.
   - Labels: letters, digits, spaces and `. _ ( ) # + / -`, up to 64; addresses and users use the existing checks.
7. **UI** (buildytech/studio, the start screen): a Servers card with the toggle, one row per server (Connect, Open in
   the form, Forget) and Add server; the Server card is the form (a name for a new server). In a server's Studio,
   Settings → Server shows the server's name and points to File → Switch server.
8. **Contract** (host-seam.json): `GET /desktop/capabilities`, `GET /desktop/servers`, `PUT /desktop/servers/mode`;
   `DesktopConnectInput.id/label` and `target.id/label` are optional additions. The server is unchanged (it answers
   404 for every desktop route).

## Consequences

- Updating the app to 0.2.44 moves the saved server into servers.json on the first start, with its pin, port (so the
  Studio's local storage stays) and token; nothing to do for the owner. An older app started afterwards would not see
  the server (it reads remote.json): turn the toggle off before going back to an older version.
- Single-server mode stays available and behaves as before for anyone who prefers it.
- Parallel connections (a window per server) remain a backlog item: they need per-server preview port ranges.
