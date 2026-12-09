# edition.json on a server

`edition.json` describes a whole edition; the full schema and the editor are in the
[configurator](https://buildytech.github.io/configurator/) and the
[control plane](https://github.com/buildytech/control-plane) (`schemas/`). This page covers what `vibechat-server`
reads (`server/cmd/vibechat-server/edition.go`).

The desktop app applies an edition for you: the setup wizard's **Edition** step on a new server, and
Settings → Server → **Edition** on a server it set up before (root with the admin key; projects, sites and data stay).
It shows a masked field for every key the edition names (a key left empty is skipped: that provider stays without a
key until you add it in Settings → Agents → Pi → Providers), sends them to the server on stdin only, opens the provider
hosts in the egress allowlist and runs `doctor`. By hand, in the container:

```sh
vibechat-server edition check edition.json      # validate, change nothing
printf 'VIBECHAT_CLOUDRU_KEY=%s\n' "$KEY" | sudo vibechat-server edition apply --keys-stdin edition.json
sudo systemctl restart vibechat-server
```

`apply`, idempotent:

- with `pi` in `runtimes`, installs Node and Pi (`ensure-pi`; `--pi-from <dir>` takes the pinned tarballs from a
  folder, `--no-pi` skips it (an already installed Node and Pi stay in the contour), `--pi-root` moves it);
- writes the contour file (`VIBECHAT_CONTOUR_FILE` or `<data>/contour.json`; a changed one is kept as
  `contour.json.prev`) and `<data>/edition.json`;
- `--keys-stdin` reads `NAME=value` lines and stores each key: `VIBECHAT_*_KEY` in
  `<data>/secrets/credentials/<NAME>` (0600, owned by `vibechat`; it wins over `/etc/vibechat/credentials`),
  `CURSOR_API_KEY` in `<data>/secrets/cursor-key`. Other names are refused; values are never printed;
- names the keys of the edition that are still missing, and reminds you to restart and to open the hosts of
  `egress-domains`.

Keys of a provider the new edition no longer lists stay in place (remove them with `credentials list` and `rm`).

## Fields and rules

The file is decoded strictly; any doubt is an error.

| Field | Rule on a server |
| --- | --- |
| `schemaVersion`, `edition` | required metadata |
| `profile` | `private-server` or `private-browser`. `saas-ru` and `saas-eu` are refused: they run on the control plane |
| `contour` | `ru` needs `runtimes: ["pi"]` only, `dataRegion: "ru"` and only providers with `jurisdiction: "ru"` |
| `dataRegion`, `channel` | metadata |
| `runtimes` | non-empty; `cursor-sdk` and/or `pi`. The first is the default for new chats |
| `providers` | needed with `pi`. Each: `id`, `label`, `jurisdiction`, `baseUrl` (must be `https://`), `keyEnv` (must be `VIBECHAT_<NAME>_KEY`), `headers`, `quirks`, `body`, `models` (at least one). Written to `contour.json` as `openai` blocks; the first provider is the default |
| `providers[].gigachat` | `{ "scope": "GIGACHAT_API_PERS" \| "GIGACHAT_API_B2B" \| "GIGACHAT_API_CORP" }` marks Sber GigaChat (its own OAuth). One at most, `keyEnv` `VIBECHAT_GIGACHAT_AUTH_KEY` (the authorization key), `jurisdiction` `ru`. Written as the contour's `gigachat` block next to the `openai` ones; `baseUrl` only when it is not `https://api.giga.chat/v1` |
| `license` | `regular`, `extended` or empty. Only the word is checked: the server does not verify a license file ([licenses](../operations/licenses.md)) |
| `security` | `basic`, `hardware`, `max` or empty |
| `templates`, `branding`, `legal`, `cursorSdk`, `auth`, `access`, `billing`, `plans`, `creditPacks` | accepted; not used by `vibechat-server` |

Design: [ADR 0003](../adr/0003-editions.md), [ADR 0004](../adr/0004-licenses-security-deploy.md).
