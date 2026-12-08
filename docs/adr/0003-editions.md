# ADR 0003: Editions, profiles and the cloud (cell) mode

Status: accepted (owner decisions of 2026-11-30 to 2026-12-02). Docs only: nothing in this ADR is implemented yet; the first
implementation step is phase 1 below. Related: [ADR 0002](0002-coding-agent-adapters.md) (contour-based runtime, fail
closed), [SLO targets](../slo.md), buildytech/studio ADR 0002 (host seam contract), buildytech/templates (templates.json).

Update 2026-12-08: no longer docs only. On `vibechat-server`, the `edition.json` loader with fail-closed checks
(`edition check|apply`) and Settings > Agents shipped in 0.2.15; the private-browser mode is served by `serve
--allowed-host`, `--browser-login` and `--preview-public-suffix` ([ADR 0018](0018-public-preview-gateway.md)). The control
plane and the SaaS phases live in [buildytech/control-plane](https://github.com/buildytech/control-plane). The text below is
kept as decided.

## Context

VibeChat today is a desktop app (Wails 3) that is a window to `vibechat-server` on the user's own Debian 13 server (one
Incus container per user), plus the Studio client. The owner wants VibeChat itself to be distributable as a **browser SaaS
product** too ("vibebuildy", in the style of Lovable): whoever downloads it can run their own cloud constructor for their
own end users, billed by subscription or credits. Operators need different setups (jurisdiction, providers, runtimes,
templates, billing), chosen with a configurator, ideally in a browser in a few clicks, and provided in Russia as well as
elsewhere.

## Decision

### 1. One client, one codebase, editions as configuration

- There is **one client**: `buildytech/studio` over `/runtime/v1` (the host seam). No fork of the Studio per edition.
- What differs between editions is **only** the edition manifest (`edition.json`) and the modules it enables. One build
  (one `vibechat-server`, one Studio pin, one set of runner images) serves every profile.
- `vibechat-server` gains a **`cell` mode**: it is the single-user cell of one tenant, started and reached by the
  control plane. Cell mode adds: ticket auth issued by the control plane (instead of a host token bought by the desktop
  app), a configurable **app domain** and a separate configurable **preview domain** (instead of `*.localhost` and
  421 for other hosts), usage events and quota limits, and a remote provider gateway (below). `vibechat-server` stays a
  single-user host; multi-tenancy lives around it, not inside it (the `store` stays per-cell JSON files).
- **providergw moves out to a shared service** (its own binary, same Go module) for the profiles with a control plane.
  A cell never holds a provider key. Pi (inside its bubblewrap jail with no network) talks to the gateway with a
  **per-run tenant token** that carries tenant and run. The gateway does a **balance precheck** (reserve) before a run,
  streams the answer, and writes the **metering** record (tokens, provider-reported cost) to the credits ledger after it.
  In the single-user profiles providergw stays in-process as it is today (ADR 0002).

### 2. Profiles

A profile is the first-class value of `edition.json` (`profile`). The configurator offers exactly these four.

| Profile | Who | Control plane | Agent runtimes | Providers | Cursor SDK |
| --- | --- | --- | --- | --- | --- |
| `saas-ru` | an operator selling the constructor in Russia | yes | `pi` | RU contour only: Cloud.ru GigaChat-4 (default), Yandex Cloud Foundation Models (Yandex AI Studio), OpenAI-compatible providers inside RU jurisdiction (for example immers) | no |
| `saas-eu` | an operator in the EU/USA (pilot region; was drafted as `saas-world`) | yes | `pi` | OpenRouter and other OpenAI-compatible providers | no |
| `private-server` | one user, own server, headless (as now: desktop app plus SSH tunnel, or a browser through the tunnel) | no | `pi`, `cursor-sdk` | any of the contour's providers, the user's own keys | yes, BYOK, outside the RU contour |
| `private-browser` | one user, own VPS, reached in a browser | no (single cell in an isolated Incus container; the installer issues a one-time token) | `pi`, `cursor-sdk` | as `private-server` | yes, BYOK, outside the RU contour |

Rules:

- **Cursor SDK only in the private profiles.** Cursor's terms forbid renting or selling the Service and giving third
  parties Cursor usage under the operator's account (https://cursor.com/terms-of-service, clause 1.5(iii); the Cursor
  team's explanation at https://forum.cursor.com/t/api-sdk-terms-of-use-question/159741). So a SaaS edition runs `pi`
  plus providers; the Cursor key of a private profile is the user's own and stays on the user's server (BYOK).
- **Personal behaviour is unchanged.** A server without an `edition.json` behaves exactly as today. `private-server` is
  that behaviour given a name; it must pass the existing goldens (`host/testdata/golden`) unchanged.
