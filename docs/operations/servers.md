# Several servers in the desktop app

Since 0.2.44 the desktop app keeps several servers and switches between them. One server is connected at a time.
Design: [ADR 0023](../adr/0023-multi-server.md).

## Add a server

- File → **Add server…** (macOS: the app menu). The app closes the current connection, if any, and opens the start
  screen with an empty form: the address, the SSH user (`vibechat-tunnel`), the host token from
  `sudo -u vibechat vibechat-server token new` on that server, and an optional name.
- Or set up a new VPS with the setup wizard (Set up a new server): it adds the server to the list.

The app's SSH key is the same for every server: run the lines from the start screen on each new server once.

## Switch servers

- File → **Switch server…** closes the current connection and shows the list. **Connect** on a row opens that server
  (with its saved token). **Connect** on the server that is still connected just reopens its Studio.
- Switching always closes the previous connection first: its SSH session, its preview ports and its local proxy.
- The server you connected to last is the one the app reconnects to at start.

Each server keeps its own pinned SSH host key, its own token in the system keychain and its own local port, so the
Studio's sign-in and local settings of two servers stay apart.

## Forget a server

**Forget** on a row drops that server's entry, pinned key and token. Other servers and the current connection are not
affected. The admin key stays in the app's vault (Settings → Server shows it again when you add the server back).

## Turn multi-server mode off

The start screen's Servers card has the **Several servers** switch. Off, the app keeps one server as versions before
0.2.44 did (`remote.json`, keychain item `SERVER_HOST_TOKEN`). The app refuses to turn it off while more than one server
is saved: forget the others first. Turn it off before going back to an app older than 0.2.44.

## Where it is kept

| What | Multi-server mode | Single-server mode |
| --- | --- | --- |
| Servers (address, user, pinned key, local port, name) | `<data>/servers.json` (0600) | `<data>/remote.json` (0600) |
| Host tokens | keychain items `host-token:<id>` | keychain item `SERVER_HOST_TOKEN` |
| The mode | `<data>/desktop.json` | `<data>/desktop.json` |

The first start of 0.2.44 moves `remote.json` and its token into the multi-server files by itself. If the keychain
is locked at that moment, the old files stay and the next start finishes the move.

## Troubleshooting

- "add or switch servers from the app's start screen": a server's Studio tried to manage servers. Use the menu.
- "Forget all servers but one before turning this off": the switch refuses with two or more servers.
- `host_key_changed` for one server: only that server's pin is checked. If you reinstalled it, Forget it and add it again.
