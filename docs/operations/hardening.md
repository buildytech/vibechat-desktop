# Hardening a server

What to set on a server beyond the package defaults, and what was decided against. Background:
[security and keys](../concepts/security-and-keys.md), [ADR 0019](../adr/0019-security-hardening.md).

## Pi provider keys: credential files

Provider keys (`VIBECHAT_<NAME>_KEY`) are read once at start from files, one per key, and kept in memory only:

```sh
sudo install -d -o root -g vibechat -m 0750 /etc/vibechat/credentials
# from an old EnvironmentFile (prints names only):
sudo vibechat-server credentials import /etc/vibechat/pi.env
# or one key from stdin:
sudo sh -c 'umask 077; cat > /etc/vibechat/credentials/VIBECHAT_OPENROUTER_KEY' && \
  sudo chown vibechat:vibechat /etc/vibechat/credentials/VIBECHAT_OPENROUTER_KEY
sudo vibechat-server credentials list
```

Then remove the `EnvironmentFile=` drop-in that loaded the old file, delete that file, `systemctl daemon-reload` and
restart. A file readable by group or others is refused (the start log says which). A key left in the environment
still works, is removed from the environment at start and is logged as "came from the environment".

`LoadCredential=` works too where systemd allows it (the server reads `$CREDENTIALS_DIRECTORY`); inside Incus/LXC
containers the `zzz-lxc-service.conf` drop-in clears it, so the folder above is the default there.

## Host: ptrace

On the host (and in containers whose kernel settings you control), allow ptrace for root only:

```sh
echo 'kernel.yama.ptrace_scope = 2' | sudo tee /etc/sysctl.d/60-ptrace.conf
sudo sysctl --system
```

No reboot needed. Debuggers then need root. The agent shell already runs in its own PID namespace.

## Browser sign-in

For a server behind the owner's TLS edge (`VIBECHAT_BROWSER_LOGIN=1`):

- `VIBECHAT_TRUSTED_PROXIES`: addresses of the edge, so the sign-in limit counts the real client from
  `X-Forwarded-For`. Behind a local forwarder (socket-proxyd) the peer is `127.0.0.1`. Without it every attempt counts
  against the edge's address (then 5 a minute for everyone).
- Studio → Settings → Security: sign out, sign out everywhere, and two-factor sign-in (TOTP). Save the recovery codes
  when they are shown; they are not shown again. Lost the phone and every code: `sudo rm /var/lib/vibechat/auth/totp.json`
  and restart.
- The edge sends HSTS; add `includeSubDomains` once every name under the Studio's domain is HTTPS:
  `Strict-Transport-Security "max-age=31536000; includeSubDomains"`. Validate and reload Caddy without a restart:
  `caddy validate --config /etc/caddy/Caddyfile && systemctl reload caddy`.

## Previews on their own domain

Put the preview suffix on a registrable domain other than the Studio's, so project code on a preview is cross-site to
the Studio. See [preview domain](preview-domain.md).

## After a key may have leaked

1. Update the server (the Cursor key no longer reaches the agent's environment from 0.2.37 on).
2. Delete what the old bridge stored: `<data>/agent-home/.cursor/projects/*/sdk-agent-store` (keep a root-only copy
   if you need the history).
3. Rotate the Cursor key at cursor.com and store the new one (`vibechat-server set-key` or Settings → Models and keys).
4. Rotate provider keys the same way if they were in the bridge's environment (servers with both runtimes before
   0.2.37).

## Not done on purpose: encryption at rest

The Cursor key, the database URLs and the TOTP secret are plain 0600 files. Encrypting them would need a key the
server can read at any time without a person present; that key would sit on the same disk and be readable by the same
user, so it would not help against the cases that matter (root on the container, a copy of a snapshot or a backup).
`systemd-creds` could bind secrets to the host, but it is not usable inside LXC containers and the hosts have no TPM.
Instead: encrypted off-site backups ([backups](backups.md)), snapshots kept on the host only, and key rotation when a
snapshot or backup leaves your control.