- **`contour.json` becomes a subset of `edition.json`.** The `contour`, `runtime` and `openai[]` provider blocks of ADR
  0002 step 5 move under `edition.json` (`contour`, `runtimes`, `providers`) with the same meaning; a server that finds
  only a `contour.json` reads it as a `private-server` edition. No provider code changes: providers stay data.
- **Fail closed, never a silent fallback** (extends ADR 0002 rule 4). The server refuses to start when `edition.json`
  contradicts its contour or profile, for example: `cursor-sdk` in `saas-*`; any non-RU provider or host in a RU contour;
  an unknown profile; a `saas-*` profile without a configured control plane or gateway; a template whose runner image is
  not installed; an unsupported `schemaVersion`. The refusal names the field. A chat whose runtime or provider is
  no longer enabled stops with a clear message instead of switching.

### 3. The edition manifest (`edition.json`), shape only

`edition.json` holds **parameters, never secrets**. Keys, tokens, webhook secrets and passwords are asked for locally
by the installer and written to the server's root-only environment file (as `VIBECHAT_*_KEY` today). The JSON Schema file
is not written yet; this is the intended shape (JSON, additive-only after version 1, unknown fields rejected):

```
{
  "schemaVersion": 1,
  "edition": "<operator-chosen id>",
  "profile": "saas-ru | saas-eu | private-server | private-browser",
  "contour": "ru | eu | global",
  "dataRegion": "ru | eu | us | custom",
  "channel": "stable | canary",
  "runtimes": ["pi", "cursor-sdk"],                 // cursor-sdk only in private-* profiles
  "providers": [                                    // same blocks as contour.json "openai[]"; first is the default
    { "id", "label", "baseUrl", "keyEnv", "headers?", "quirks?", "body?", "models": [ { "id", "label", "upstream", "contextWindow", "maxTokens" } ] }
  ],
  "templates": [ "svelte", "react", "templ" ],      // ids of templates.json; each needs its runner image
  "auth": {                                         // saas-* only
    "kind": "pocketbase | oidc",
    "issuers": [ { "issuer": "<https url>", "registration": "dcr" } ]      // oidc only
  },
  "billing": {                                      // saas-* only
    "gateway": "yookassa | robokassa",
    "currency": "RUB | <ISO 4217>",
    "creditsPerUnit?": "..."
  },
  "plans": [ { "id", "name", "price", "period": "month", "credits", "limits": { "cells", "projects", "members" } } ],
  "creditPacks": [ { "id", "price", "credits" } ],
  "branding": { "name", "logo?", "skin?", "appDomain", "previewDomain", "publishDomain?" },  // publishDomain: ADR 0020
  "legal": { "offer": "<template id>", "privacy": "<template id>", "cookies?": "...", "dpa?": "..." },
  "license?": "<operator license id, reserved, unused while the license is Apache-2.0>"
}
```

The server validates the file at start (fail closed, above). Studio learns what is enabled from the host seam
(`capabilities`), never from the manifest directly, so the Studio stays one client. The seam change is additive:
`hello` and `capabilities` report `edition`, `profile` and the enabled runtimes and templates, and the `protocol` /
`minClientProtocol` rule of the desktop app is unchanged.

### 4. Providers per contour

- **RU contour:** Cloud.ru GigaChat-4 is the default (live-tested with the real Pi, ADR 0002 step 5); Yandex Cloud
  Foundation Models (Yandex AI Studio; pass-through preset, so far stub-tested only); any OpenAI-compatible provider that
  is inside RU jurisdiction (for example immers) as one more `providers[]` block. All provider hosts are in the egress
  allowlist of the gateway; a host outside the contour is refused at validation.
