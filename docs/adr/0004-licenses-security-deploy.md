# ADR 0004: Licenses, security levels, configuration layers, deploy through Git, updates

Status: accepted (owner decisions of 2026-12-02). Builds on [ADR 0003](0003-editions.md) (editions, profiles, cells, control
plane). Implemented in [buildytech/control-plane](https://github.com/buildytech/control-plane) from v0.2.0 (license, compat
table, schemas, security field, enforcement, `deploy`) and the template repository
[buildytech/saas-template](https://github.com/buildytech/saas-template). Mirroring to GitVerse is a later step.

## Context

VibeChat editions are assembled in the configurator and installed by `control-plane` (ADR 0003). The code stays open
(Apache-2.0). Operators pay for the **right** to run an edition commercially, for support, for updates and for the content
channel (templates and the agent harness). Buyers of a SaaS license are expected to work with Git and CI, so the
control plane of an extended install is a Git repository plus CI, not a separate operator panel. Daily operations
(users, credits, projects) stay in the account UI `/_cp/`.

## Decision

### 1. License tiers (Envato naming)

| Tier | Profiles | Price | Users | Cursor SDK |
| --- | --- | --- | --- | --- |
| `regular` | `private-server`, `private-browser` | 5000 RUB | `maxUsers: 1` (the owner only) | `owner`: the owner's own Cursor key on their own server |
| `extended` | `saas-ru`, `saas-eu` (and the private profiles) | from 20000 RUB | unlimited (`maxUsers: 0`); the operator chooses a free team or paid external users | `byok`: each tenant or member brings their own Cursor key, stored encrypted per tenant; the operator's key is never shared; without an own key the tenant uses the provider gateway (Pi) only |

The license pays for rights, support, updates and the content channel. Nothing in the code is hidden.

### 2. The license file

`license.json`, verified offline:

```json
{
  "payload": {
    "schemaVersion": 1, "tier": "extended", "host": "app.example.ru",
    "issuedAt": "2026-12-02T00:00:00Z", "updatesUntil": "2027-12-02T00:00:00Z",
    "licensee": "purchase-id-only", "features": ["content-channel", "updates", "support"],
    "maxUsers": 0, "cursorSdk": "byok"
  },
  "keyId": "buildy-2026-1",
  "signature": "<base64 Ed25519 over the canonical JSON of payload>"
}
```

- Ed25519. The public keys are embedded in the binary by `keyId` (rotation: several keys may be valid). The canonical
  form is the payload marshalled by the issuer (sorted keys, no spaces); the signature covers those exact bytes, which are
  kept as `payload` text so verification never re-encodes.
- `licensee` is a purchase id only: no name, no email (no personal data in the file).
- `host` binds the license to the edition's `appDomain` (or `*` for private installs without a domain; `localhost`
  matches any loopback host).
- **Base mode**: a missing, invalid, foreign-host or expired license never stops the product. It runs with regular-like
  limits (`maxUsers: 1`, no `byok`), without paid content and updates, and the account UI shows why.
- `updatesUntil` in the past: the installed version keeps running with its full license; `deploy` and the update check
  refuse versions released after that date.
- Tooling: `control-plane license keygen|issue|verify`. Test keys are marked TEST and never used for sale.

### 3. Security levels

One field in `edition.json`: `security: basic | hardware | max`.

| Level | Sign-in of operators and owners | Critical actions | Git (section 7) |
| --- | --- | --- | --- |
| `basic` | password | password + TOTP | commits need not be signed |
| `hardware` | FIDO2 key | FIDO2 confirmation | edition changes signed with an operator SSH key (`ed25519-sk` recommended) |
| `max` | two registered FIDO2 keys + TPM-bound session on the server | two keys | as `hardware`, and two allowed signers |

- Lowering the level requires an authorisation at the current level (a hardware level cannot be dropped with a password).
- A paper recovery code set is always issued at setup; it is the only way back when all keys are lost.
- Critical actions: login provider changes, payment keys, deleting a workspace with data, lowering the level, license
  replacement.
