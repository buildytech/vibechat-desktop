# Contours: Cursor and Pi

A **contour** is the server's choice of coding agent and model providers. It is set in `contour.json`
([reference](../reference/contour-json.md)). Without the file, the server runs the Cursor contour.

| | Cursor contour (EU / US) | Pi contour (for example RU) |
| --- | --- | --- |
| Agent | Cursor SDK through the pinned `cursor-sdk-bridge` ([cursor/sdk-bridge](https://github.com/cursor/sdk-bridge)) | Pi (`@earendil-works/pi-coding-agent` 1.7.0, pinned; Node 22.19 or newer) |
| Models | the list of the key's own Cursor account (`ListModels`) | the models listed in `contour.json`, per provider |
| Key | the owner's Cursor API key, stored on the server | one environment variable per provider (`VIBECHAT_<NAME>_KEY`) |
| Sandbox | the SDK's sandbox helper (`cursorsandbox`: Landlock and bubblewrap) | a bubblewrap jail; the agent's shell is a nested jail |
| Model traffic | the bridge talks to the Cursor API | the agent talks only to the server's provider gateway through a Unix socket made for each run |

Both adapters can be registered on one server. The edition's `runtimes` list says which are allowed. Settings → Agents
enables them and picks the default for new chats. A chat keeps the runtime it started with. A runtime the edition does
not list has no adapter: a Pi-only server starts no Cursor bridge and has no Cursor key slot.

## Cursor

- Set the key in Studio Settings or with `vibechat-server set-key` (stdin). `vibechat-server --check-key` asks Cursor
  whether the stored key works; `forget-key` removes it.
- Keys of type "Cursor" work. A "Grok API" key (`xai-…`) does not; `--check-key` and the agent status name it as the
  wrong key type.
- **Fail closed:** without the bridge, its sandbox helper or a passing preflight, the agent is off, and every prompt
  answers 503 with the reason. `vibechat-server doctor` shows which check fails.

## Pi

- Install: the desktop app's Edition step does it (`vibechat-server ensure-pi`: Node 22.24.0, sha256-pinned, into
  `/opt/vibechat/node` and Pi into `/opt/vibechat/pi`, sha512-pinned). By hand: `go run ./server/cmd/fetch-pi -out <dir>`
  and point `contour.json` `pi.dir` (or `VIBECHAT_PI_DIR`) at it. Node comes from `pi.node`, `VIBECHAT_PI_NODE` or `PATH`.
- Providers are data. The presets are `yandex` (Yandex AI Studio) and `gigachat`. `"provider": "openai"` takes one block
  or a list of blocks for any OpenAI-compatible endpoint (Cloud.ru, OpenRouter, a vLLM gateway). The first block is
  the default and the model menu follows the list. Example:
  [`docs/contours/ru-cloudru-openrouter.json`](../contours/ru-cloudru-openrouter.json).
- Keys live in credential files, one per key (`<data>/secrets/credentials/VIBECHAT_<NAME>_KEY` written by
  `edition apply`, `/etc/vibechat/credentials/`, or systemd's `$CREDENTIALS_DIRECTORY`; 0600), read once at start into
  the server's memory; never in its environment
  ([hardening](../operations/hardening.md#pi-provider-keys-credential-files)). The gateway adds them to each upstream
  call; the agent never sees them.
- `vibechat-server egress-domains` prints the provider hosts to add to the container's allowlist.
- After install: Settings → Agents → Pi → **Providers** adds, edits or removes providers (GigaChat, Cloud.ru,
  OpenRouter, xAI, Custom OpenAI-compatible), sets the default provider and model, and stores a key write-only in
  the credential files. **Test** lists the provider's models; a host the egress allowlist blocks is offered for the
  allowlist (desktop app, native confirmation); the contour's policy keeps a refused zone visible with its reason.
  **Apply** restarts the server with the new set, no reinstall ([ADR 0027](../adr/0027-pi-providers-editor.md)).
- Pi lists only the providers whose key is set. Settings → Agents shows `provider_key_missing` otherwise.
- Status of the providers: Cloud.ru (GigaChat-4) and OpenRouter (gpt-oss-120b) were run live with real Pi
  (0.2.13); Pi tool calls through Yandex AI Studio's OpenAI-compatible endpoint (DeepSeek V4.1 Flash) and xAI (Grok 4.20)
  were verified on 2026-12-02. Sber GigaChat (0.2.46): a server with an edition reached the real OAuth endpoint
  (`ngw.devices.sberbank.ru:9443`) and `api.giga.chat` over TLS with the built-in Russian Trusted Root CA through the
  egress allowlist, and Pi listed its models; the providers editor's Test reached the same OAuth after Allow in
  egress (0.2.47, a dummy key refused); a full tool round-trip with an owner's authorization key is the step that
  confirms the translator against the live API.

## Choosing

- Outside Russia with a Cursor subscription: the Cursor contour (the default, no `contour.json` needed).
- Where Cursor is not available, or data must stay with local providers: the Pi contour. The `ru` contour of an edition
  allows Pi only, providers of the `ru` jurisdiction only and data in `ru` (`edition check` refuses anything else).

Design: [ADR 0002](../adr/0002-coding-agent-adapters.md), the Settings > Agents addendum of
[ADR 0003](../adr/0003-editions.md#addendum-settings--agents-bui-12).
