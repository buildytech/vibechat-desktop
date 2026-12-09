# Install the desktop app

The desktop app is a window onto your server. The Studio, the agents, the projects and the previews all run in
`vibechat-server`, and the app reaches it over SSH, which is built into the app. Nothing runs on the PC itself: no
local agent, no local projects and no templates (true since 0.2.0). For using Studio in a browser instead, see
[desktop and web](../concepts/desktop-and-web.md).

## Download

Portable zips of the latest release (the installers `.deb`, NSIS `.exe` and `.dmg` are on the
[releases page](https://github.com/buildytech/vibechat-desktop/releases/latest)):

| System | File | Notes |
| --- | --- | --- |
| Linux x64 | [vibechat-desktop-linux-x64.zip](https://github.com/buildytech/vibechat-desktop/releases/latest/download/vibechat-desktop-linux-x64.zip) | Needs GTK 4 and WebKitGTK 6: `sudo apt install libgtk-4-1 libwebkitgtk-6.0-4` (Ubuntu 24.04, Debian 13 or newer). Run `./vibechat-desktop-linux-x64/vibechat`. |
| Windows x64 | [vibechat-desktop-windows-x64.zip](https://github.com/buildytech/vibechat-desktop/releases/latest/download/vibechat-desktop-windows-x64.zip) | Windows 10/11 64-bit with Microsoft Edge WebView2 (preinstalled on Windows 11). Run `vibechat.exe`. The build is unsigned, so SmartScreen may warn: choose "More info", then "Run anyway". |
| macOS Apple Silicon | [vibechat-desktop-macos-arm64.zip](https://github.com/buildytech/vibechat-desktop/releases/latest/download/vibechat-desktop-macos-arm64.zip) | macOS 12 or newer. The app is not notarized: after unzipping run `xattr -dr com.apple.quarantine "BuildY VibeChat.app"`, or right-click the app and choose Open. |

Check every file against the release's `SHA256SUMS`. That proves integrity only: releases are not signed yet.

## First start

Without a saved server, the window shows the start screen with two choices:

- **Connect a server**: for a server that already has `vibechat-server`. You enter the address, the SSH user
  (`vibechat-tunnel`) and the host token. The screen shows the lines that add the app's SSH key on the server; that
  key may only forward ports. The first connection pins the server's host key.
- **Set up a new server**: the [setup wizard](server.md#option-a-the-setup-wizard). You enter a fresh VPS's address
  and its root password once, and the app installs everything and connects. Optionally choose the configurator's
  `edition.json` there and enter its keys: the server then runs that edition (for example Pi with GigaChat).
  Optional **Domain and HTTPS** names there (a preview suffix and a sites target) give the server its TLS edge for
  public previews and custom domains ([ADR 0028](../adr/0028-domain-https.md)); Settings → Server → Domain and HTTPS
  does the same later.

With a saved server, the app reconnects at start ("Connecting…") and opens the server's Studio directly. If that fails,
the start screen says why. **Disconnect** (Settings → Server) goes back to the start screen. **Forget server** also
drops the pinned host key and the token. File → **Add server…** and **Switch server…** keep several servers and
switch between them, one connected at a time ([several servers](../operations/servers.md)).

## What the app keeps on the PC

| What | Where |
| --- | --- |
| The app's SSH key (ed25519) | OS keychain (macOS Keychain, Windows Credential Manager, Linux Secret Service), item `vibechat-desktop` / `SSH_KEY` |
| The host tokens | OS keychain, `host-token:<id>` per server (`SERVER_HOST_TOKEN` with multi-server mode off) |
| The admin key vault identity | OS keychain, `ADMIN_VAULT_IDENTITY`; the vault itself is `<data>/admin-keys/<server>.age` (0600) |
| Address, user, pinned host key, local port, name | `<data>/servers.json` (0600; `<data>/remote.json` with multi-server mode off) |
| Multi-server mode on or off | `<data>/desktop.json` |
| Log | `<data>/logs/vibechat.log` |

`<data>` is `%APPDATA%\tw.buildy.vibechat` on Windows, `~/Library/Application Support/tw.buildy.vibechat` on macOS and
`~/.config/tw.buildy.vibechat` on Linux. `VIBECHAT_DATA_DIR` overrides it. The Cursor key and provider keys are
**not** on the PC: they are kept on the server ([keys and the sandbox](../concepts/security-and-keys.md)).

Projects made on the PC by versions before 0.2.0 stay in `~/VibeChat`; the app no longer opens them.

## Command line

| Flag | What |
| --- | --- |
| `vibechat --version` | print the version |
| `vibechat --probe-localhost` | check that this webview resolves and frames `http://<name>.preview.localhost:<port>`, print JSON (used by CI) |

## Next

- [Set up the server](server.md)
- [Create the first project](first-project.md)
