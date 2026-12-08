# ADR 0019: Security hardening after the December 2026 audit

Status: accepted (owner decision of 2026-12-08: "fix P1 and every P2 now"). Changes the key handling of
[ADR 0002](0002-coding-agent-adapters.md) (Cursor bridge, Pi provider keys), the sign-in of the private-browser profile
([ADR 0003](0003-editions.md)) and the preview names of [ADR 0018](0018-public-preview-gateway.md).

## Context

A read-only audit of the private edition at app.buildy.tw and of the sandbox server found:

- **P1.** The Cursor key was in the environment of the `cursor-sdk-bridge` child (`CURSOR_API_KEY`). The SDK starts
  the agent's shell with `bash -ilc` and the bridge's environment, so every agent shell had the key, and the SDK's
  local store (`agent-home/.cursor/projects/*/sdk-agent-store/**/store.db`) kept snapshots of that environment.
- **P2.** Default SDK sandbox backend (Landlock): the agent shell saw the host's PID namespace, and the host added
  `/proc` to its read paths. Pi provider keys came from an `EnvironmentFile=`, so they were in the server's
  environment and the bridge inherited them. The web sign-in had one global limit (5 a minute), no sign-out, no way to
  end other sessions and no second factor; the session cookie from the ticket exchange had no `Secure` flag. The
  unauthenticated `hello` (the edge's `/healthz`) told strangers the version and the instance id. The Studio had no
  Content-Security-Policy. The Studio's own site token lived 365 days and a reissue left the old one active. Previews
  live under the owner's domain (same site as the Studio).

## Decision

1. **The Cursor key travels in the request, never in an environment.** `CreateAgent` / `ResumeAgent` carry it in
   `AgentOptions.apiKey`; `childEnv` sets no `CURSOR_API_KEY` and drops every inherited `CURSOR_*`, `__CURSOR_*` and
   `VIBECHAT_*_KEY`. The live test `TestLiveAgentShellHasNoKey` runs a real agent and checks the shell environment,
   the bridge's `/proc/<pid>/environ`, the state folder and the agent home.
2. **Own PID namespace for the agent shell.** The bridge, the sandbox preflight and the probe run with
   `CURSOR_SANDBOX_LINUX_BACKEND=bubblewrap`: the shell gets a new PID namespace and a fresh `/proc`. `/proc` is no
   longer a read path. `vibechat-server doctor` fails when the shell shares the host's PID namespace or has a key in its
   environment. On the host, `kernel.yama.ptrace_scope=2` (admin-only ptrace) is recommended
   ([hardening](../operations/hardening.md)).
3. **Pi provider keys from credential files.** `internal/credentials` reads `$CREDENTIALS_DIRECTORY/<NAME>` (systemd
   `LoadCredential=`, where the service manager allows it) and `/etc/vibechat/credentials/<NAME>` (0600, owned by the
   service user, folder `root:vibechat` 0750) once at start, into memory. The gateway asks that store
   (`contour.Env.Getenv`); a `VIBECHAT_*_KEY` still found in the environment is moved into memory, removed from the
   environment and reported. `vibechat-server credentials import <envfile>` migrates an old `pi.env`. Both folders
   are hidden from the tool jails. `LoadCredential=` is not the default because the Incus/LXC drop-in
   `zzz-lxc-service.conf` clears it inside containers.
4. **No encryption at rest for the Cursor key, the database URLs and the TOTP secret.** The server must read them
   without a person present (agent runs, restarts, managed sites after a reboot). A wrapping key would sit on the same
   disk, readable by the same user: it protects nothing against root on the container, a snapshot or a backup, which
   are the cases that matter. `systemd-creds` would bind the secret to the host, but it is not available inside these
   LXC containers and the hosts have no TPM. The files stay 0600 in 0700 folders; backups must be encrypted (restic
   does); a leaked snapshot means rotating the keys. Revisit when a host offers a TPM or an external KMS.
5. **Sign-in.** Per-client limit (5 a minute per address, 300 a minute for the server; raised from 30 on 2026-12-09 so a few addresses cannot lock the owner out); `X-Forwarded-For` is believed
   only from `VIBECHAT_TRUSTED_PROXIES` (rightmost untrusted hop). `POST /auth/logout`, `POST /auth/sessions/revoke-all`,
   `GET /auth/status`, and an optional TOTP second factor for the browser form (RFC 6238, SHA-1, 6 digits, 30 s, each
   step once; the secret in `<data>/auth/totp.json` 0600; ten one-time recovery codes kept as SHA-256 hashes; secret
   and codes shown once). Studio: Settings > Security. Every session cookie is `Secure` when the request came over TLS
   (directly or `X-Forwarded-Proto: https`). The desktop app's Bearer + ticket flow is unchanged: the SSH key is its
   second factor.
6. **Headers.** Unauthenticated `GET /runtime/v1/host/hello` on one of the owner's domains answers
   `{"ok":true,"status":"ok"}` only; on a loopback Host (the tunnel) it stays the full hello. The Studio is served with a
   CSP (scripts from the bundle plus the hash of the theme snippet, `connect-src 'self'`, frames only to the preview
   origins, `object-src 'none'`, `base-uri 'none'`, `frame-ancestors 'self'`). The edge adds HSTS with
   `includeSubDomains`.
7. **Tokens.** The Studio's own site token lives 90 days (it is reissued when the site refuses it) and a reissue revokes
   the Studio's older tokens.
8. **Previews on a separate registrable domain** are supported and recommended
   ([preview domain](../operations/preview-domain.md)); the server logs when the suffix shares a site with the Studio.

## Consequences

- A server updated to this release still has whatever the old bridge wrote: delete
  `agent-home/.cursor/projects/*/sdk-agent-store` after the update and rotate the Cursor key.
- A restart still signs everyone out (sessions are in memory). Losing the authenticator and every recovery code means
  removing `<data>/auth/totp.json` as root.
- Releases are still checked with `SHA256SUMS` from the same release, not signed.
- `vibechat-server` still does not enforce the license (ADR 0004).
