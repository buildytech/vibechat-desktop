# Updates

## Server

The package installs three systemd units (`build/linux/server/`):

- `vibechat-update.timer`: daily (with up to 6 hours of random delay, `Persistent=true`), starts
  `vibechat-update.service`.
- `vibechat-update.service` (root, oneshot): runs `vibechat-server update`.
- `vibechat-update-now.path`: starts the same service when `/var/lib/vibechat/update-request` appears.

`vibechat-server update` reads the latest GitHub release of `buildytech/vibechat-desktop`, and when it is newer than
the installed version downloads `vibechat-server-linux-<arch>.deb` and `SHA256SUMS`, checks the sum, and installs the
package with `apt-get install` (so new dependencies are pulled). The package's postinstall restarts the server.
`vibechat-server update --check` only says whether an update exists. The result is kept in
`<data>/update-status.json`.

**Update now** in Settings → Server is a desktop app feature: the app calls `POST /host/update` with its token, the
service user writes the request file and the path unit starts the root service. The service user and the agents never
get root or sudo. After the install the window reconnects and shows the new version. In the web Studio, and with a
server of 0.2.18 or earlier, Settings shows `sudo vibechat-server update` instead
([ADR 0007](../adr/0007-on-demand-update.md)).

The sum proves the download is intact, not who made it: releases are not signed yet
([weak spots](../concepts/security-and-keys.md#known-weak-spots)).

Toolchains: a package upgrade refreshes Rust with `ensure-rust` if `/opt/vibechat/rust` exists. Go is installed by
`ensure-go` at the pinned version.

## Desktop app

Download the new installer from the [releases](https://github.com/buildytech/vibechat-desktop/releases). Settings
warns when the server is older than the app. The app accepts servers down to the seam's `minClientProtocol`; a server
that is too old or too new shows the update screen.

## Releases

What changed in each version: [CHANGELOG.md](../../CHANGELOG.md).
