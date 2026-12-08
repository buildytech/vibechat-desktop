# Licenses: issuing and applying a Regular license

What a license changes, and what happens without one, is explained in
[modes and editions](../concepts/editions-and-licenses.md#what-happens-without-a-license). Short version: the control
plane checks the license; `vibechat-server` does not.

The tools live in [buildytech/control-plane](https://github.com/buildytech/control-plane) (`control-plane license …`,
`internal/license`). This page describes the process and the file paths only. It never contains key material.

## The license file

`license.json` is JSON with three fields:

| Field | Content |
| --- | --- |
| `payload` | the JSON text of what is granted: `schemaVersion`, `tier` (`regular` or `extended`), `host` (the edition's `appDomain`, or `*` for a private install without a domain), `issuedAt`, `updatesUntil`, `licensee` (a purchase id: no names, no emails), `features`, `maxUsers`, `cursorSdk` |
| `keyId` | which signing key signed it (ids starting with `TEST` are test keys) |
| `signature` | Ed25519 signature over the exact bytes of `payload`, base64 |

A Regular license has `maxUsers: 1`, `cursorSdk: owner` and the features `updates`, `support`, `content-channel`.
The schema is `schemas/license.schema.json` in the control plane. The license file is not secret, but treat it as the
customer's property.

## 1. The signing key (vendor, once)

```sh
control-plane license keygen --id <KEY-ID> --out <path to the private key file>
```

- Run it on the machine that will hold **the vendor signing key, kept offline**. The file is created with mode 0600
  and must never be committed, uploaded, pasted into a chat or copied to a server.
- The command prints the public key. Public keys are not secret: add it to the trusted list in
  `internal/license/keys.go` of the control plane and release a new binary. Old keys stay listed for rotation.
- Today the binary trusts only the test key `TEST-2026-1` (test stands, never sold).

## 2. Issue a license (vendor, per purchase)

```sh
control-plane license issue --tier regular --host <appDomain or *> --days 365 \
  --licensee <PURCHASE-ID> --key <path to the private key file> --out license.json
```

`--days` is the updates period (`updatesUntil`). Then check it the way the customer's binary will:

```sh
control-plane license verify --edition edition.json license.json
control-plane edition check --license license.json edition.json
```

`verify` prints the tier, host, licensee, users, `cursorSdk`, features and the key id, and fails when this binary
would fall back to base mode. `edition check --license` runs the compatibility table: a Regular license may run only
the `private-server` and `private-browser` profiles, `edition.json` `license` must say `regular`, and the host must
match `branding.appDomain` (or be `*`).

## 3. Apply it

**On the control plane** (an install that runs `control-plane`): put the file next to the configuration, point
`CP_LICENSE` at its path and restart. The start log says the effective tier, or `license: BASE MODE (<reason>)`.

**On a private server** (`vibechat-server`, profile `private-server` or `private-browser`):

1. Set `"license": "regular"` in `edition.json`.
2. Check the edition, then apply it as the service user:

   ```sh
   vibechat-server edition check edition.json
   sudo -u vibechat vibechat-server edition apply edition.json
   ```

   `apply` writes `contour.json` (`<data>/contour.json`, or `VIBECHAT_CONTOUR_FILE`) and prints the provider key
   variables to set. Set them in the service environment and restart `vibechat-server`.
3. Keep `license.json` with the install's records. `vibechat-server` does not read it today, so there is nothing to
   place on the server for it to work.

## Renewal and expiry

A license does not expire for the version you have. A control-plane binary released after `updatesUntil` runs in
base mode; run an earlier version or issue a renewed license (step 2 with a new `--days`).
