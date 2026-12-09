# ADR 0027: Pi providers editor after install

Status: accepted (BUI-59, 2026-12-09). Builds on Apply edition ([ADR 0025](0025-edition-apply.md)) and the egress
offer ([ADR 0026](0026-egress-allow.md)).

## Context

- Pi talks to any OpenAI-compatible provider, plus Sber GigaChat through the gateway's translator. The providers live in
  the contour (`<data>/contour.json`) and their keys in credential files (`<data>/secrets/credentials/`, 0600), both
  read once at start.
- Before this, changing providers after install meant a new `edition.json` (Apply edition) or editing `contour.json`
  and the credential files by hand as root. The owner asked for a UX to change providers on a built server.
- The `ru` contour allows providers of the `ru` jurisdiction only. A new provider host is also blocked by the
  container's egress allowlist until the host's root adds it (ADR 0026).

## Decision

1. **Settings → Agents → Pi → Providers** in the Studio, served by the server (`/me/agents/pi/...`, six routes in the
   host seam): the list of providers with key state (`keySet` only), the default provider and model, add, edit and
   remove. Presets: Sber GigaChat (scope `GIGACHAT_API_PERS|B2B|CORP`, the built-in Russian Trusted Root CA), Cloud.ru,
   OpenRouter, xAI and Custom (any OpenAI-compatible base URL with its jurisdiction).
2. **The key is write-only.** It goes in one `PUT` request, straight to `<data>/secrets/credentials/<NAME>` (0600) and
   to the server's credential store; no answer, log or file of the editor carries it. An empty key field keeps the
   stored key. Removing a provider removes its key file when no other provider uses that name.
3. **Test** calls the provider's `GET <baseUrl>/models` from the server with the typed or stored key (GigaChat: its
   OAuth first, on `ngw.devices.sberbank.ru:9443`). The answer is the model list for the owner to pick from, or a code:
   `key_refused`, `bad_answer`, `bad_input`, `policy`, or `egress_blocked` with `egress: {hosts, reason:
   "provider:<id>"}`, the generic shape of ADR 0026. The Studio shows the same **Allow <hosts> in egress** offer, which
   the desktop app applies on the host as root after a native confirmation, and tests again. The server never changes
   egress itself.
4. **Contour policy is checked on the server.** `GET` lists every preset with `allowed` and a `reason`; the Studio keeps
   a refused preset visible and disabled with that reason. `PUT` and Test refuse a disallowed zone (409 / `policy`).
   A custom provider stores its `jurisdiction` in `contour.json`.
5. **Saved at once, applied by restart.** Every change rewrites `contour.json` (validated by the same parser as at
   start, the previous file kept as `contour.json.prev`). `pending` says the file differs from the one the server
   started with; **Apply** answers 202 and exits with code 75, and systemd (`Restart=on-failure`) starts the server
   again within seconds with the new providers. No reinstall; projects, sites, keys, token and tunnel stay.
6. The default is expressed by order, as Pi reads it: the default provider's block first (GigaChat: `"provider":
   "gigachat"`), its default model first in its list.
7. A contour that is not the editor's shape (Yandex preset as the main provider, unknown fields) is shown read-only
   with the reason; Apply edition still replaces it.

## Consequences

- An owner switches a built RU server between Cloud.ru and GigaChat, or adds a Russian OpenAI-compatible endpoint,
  from the Studio. Apply edition stays the way to change runtimes or the contour itself.
- Some providers list models without a key (Cloud.ru does): Test then proves the host is reachable, and a wrong key
  shows at the first chat. GigaChat's Test checks the key (its OAuth).
- `edition apply --no-pi` now keeps the installed Node and Pi in the contour when `ensure-pi` already ran, so a
  re-apply cannot drop them.
