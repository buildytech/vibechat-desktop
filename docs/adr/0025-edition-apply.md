# ADR 0025: Apply an edition from the desktop app

Status: accepted (owner decision of 2026-12-09: option 1, an Edition step in the setup wizard and the same apply for
a server set up before; providers changed after install follow in Settings → Agents → Pi → Providers). Builds on
editions ([ADR 0003](0003-editions.md)), the admin key ([ADR 0006](0006-server-admin-key.md)), Pi
([ADR 0002](0002-coding-agent-adapters.md)) and the provider key files ([ADR 0019](0019-security-hardening.md)).

## Context

- The configurator makes an `edition.json`; for a private server it told the owner to copy it to
  `/var/lib/vibechat/edition.json`, which nothing read. `edition apply` wrote only `openai` blocks and printed the key
  names; it did not store keys, install Pi or open the provider hosts.
- The container has no Node (`node` is Bun) and no Pi, and its egress is TCP 443 to an allowlist; GigaChat's OAuth is
  on port 9443, and its certificates chain to the Russian Trusted Root CA, which Debian does not ship.
- After the wizard's lockdown root signs in with the app's admin key only, and the service cannot write `/etc`.
- The owner's RU server already runs projects; switching it to Pi with GigaChat must not lose them.

## Decision

1. **The Edition step** (after server, before egress) of the wizard takes an optional `edition.json` and a value for
   every key it names (masked fields; `CURSOR_API_KEY` too with `cursor-sdk`). The run refuses to start with a missing
   key. Keys live in the app's memory for the run, reach the server on stdin only and are zeroed afterwards; the log
   scrubs each value.
2. **Server side, `vibechat-server edition apply --keys-stdin`** (idempotent): installs Node 22.24.0 (sha256 pinned in
   `pi.lock.json`) and Pi 1.7.0 (sha512) when the edition runs Pi; the host downloads the tarballs and pushes them in
   (`--pi-from`), as the container cannot reach `nodejs.org`. It writes `contour.json` (the old one kept as
   `contour.json.prev`) and `<data>/edition.json`, and stores each key in `<data>/secrets/credentials/<NAME>` (0600,
   the service's own data, so a later Providers editor can write it too); `CURSOR_API_KEY` goes to the existing
   `secrets/cursor-key`. That folder wins over `/etc/vibechat/credentials`.
3. **GigaChat is a provider of an edition** (`providers[].gigachat.scope`, schema in buildytech/control-plane): written
   as the contour's `gigachat` block, which now combines with `openai` blocks behind the gateway's router. The
   Russian Trusted Root and Sub CA are embedded in the server (`builtin:russian-trusted-ca`, the default). Private
   profiles only; SaaS keeps Cloud.ru GigaChat (OpenAI-compatible).
4. **Egress by port**: `egress-domains` prints `host:port` for a provider off 443; the host's `vibechat-egress` adds an
   ACL rule for exactly those addresses and that port. The egress step merges the container's `egress-domains` only
   in a run that carries an edition (the admin chose that edition), with the lines already on the host.
5. **Apply edition later** (Settings → Server → Edition, `POST /desktop/edition`): root with the admin key and the
   pinned host key, then only the edition, egress and verify steps. No package, token, tunnel or lockdown step runs;
   projects, sites and the database stay; the server restarts once (`systemctl try-restart`). The run records itself
   in `edition-state.json`, so the wizard's `state.json` stays.
6. **The configurator** offers a contour for private profiles (RU: Pi with RU providers, data in RU; EU/global) and a
   Sber GigaChat preset with its scope, and points the private-server install at these two screens.

## Consequences

- One file and the keys move a server to another contour without SSH by hand; a second apply with new keys rotates
  them. Keys of providers the new edition drops stay on disk until removed.
- The edition step's check compares the file the server writes (trimmed, one newline), Pi's marker and the key files,
  so a rerun of the wizard does not apply again unless asked.
- Egress stays fail-closed: an edition's hosts are opened only in a run with that edition, never from the container's
  own say-so.
- Live check (0.2.46, a throwaway container): Pi installed, GigaChat and Cloud.ru listed, TLS to the real GigaChat
  OAuth on 9443 through the ACL, a project kept across three applies. A GigaChat tool round-trip with a real
  authorization key is still to be run by the owner.
