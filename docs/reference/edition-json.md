# edition.json on a server

`edition.json` describes a whole edition; the full schema and the editor are in the
[configurator](https://buildytech.github.io/configurator/) and the
[control plane](https://github.com/buildytech/control-plane) (`schemas/`). This page covers what `vibechat-server`
reads (`server/cmd/vibechat-server/edition.go`).

```sh
vibechat-server edition check edition.json                    # validate, change nothing
sudo -u vibechat vibechat-server edition apply edition.json   # validate, write contour.json
```

`apply` writes the contour file (`VIBECHAT_CONTOUR_FILE` or `<data>/contour.json`) and prints the key variables to
set in the service environment; restart the server afterwards. With `cursor-sdk` in `runtimes` it also reminds you to
set the Cursor key with `set-key`.

## Fields and rules

The file is decoded strictly; any doubt is an error.

| Field | Rule on a server |
| --- | --- |
| `schemaVersion`, `edition` | required metadata |
| `profile` | `private-server` or `private-browser`. `saas-ru` and `saas-eu` are refused: they run on the control plane |
| `contour` | `ru` needs `runtimes: ["pi"]` only, `dataRegion: "ru"` and only providers with `jurisdiction: "ru"` |
| `dataRegion`, `channel` | metadata |
| `runtimes` | non-empty; `cursor-sdk` and/or `pi`. The first is the default for new chats |
| `providers` | needed with `pi`. Each: `id`, `label`, `jurisdiction`, `baseUrl` (must be `https://`), `keyEnv` (must be `VIBECHAT_<NAME>_KEY`), `headers`, `quirks`, `body`, `models` (at least one). Written to `contour.json` as `openai` blocks |
| `license` | `regular`, `extended` or empty. Only the word is checked: the server does not verify a license file ([licenses](../operations/licenses.md)) |
| `security` | `basic`, `hardware`, `max` or empty |
| `templates`, `branding`, `legal`, `cursorSdk`, `auth`, `access`, `billing`, `plans`, `creditPacks` | accepted; not used by `vibechat-server` |

Design: [ADR 0003](../adr/0003-editions.md), [ADR 0004](../adr/0004-licenses-security-deploy.md).
