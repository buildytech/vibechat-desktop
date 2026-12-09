# Set up the server

`vibechat-server` is the host: a plain `net/http` service (no window) that serves the Studio, the host seam
(`/runtime/v1/*`), the agents and the preview gateway. It runs on **Debian 13 "trixie", x86_64** only. Ubuntu and
other systems are not supported; `vibechat-server doctor` warns on them.

The recommended layout is one unprivileged Incus container per user (`vibechat-owner`), also Debian 13, on a Debian 13
host. The setup wizard builds exactly that.

## Requirements

| | Minimum | Notes |
| --- | --- | --- |
| OS | Debian 13 x86_64, root, systemd | anything else stops the wizard with "not supported" |
| Memory | 2 GiB (the wizard refuses below 1800 MiB) | the container gets 75 % of the host's memory, at most 4 GiB. A 2 GiB host leaves about 1.5 GiB, which is not enough to compile large Go packages: plan **3 GiB or more for the container** for such sites ([troubleshooting](../operations/troubleshooting.md#go-build-killed-out-of-memory)) |
| CPU | 1 | the container gets `min(2, nproc)` CPUs |
| Disk | 18 GiB free on `/var/lib` (20 GiB without swap) | an 18 GiB btrfs pool file holds the container's 15 GiB root disk; a host without swap gets a 2 GiB swap file |
| Rust sites | 4 GiB of memory (or swap) and 5 GiB free disk for the first one | a cold build of a Laravel Rust site peaks at 2.0-2.6 GiB; Cargo runs 1 job below 3 GiB of memory and 2 above (`CARGO_BUILD_JOBS` in the server's environment overrides it). The first Rust project brings the toolchain (~0.8 GiB) and crates (~0.9 GiB), each project its debug (~1.4 GiB) and release (~1.1 GiB) builds: a Rust ZIP import is refused with a clear message below 5 GiB free (3 GiB once Rust is installed). The wizard warns below 4 GiB of memory |
| By hand (option B) | 2 GiB of memory, 10 GiB free disk | more for Rust sites, as above |

## Option A: the setup wizard

On the start screen choose **Set up a new server** and enter the VPS address and the root password. The password lives
only in memory for this run (zeroed afterwards), never in a file, the log or the webview. Over SSH (host key pinned on
first use, strictly afterwards) the app runs twelve steps. Each one is check → apply → check, so a second run skips what
is done (`/var/lib/vibechat-provision/state.json`):

1. **connect**: root over SSH with the password; pin the host key.
2. **preflight**: Debian 13, amd64, root, systemd, memory and disk as above.
3. **incus**: `apt-get install incus`, `incus admin init --minimal` (no network listener: the app never gets the Incus
   API).
4. **container**: bridge `vibechatbr0` (NAT, IPv4 only), profile `vibechat` (`limits.cpu` = `min(2, nproc)`,
   `limits.memory` = 75 % of the host's memory capped at 4 GiB, 15 GiB root disk on the btrfs pool `vibechat`,
   `security.nesting=true`, proxy devices `127.0.0.1:18120` and `127.0.0.1:18121` from the host into the container),
   and the unprivileged `images:debian/13` container `vibechat-owner`. Daily snapshots, kept 7 days.
5. **server**: the release `.deb` and `SHA256SUMS` are downloaded on the host, checked with `sha256sum -c --strict`,
   pushed and installed in the container; Bun (a pinned baseline build) for the user `vibechat`; Go (sha256-pinned)
   into `/opt/vibechat/go`; PostgreSQL for managed mode (`vibechat-server ensure-postgres`: Debian's PostgreSQL 17 on
   the container's localhost, the role `vibechat_admin` with CREATEDB and CREATEROLE and a random password stored in
   `/var/lib/vibechat/secrets/postgres-admin-url`, 0600, never shown).
6. **edition** (optional): the start screen takes the configurator's `edition.json` and asks for the value of every
   key it names (masked and optional: an empty key is skipped; `CURSOR_API_KEY` too when the edition runs the Cursor SDK). The host downloads the pinned Node
   and Pi and pushes them in; `vibechat-server edition apply --keys-stdin` installs Pi, writes the contour and stores
   the keys (0600, [edition.json](../reference/edition-json.md)). Keys travel on stdin only. Without an edition the
   step is skipped and the server runs the Cursor contour.
7. **egress**: the container's outbound allowlist ([below](#outbound-allowlist)), with the edition's provider hosts.
8. **token**: `vibechat-server token new` in the container. The token goes from stdout straight into the app's keychain;
   it is never printed or logged.
9. **tunnel**: the host user `vibechat-tunnel` (no login shell) with only the app key, restricted to
   `restrict,port-forwarding,permitopen="127.0.0.1:18120",permitopen="127.0.0.1:18121"`.
10. **verify**: `vibechat-server doctor`, a new SSH connection as `vibechat-tunnel` with the app key and the pin, hello
   and ticket; snapshot `provisioned`.
11. **lockdown**: a rollback timer is armed first (`systemd-run --on-active=5min`), then
    `/etc/ssh/sshd_config.d/00-vibechat.conf` turns off password login (`PasswordAuthentication no`,
    `KbdInteractiveAuthentication no`, `PermitRootLogin prohibit-password`). The app signs in with its admin key and
    checks that the password is refused; only then is the rollback stopped. Without that confirmation password login
    comes back by itself after 5 minutes.
12. **domain** (optional, [ADR 0028](../adr/0028-domain-https.md)): the start screen's **Domain and HTTPS** fields, a
    preview suffix (wildcard DNS, for example `preview.example.net`), a sites target (`sites.example.net`) and an
    optional Studio name. The step checks that the names already point at this server (otherwise it stops with the
    records to add, nothing changed), installs Caddy on the host (on-demand TLS with the server's `ask`, the preview
    wildcard, the custom-domain catch-all, HTTP to HTTPS; `caddy validate` before every reload), opens 80/443 in the
    lockdown's firewall table in one nft transaction (SSH stays open), and sets `VIBECHAT_PREVIEW_PUBLIC_SUFFIX`,
    `VIBECHAT_SITES_TARGET` and `VIBECHAT_TRUSTED_PROXIES` in a drop-in of the container's `vibechat-server`
    (restarted only when the drop-in changed). Without names the step is skipped.

Before step 1 the wizard makes a separate ed25519 **admin key** for root, one per server, kept in an age vault on the PC
([ADR 0006](../adr/0006-server-admin-key.md)). Settings → Server → Admin key can check or export it. After step 11 the
root password no longer works, by design.

**Apply an edition later.** Settings → Server → **Edition** applies an `edition.json` to the saved server: root with the
admin key, then only the edition, egress and verify steps (no reinstall; projects, sites, the token and the tunnel stay;
the server restarts once). Use it to switch a server to Pi with GigaChat or Cloud.ru, or to enter new keys.
**Domain and HTTPS later.** Settings → Server → **Domain and HTTPS** runs the domain step alone on the saved server
(root with the admin key; projects, sites, the token and the tunnel stay). Run it again after changing a name or once
DNS has caught up; a run with nothing to change changes nothing. Then Project settings → **Domain** appears in the
Studio ([custom domains](../operations/custom-domains.md)).
To change only the Pi providers, use Settings → Agents → Pi → **Providers** instead: add GigaChat, Cloud.ru or another
provider with its key, Test, pick the models, Save, then Apply (the server restarts; nothing is reinstalled).

To raise the container's memory later (applies at once, no restart): `incus config set vibechat-owner limits.memory 3GiB`
on the host.

## Option B: install the package by hand

On a Debian 13 machine or container:

```bash
sudo apt-get install -y ./vibechat-server-linux-amd64.deb
sudo -u vibechat vibechat-server token new     # prints the host token once: copy it into the app
sudo -u vibechat vibechat-server set-key       # the Cursor key from stdin (or later in Studio Settings)
sudo systemctl start vibechat-server
sudo vibechat-server ensure-go                 # only for Go projects; the wizard does this
sudo vibechat-server ensure-postgres           # managed mode: local PostgreSQL + admin role; the wizard does this
```

The package installs into `/usr/lib/vibechat-server` and creates the system user `vibechat`, `vibechat-server.service`,
`vibechat-update.timer` (daily update) and `vibechat-update-now.path` (Update now from Settings). Data lives under
`/var/lib/vibechat`.

Then, in the app, choose **Connect a server**. The screen shows the root commands that create the `vibechat-tunnel`
user and add the app's key with the `permitopen` restriction above. Without the app, a browser can reach the Studio
through a plain tunnel:

```bash
ssh -N -L 18120:127.0.0.1:18120 -L 18121:127.0.0.1:18121 you@server
```

For a browser over HTTPS with a login form instead, see [desktop and web](../concepts/desktop-and-web.md).

## Ports and auth

- `127.0.0.1:18120`: the host seam and the Studio. `127.0.0.1:18121`: the preview gateway,
  `http://<projectId>.preview.localhost:18121/`. Both are loopback only; any other `Host` header gets 421.
  For previews in a remote browser, `--preview-public-suffix` adds `https://<projectId>.<suffix>/` behind your TLS edge;
  use a suffix on a separate registrable domain ([preview domain](../operations/preview-domain.md)).
- `vibechat-server token new` prints a host token once (32 random bytes) and keeps only its SHA-256
  (`/var/lib/vibechat/auth/token.sha256`, 0600). Making a new token invalidates the old one.
- `GET /runtime/v1/host/hello` is the only public route. Everything else needs the token or a session it bought.

## Outbound allowlist

The wizard adds the Incus network ACL `vibechat-egress` on `vibechatbr0`. By default outbound traffic is rejected; only
TCP 443 to the IPv4 addresses of these names is allowed, plus DNS to the bridge's dnsmasq:

- Cursor: `api.cursor.com`, `api2.cursor.sh` … `api5.cursor.sh`, `repo42.cursor.sh`, `agent.api5.cursor.sh`,
  `agentn.api5.cursor.sh`, `agentn.us.api5.cursor.sh`, `agentn.global.api5.cursor.sh`, `authenticate.cursor.sh`,
  `authentication.cursor.sh`, `prod.authentication.cursor.sh`;
- packages: `registry.npmjs.org`, `bun.sh`;
- GitHub (Bun and server updates): `github.com`, `api.github.com`, `codeload.github.com`,
  `objects.githubusercontent.com`, `release-assets.githubusercontent.com`;
- Go: `proxy.golang.org`, `storage.googleapis.com`, `sum.golang.org`, `dl.google.com`;
- Rust: `static.rust-lang.org`, `crates.io`, `index.crates.io`, `static.crates.io`.

A Pi contour adds its provider hosts (`vibechat-server egress-domains` prints them; a `host:port` line opens that
port for that host only, as GigaChat's OAuth on 9443). The host resolves the names every
10 minutes (`vibechat-egress.timer`) and keeps the union with the previous run.

Caveats: the rule is by IP, so another site on the same CDN address is reachable too; wildcard subdomains are not
covered; DNS itself goes out through the host's dnsmasq; IPv6 is off on the bridge. `deb.debian.org` is blocked after
setup, which is why server updates come from GitHub releases.

This allowlist is the container's outer fence. A project's own network mode (closed, allowlist, open) works inside it
([keys and the sandbox](../concepts/security-and-keys.md#network-modes)).

## Next

- [Create the first project](first-project.md)
- [Updates](../operations/updates.md), [backups](../operations/backups.md), [diagnostics](../operations/diagnostics.md)
