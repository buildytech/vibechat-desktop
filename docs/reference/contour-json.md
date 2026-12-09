# contour.json

The server's agent and provider choice ([contours](../concepts/contours.md)). Source: `server/internal/contour`.

**Location.** `VIBECHAT_CONTOUR_FILE`, else `<data>/contour.json` (`/var/lib/vibechat/contour.json` on a packaged
server). No file means the Cursor contour. `vibechat-server edition apply` writes it from an `edition.json`. The file
is parsed strictly: an unknown field is an error, and the agent stays off rather than guessing.

**No secrets.** Keys are never in this file; it names the environment variables that hold them.

**Egress.** `vibechat-server egress-domains` prints one host per line, `host:port` when the provider is not on 443
(GigaChat OAuth: `ngw.devices.sberbank.ru:9443`); the desktop's allowlist opens that port for that host only.

## Top level

| Field | Type | Meaning |
| --- | --- | --- |
| `contour` | string | label for logs and doctor (`ru`, `eu`, `us`) |
| `runtime` | `cursor-sdk` (default) or `pi` | runtime of new chats until the owner picks another in Settings → Agents |
| `runtimes` | list | every runtime this server may run; empty means just `runtime` |
| `provider` | `yandex`, `gigachat` or `openai` | Pi's provider preset |
| `pi` | object | `node` (Node binary; empty: `VIBECHAT_PI_NODE`, else `node` on `PATH`), `dir` (the folder `fetch-pi` installed into; empty: `VIBECHAT_PI_DIR`) |
| `yandex` | object | Yandex AI Studio: `folderId`, `baseUrl`, `keepLogging` (do not send `x-data-logging-enabled: false`), `models`. Key: `VIBECHAT_YANDEX_API_KEY` |
| `gigachat` | object | GigaChat: `scope` (`GIGACHAT_API_PERS`, `GIGACHAT_API_B2B`, `GIGACHAT_API_CORP`), `caFile` (empty or `builtin:russian-trusted-ca`: the Russian Trusted Root and Sub CA built into the server; or a PEM file), `baseUrl`, `oauthUrl`, `models`. Key: `VIBECHAT_GIGACHAT_AUTH_KEY`. Combines with `openai` blocks (since 0.2.46): with `"provider": "gigachat"` GigaChat is the default and the `openai` providers follow; with `"provider": "openai"` it comes last. Its models appear as `gigachat/<id>`; the id `gigachat` is reserved |
| `openai` | object or list of objects | OpenAI-compatible providers; the first is the default, the model menu follows the list |

## `openai` block

| Field | Meaning |
| --- | --- |
| `id` | provider id in the model menu (`[a-z][a-z0-9-]*`); models appear as `<id>/<model id>` |
| `label` | display name |
| `baseUrl` | the endpoint up to `/chat/completions`, for example `https://host/v1` |
| `keyEnv` | the environment variable with the key, `VIBECHAT_<NAME>_KEY` |
| `jurisdiction` | the provider's zone (`ru`, `eu`, `us`, `global`); the `ru` contour refuses any other than `ru`. Written by the providers editor ([ADR 0027](../adr/0027-pi-providers-editor.md)) |
| `noKey` | `true` for a keyless endpoint (then no `keyEnv`) |
| `auth` | `header` (default `Authorization`), `scheme` (default `Bearer`; `Api-Key`; `none` for the bare key) |
| `headers` | fixed extra headers (no secrets) |
| `quirks` | `uniqueToolCallIds` (the gateway makes tool-call ids unique), `echoFields` (fields the provider wants back on the next request, for example `tool_state_id`) |
| `body` | extra request fields to preset (the agent's own fields win; `model`, `messages`, `tools`, `stream` and token limits cannot be preset) |
| `compat` | overrides of Pi's `models.json` compat keys |
| `caFile` | extra CA bundle (PEM) |
| `models` | list of models, below |

## Model

| Field | Meaning |
| --- | --- |
| `id` | short name (`[a-z0-9][a-z0-9._-]*`) |
| `label` | display name |
| `upstream` | the provider's own model name, if different (`{folder}` is replaced for Yandex) |
| `contextWindow`, `maxTokens` | limits |
| `reasoning`, `images` | capabilities |

Example with two OpenAI-compatible providers: [`docs/contours/ru-cloudru-openrouter.json`](../contours/ru-cloudru-openrouter.json).