- v0.2.0 implements the field, its validation, the compat rules and the deploy-time signature check; the interactive
  TOTP and FIDO2 ceremonies are later work.

### 4. Login providers are configured after install

- The configurator only hints the default per profile (pocketbase for saas-ru, OIDC for saas-eu, host token for private).
- Providers are added in the cabinet after install: issuer, client registration (RFC 7591 when the issuer supports it,
  else a pasted client id and secret).
- `client_secret` is stored encrypted in the database (AES-256-GCM) with `CP_MASTER_KEY` from the environment; the
  database alone does not reveal it.
- Emergency access: `control-plane admin login-link <email>` on the server prints a one-time sign-in link (10 minutes).
- Provider changes: owner role only, written to the audit log.

### 5. Configuration layers and one schema

Precedence, highest first:

1. **License**: limits (`maxUsers`, `cursorSdk`, `features`). Nothing below can raise them.
2. **Profile preset**: the defaults of `saas-ru`, `saas-eu`, `private-server`, `private-browser`.
3. **edition.json**: only the operator's differences from the preset.
4. **Secrets**: never values in files; names only (`keyEnv`, `secretRef`), resolved from the environment or an
   age-encrypted secrets file on the server.

- The JSON Schemas of `edition.json` and `license.json` are published in `buildytech/control-plane/schemas/` (one source;
  the configurator vendors a pinned copy).
- Compatibility rules live in one table in code (`internal/compat`) and are used by `control-plane edition check`,
  `serve`, `install` and `deploy`; every rule has an id, a clear error and a hint.
- Test matrix: for every profile x tier a passing and a failing example runs in CI.

### 6. Deploy through a template repository and CI

- `buildytech/saas-template` is a GitHub template repository: `edition.json`, `allowed_signers`, README with the Secrets
  to set (`VPS_HOST`, `VPS_USER`, `SSH_KEY`, `LICENSE_FILE`, `SECRETS_AGE` or the raw secret names), and
  `.github/workflows/deploy.yml` (`workflow_dispatch` and push on `edition.json`) that only calls `control-plane deploy`.
- `control-plane deploy` holds the logic, so another forge (GitVerse) needs only a thin CI file:
  1. check the edition (compat table) and the license;
  2. when `security != basic`, verify that the last commit touching `edition.json` is signed by a key in
     `allowed_signers` (`git verify-commit` with `gpg.format=ssh`);
  3. download the release by version and verify `SHA256SUMS`;
  4. over SSH: upload the binary, `edition.json`, the license and the secrets (age-encrypted to the server's recipient
     when available, else an env file with mode 0600);
  5. snapshot the data directory, swap the binary, restart, health-check `/_cp/healthz`;
  6. on failure restore the previous binary and the snapshot, restart, and fail the job.
- `--dry-run` prints the plan without touching the host.

### 7. Git is the control plane of an extended install

- No operator panel for now. Edition changes are commits; critical ones (`edition.json`) must be signed by an operator
  SSH key when `security` is `hardware` or `max` (`ed25519-sk`, i.e. FIDO2, recommended).
- Daily operations stay in `/_cp/` (users, moderation, credits, projects).

### 8. Updates

- Semantic versioning; channels `stable` and `edge` (pre-releases).
- `/runtime/v1` is a stable contract; a breaking change ships as `/runtime/v2` and `v1` stays for one more minor cycle.
- `edition.json` has `schemaVersion`; `control-plane edition migrate` upgrades a file to the current version.
- The template repository has a `check-update` workflow that reports a newer release in the edition's channel.
- Updates are included for 12 months from the license (`updatesUntil`).

## Consequences

- Operators need Git and CI skills; the template repository and `deploy --dry-run` keep the entry low.
- Losing the signing keys blocks edition changes on `hardware` and `max`: the paper recovery set is required.
- Base mode keeps unlicensed installs working, so a license problem never becomes an outage.
