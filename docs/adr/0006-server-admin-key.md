# ADR 0006: The server admin key (an age vault in the app) and diagnostics without SSH

Status: accepted (owner decision of 2026-12-04, BUI-16). Builds on [ADR 0002](0002-coding-agent-adapters.md) (the host
seam) and the setup wizard (README, Setup wizard). Ships in 0.2.18.

## Context

The setup wizard turns root password login off (step 10, lockdown). Until now the owner kept root access only by
pasting their own public key into the form or through the provider's web console. Owners who skipped the field could
not sign in to their own server for a fix, and the Server help showed generic "make a key and copy it" steps that did
not match what the app had done. Logs and `vibechat-server doctor` were reachable only from a root shell. The app's
own SSH key (`SSH_KEY`) cannot help: it belongs to `vibechat-tunnel`, which may only forward two ports, and must stay
that way.

## Decision

### 1. A separate ed25519 admin key for root, one per server

- The wizard makes an ed25519 key for root before step 1 (`desktop/internal/remote/adminvault.go`) and installs its
  public line (comment `vibechat-admin`) with the optional key from the form in `/root/.ssh/authorized_keys` before
  the lockdown (`provision.Config.AdminKey`, checked by the lockdown step). The lockdown confirmation now also checks
  that root signs in with the admin key and the pinned host key; without that the rollback timer stays armed and the
  password comes back after 5 minutes.
- One key per server address. A rerun of the wizard, and Create on a server that already has one, keep the key in the
  vault: a key is never replaced by the app, so a locked keychain or a lost answer cannot cut off a working key.
- The tunnel key, the user `vibechat-tunnel` and its `restrict,port-forwarding,permitopen=…` line do not change.

### 2. The private key lives in an age vault on the PC

- `<data>/admin-keys/<server>.age` (0600) is the OpenSSH PEM of the key, encrypted with age (X25519,
  `filippo.io/age`); `<server>.json` (0600) has only public facts: address, public line, source (`wizard` / `added`),
  created / checked times, the last problem, the handoff path and its SHA-256.
- The age identity is a keychain item of its own, `vibechat-desktop` / `ADMIN_VAULT_IDENTITY` (macOS Keychain,
  Windows Credential Manager, Linux Secret Service), separate from `SSH_KEY` and `SERVER_HOST_TOKEN`. A copy of the
  data folder (a backup, a synced folder) without the keychain does not reveal the key; the keychain alone has no key
  either.
- Reading the key checks that it matches the public line in the meta file. The private key never goes to the webview,
  the log or the server.

### 3. Export only after a native confirmation

- Settings → Server → Admin key → Export: a native OS dialog (Wails Question dialog, custom Export / Cancel buttons,
  Cancel is the default) that the webview cannot click for the owner. A Warning dialog cannot be used: Wails v3.1.0 on
  Windows shows Warning, Info and Error as a MessageBox with only OK and never runs the custom-button callbacks, so
  Export never reached the Save dialog. Question uses TaskDialogIndirect for those captions (comctl32 v6; the app
  manifest enables it) and falls back to Yes/No, mapping Yes to Export and No or the close box to Cancel. On Windows
  the dialog is synchronous, so a close with no mapped button returns at once; on macOS and Linux it is asynchronous
  and a missing answer after 5 minutes counts as Cancel. Then the native Save As dialog (`vibechat-admin-<server>`), then the
  file is written 0600 (`internal/privfile`), and Settings shows `ssh -i <file> root@<address>`.
- Not done: Windows Hello / macOS LocalAuthentication / polkit before the export. The confirmation is the same native
  dialog on all three systems; a system authentication prompt is future work.

### 4. Servers set up before 0.2.18: a handoff through the tunnel

- An older server has no admin key; root has only the owner's own key or the console. Settings → Server → Create makes
  the key in the vault and sends its public line over the tunnel: `PUT /host/admin-key` (a remote route, the Bearer
  host token only; the Studio's cookie session is refused). The server accepts only one `ssh-ed25519` line without
  options and writes `<data>/admin-key.pub` (0600, `/var/lib/vibechat/admin-key.pub` in the container); it answers the
  path and the SHA-256 of the file, which the app compares with its own.
- The server cannot touch the host's root (it runs unprivileged in the container). So Settings shows one command for
  the provider's web console (root on the host): it copies the file out of the container, checks the first 16 hex
  digits of the SHA-256 the app computed, appends the line to `/root/.ssh/authorized_keys` and prints OK. Then Check
  signs in as root with the key and marks it ready. The provider panel's "add SSH key" with the shown public line is
  the alternative.

### 5. Diagnostics without SSH

- Host seam routes, through the tunnel like the rest of the Studio: `GET /host/diagnostics/logs?lines=N` (300 by
  default, at most 2000), `GET /host/diagnostics/doctor`, `GET /host/diagnostics/report` (a ZIP: system.txt with the
  version, uname, os-release, uptime, memory and disk, doctor.txt and the log).
- Logs come from `journalctl -u vibechat-server -u vibechat-update` when the service user can read the journal, else
  from an in-memory ring of this run's last 2000 log lines (`source: journal | memory`). The service unit is not given
  the `systemd-journal` group: the agents run under the same user.
- Every text is redacted on the server before it leaves: the Cursor key and secret-named environment values by value,
  then Bearer tokens, `key=` / `token=` / `password=` / `ticket=` values, provider-shaped tokens (`sk-…`, `crsr_…`,
  `key_…`, `ghp_…`), PEM private keys and age identities by shape. The report's README asks to check it before sharing.
- In the desktop app the report goes through the native Save As dialog (`POST /desktop/report`); in a browser it is a
  direct download.

## Consequences

- Owners keep root access without remembering to paste a key, and can hand the key to a technician only after a
  native confirmation.
- A stolen PC with an unlocked session can export the key after the dialog; the keychain's own lock is the protection.
- Losing the keychain loses the admin key (the vault cannot be opened); the server still has the owner's own key, if
  any, and the provider's console. A new key cannot be made for the same server without removing the old files first.
- The handoff needs one console command per older server; the app cannot write root's `authorized_keys` itself.
- Journal access is limited, so logs from before the last restart and the updater's log may be missing.

## Tests

`desktop/internal/remote` (`adminkey_test.go`: vault round trip, keychain identity, never replaced, create via the
fake server's handoff with the Bearer check and SHA-256, Check against an in-process sshd, export with the confirm
refused / accepted and the 0600 file), `desktop/internal/provision` (the admin line in the scripts, the lockdown
check), `server/internal/host` (`diagnostics_test.go`: the routes, 501 without diagnostics, the handoff refuses no
Bearer, non-ed25519 lines, options and extra lines), `server/cmd/vibechat-server` (`diagnostics_test.go`: redaction,
the log ring, the journal / memory fallback, the report ZIP leaks no secret), the Studio's DOM tests for the admin key
and diagnostics cards, and the e2e `TestProvisionE2E` (run 2: the wizard's admin key is ready and Check passes).
