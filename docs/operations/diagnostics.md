# Diagnostics

## Without SSH: Settings → Server

The Studio's Settings → Server has three diagnostics actions (host seam `GET /host/diagnostics/logs|doctor|report`):

- **Log**: the journal of `vibechat-server` and `vibechat-update` when the service may read it, otherwise the last
  2000 lines of this run kept in memory.
- **Doctor**: the output of `vibechat-server doctor`.
- **Report**: a ZIP with system facts, the doctor and the log. In the desktop app it goes through Save As.

Keys, tokens, passwords and tickets are redacted on the server before any of these leave it.

## On the server

```sh
sudo -u vibechat vibechat-server doctor     # checks below, one line each: ok / warn / FAIL
vibechat-server --check-key                 # does the stored Cursor key work (through the real bridge)
journalctl -u vibechat-server -n 200        # the service log
journalctl -u vibechat-update -n 50         # the updater
vibechat-server version
```

`doctor` checks: `version`, `system`, `data` (folder and permissions), `host token`, `cursor key`, `listen`,
`sandbox` (the Cursor sandbox helper), `agent shell` (a probe in the agent's real sandbox), `tools` (the tools jail
cannot see the secrets folder, the server's `/proc` or a key in its environment), `go`, `rust`, `cc`.

## Per project

Each project keeps its preview state in `.vibechat/` ([ADR 0009](../adr/0009-build-state.md)):

| File | Content |
| --- | --- |
| `.vibechat/preview-status.json` | the phase (`building`, `ready`, `failed`, …), the last error, timestamps |
| `.vibechat/build.log` | the output of the last build (`go build`, `cargo build`, the CSS step, `templ generate`) |
| `.vibechat/preview.log` | the output of the running site or dev server |

The Studio shows the same in the preview panel. When something fails, start with `build.log`.

Common problems and fixes: [troubleshooting](troubleshooting.md).