- **EU/USA:** OpenRouter (a configured block today) and other OpenAI-compatible providers. Reselling is by product
  feature (credits for the constructor), not as raw model access: OpenRouter's terms forbid using the service for
  "reselling API access to Models" (https://openrouter.ai/terms).
- Tool-calling quality of each RU model with Pi is verified per provider before it is offered as a default; only
  GigaChat-4 is verified today.

### 5. Auth port in the control plane

One port, two adapters, chosen by `auth.kind`:

- `pocketbase`: PocketBase's built-in users collection. The first superuser is upserted at the first boot from the
  environment, with a migration that runs once at first boot and does not touch an existing user.
- `oidc`: a standard OpenID Connect relying party with `auth.issuers[]`. **Client registration uses RFC 7591 dynamic
  client registration only** (https://www.rfc-editor.org/rfc/rfc7591), performed once at setup from configuration (the
  installer registers the client and stores the returned client id and secret in the server environment); no manual
  client forms and no account linking between issuers are needed.
- **No identity provider is bundled.** The edition uses an existing provider that handles personal data properly
  (registered as a personal-data operator where required). Authfly (the owner's self-hosted IdP) is one possible issuer,
  not a component of the distribution.
- **Test stands:** BuildY EU authenticates through the existing YSelf Authfly (Germany VPS) over `oidc`; BuildY RU uses
  `pocketbase` (Russia VPS).
- **Minimal PII.** The control plane stores only `sub`, `email` and `name` from the identity, nothing else from the
  issuer. Tenant data never travels to the issuer.

### 6. Billing port and the credits ledger

- One port, two gateways: `yookassa` (RU, RUB) and `robokassa` (international, with currency). One **credits ledger**
  per workspace: append-only entries (purchase, plan grant, reserve, settle, refund, expire), balances derived from
  entries, idempotent on the provider event id.
- Reserve before a run, settle with the provider-reported cost after it (the gateway's metering), release on failure.
- **Pilot RU plans: 2000, 5000 and 20000 RUB per month, plus credit packs.** Prices live in `edition.json` `plans[]`
  and `creditPacks[]`, not in code. Fiscal receipts (54-FZ) are issued by the gateway on payment.
- Payment webhooks must be accepted even when the control plane is temporarily offline (see section 8).

### 7. Compliance by profile (templates, not legal advice)

- **`saas-ru`:** personal data of Russian users only on a VPS in Russia (data region `ru`); the operator is the personal-
  data operator and notifies Roskomnadzor (152-FZ); the offer (public contract) and the personal-data policy come
  from templates.
- **`saas-eu`:** GDPR: privacy notice, cookie consent, account export and delete (the first-wave "PD/GDPR export and
  delete" section), and a data processing agreement with each provider that processes personal data.
- The **configurator fills the templates** (operator name, domains, contacts, providers, data region) and the operator
  reviews and publishes them. This is a convenience, not legal advice; the templates live in `buildytech/configurator`.
- No secrets or personal data in the repositories or in `edition.json`.

### 8. Control plane and worker plane

New repository `buildytech/control-plane` (Go + PocketBase), created by the owner:

- **Control plane:** signup and login (auth port), organizations and workspaces, members and roles, plans, the credits
  ledger, the billing port, an audit log, an admin console, and **Incus provisioning** of cells (create, **sleep** when
  idle, **wake** on the first request, snapshot, delete). It uses the same provisioning steps as the current setup wizard.
- **Worker plane:** Incus hosts, one **cell** (container with `vibechat-server` in `cell` mode, Pi in bubblewrap with no
  network, the runner images of the enabled templates) per tenant. A pooled isolation (bwrap, gVisor, Firecracker) is a
  later option for a free tier and is not part of the first wave.
- **Edge** (Caddy): TLS, the app domain, the preview domain (a separate registrable domain so cookies are isolated;
  previews only for signed-in users in the first wave), rate limits, and routing session to tenant to cell.
- **One binary, two places.** The control plane binary can run on the operator's **desktop** (Wails wrapper) for pilots,
  or on a server. Recommendation: keep a **small always-on edge** that accepts payment webhooks and signups and **queues**
  them while the desktop control plane is offline, and **move the control plane to a server when real payments start**.
- **Project data:** go-templ projects use PocketBase (as in fastygo/starter); Svelte and React projects use JSON fixtures.
  Those stacks cover SSR and SPA. First-wave templates are `svelte`, `react` and `templ`; Solid and Vue later. PHP/WP
  runners are not in the first wave.

### 9. Lovable-like sections

First wave: **projects** (list, create from a template, sleep/wake), **billing** (plan, credits, history), **workspace
members and roles**, **settings** (domains, brand, model providers), **publish** to a subdomain plus ZIP export,
**audit**, and **PD/GDPR export and delete**. Deferred: SSO, SCIM, Git sync, connectors, chats outside a project.

### 10. The configurator and the installer

- New repository `buildytech/configurator`: a **static page** (no backend). A few clicks (profile, providers, templates,
  plans and billing, brand and domains, install path) produce `edition.json` and an install command that pulls
  **GitHub Releases** and checks `SHA256SUMS`. Legal templates live there.
- **Installer over SSH**, extending the current setup wizard (`desktop/internal/provision`, see the README
  "Setup wizard"): it lays out the edge (Caddy), the cell image, providergw and, for SaaS, the control plane. The wizard
  asks for secrets locally and writes them to the server environment; the configurator never sees them. The same steps
  run headless as a one-line installer.
- The existing wizard behavior for `private-server` stays as it is.

### 11. Updates, distribution and license

- **One release train:** the Studio pin, `vibechat-server`, providergw, the control plane, the runner images and the
  edition schema version are released together; channels `stable` and `canary`; compatibility by `schemaVersion` and the
  existing `protocol` / `minClientProtocol` check.
- **Now:** everything is published from **GitHub Releases** (the existing daily `vibechat-update` timer with
  `SHA256SUMS`, integrity only). **Later:** a GitVerse mirror for Russia and **minisign** signing of releases. Until
  then the RU edition depends on GitHub reachability for installs and updates; this is a known risk (see Consequences).
- **License: Apache-2.0** for the repositories. The owner, as the author, transfers rights to the OOO by contract.
  Commercial value is in managed hosting, support and the pilot operations, not in a closed license key (the `license`
  field of the manifest is reserved).

### 12. Repositories

| Repository | Role |
| --- | --- |
| `buildytech/studio` (exists) | the one client; seam additions (`edition`, `profile` in hello and capabilities) |
| `buildytech/vibechat-desktop` (exists) | `vibechat-server` and its `cell` mode, providergw binary, the edition schema, the installer (wizard), the desktop app |
| `buildytech/templates` (exists) | templates and their runner declarations |
| `buildytech/control-plane` (new, owner creates) | control plane, billing and auth ports, ledger, Incus provisioning, admin console |
| `buildytech/configurator` (new, owner creates) | static configurator, legal templates |

## Phases

Each phase ends with something that runs; no phase changes the behavior of `private-server`.

1. **`private-browser` cell mode on one VPS.** `edition.json` loader and fail-closed validation (this is the smallest
   first step: a loader plus the schema, `private-server` golden-identical), `cell` mode (ticket auth, app and preview
   domains), installer path with Caddy and a one-time token. No control plane.
2. **Shared providergw** as a service: per-run tenant token, balance precheck, metering events.
3. **Control plane + `pocketbase` auth + `yookassa`: the RU stand** (Russia VPS), first operator is the owner.
4. **`oidc` + `robokassa`: the EU stand** (BuildY EU through the YSelf Authfly, Germany VPS).
5. **Configurator last**, once the manifest has been proven by hand-written files in phases 1 to 4.

## Consequences

- One codebase and one client stay maintainable; the cost is that every new knob must be a manifest field with a
  validation rule, or it does not ship.
- `vibechat-server` stays single-user, so SaaS density is bounded by one container per tenant (idle cells sleep).
  A pooled model is deferred, not designed here.
- Moving the provider keys out of the cell into a shared gateway is required for SaaS, and the gateway becomes the
  most sensitive component (keys, ledger events); it needs its own tests and SLO.
- The edge that queues payment webhooks adds one more always-on component to the pilot.
- Dependence on GitHub for RU installs and updates remains until the mirror and signatures exist.
- Open items: the tool-calling quality of Yandex and immers models with Pi; abuse handling and moderation of public
  previews and published sites; the exact schema of `plans[].limits`; wake latency under real load (see the SLO
  document); which legal texts a lawyer must review before the first paying operator.

## Sources (checked 2026-12-02)

- Cursor Terms of Service: https://cursor.com/terms-of-service; the Cursor team on SDK use in a product:
  https://forum.cursor.com/t/api-sdk-terms-of-use-question/159741
- OpenRouter Terms of Service: https://openrouter.ai/terms
- RFC 7591, OAuth 2.0 Dynamic Client Registration Protocol: https://www.rfc-editor.org/rfc/rfc7591

## Addendum: Settings > Agents (BUI-12)

The edition's `runtimes` list is what a server may run; the owner decides in **Settings > Agents** which of them are on
and which one new chats use. The server stores all of `runtimes` in `contour.json` (additive key `runtimes`; `runtime`
stays as the default until the owner picks another) and the owner's choice in `<data>/agents.json` (no secrets).

- A runtime the edition does not list has no adapter: a Pi-only server starts no Cursor adapter and no bridge, and has
  no Cursor key slot.
- `GET` and `PUT /runtime/v1/me/agents` (additive seam routes) list the allowed agents with `enabled`, a `status`
  (`ready`, `no_key`, `missing_bridge`, `sandbox_unavailable`, `provider_key_missing`, `unavailable`), the credential
  slot (state only) and the models that can run now; `PUT` takes `enabled`, `default`, `hiddenModels`.
- Models in the chat: Pi lists only the providers whose key is set in the server environment; Cursor lists the key's
  own model list from the SDK (`ListModels`, the account's subscription; Auto only when it cannot be had). The owner can
  hide models in Settings. The chat has no agent picker, only a badge of the current agent.
- Existing chats keep their runtime; a chat of an agent that is turned off is refused with a clear message and kept.
