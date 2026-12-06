# ADR 0015: Network & tools, a project setting

Status: accepted (owner decision of 2026-12-06: "network access and the tools that download packages or fonts are a
section of their own in the project settings"; the sandbox network is closed by default, and a missing component or
font is a provisioning gap, not something the agent should work around). Amends [ADR 0011](0011-agent-toolchain.md)
(the offline toolchain stays, the "no network" note becomes the project's) and [ADR 0014](0014-harness.md) (the host
notes get a `{{network}}` placeholder).

## Context

- The agent's shell had no network, by design: the Cursor SDK sandbox denies it when no network policy is set, the
  permission hook refuses `curl`, `wget` and the like, and Pi runs in a bubblewrap jail with `--unshare-net`.
- What the agent then hit: `bun add` ends with ConnectionRefused, `curl` is refused by the hook, `ui8kit add input`
  said "Component input not found" (ui8kit ≤ 3.7.1 reported a network failure as a missing item), and fonts such as
  IBM Plex could not be fetched. Without a way to install, the agent hand-wrote kit components or skipped the font.
- Some projects do need network in the shell (an API the code calls while the agent tests it); most need only a few
  installs.

## Decision

1. **One setting per project, kept by the host** (`server/internal/netpolicy`, stored in `network.json` beside
   `state.json`, dropped with the project; `GET`/`PUT /projects/:id/network`, Studio: Project settings → Network &
   tools at `/p/:id/settings/network`):
   - `mode`: `closed` (default), `allowlist` (`hosts`: `registry.npmjs.org`, `*.example.com`; at most 64) or `open`;
   - `tools`: `ui8kit` (`ui8kit add`), `bunAdd` (`bun add` of `packages`: exact names, `@scope/*`, `*`; at most 200),
     `fonts` (`@fontsource` families in `fonts`, `*` = any; at most 100). Default: all three on, no package, any font.
   The setting is read at the start of each run; a change during a run counts from the next one.
2. **Cursor SDK: the SDK's own per-workspace policy.** Before every run the host writes `<work folder>/.cursor/sandbox.json`
   with only a `networkPolicy` (`deny` with the hosts for allowlist, `allow` for open, `deny` for closed) and a marker
   (`$vibechat`, `$mode`). The SDK merges it with the user-level file (`~/.cursor/sandbox.json`), which no longer carries
   any network field (it is shared by every project): a `deny` default anywhere wins, allow lists are joined, no policy
   at all is deny. So the setting extends the existing mechanism and fails closed: without the workspace file the run
   has no network. The file is in `.git/info/exclude`; a repository that tracks `.cursor/sandbox.json` cannot run the
   agent (409, the file would be the agent's to change), and `CheckWorkspace` accepts the file only when it is a regular
   file with exactly the host's keys and a mode that matches its policy. The permission hook lets network commands
   through only when that file opens the network; writes under `.cursor/` stay refused. The doctor and the probes see
   the same policy (`sandbox.ShellPolicy`).
3. **Pi: the jail and the host egress proxy.** `open` drops `--unshare-net` from the outer jail and the nested tool
   shell (`OpenRequest.Network`). `allowlist` keeps `--unshare-net` (the shell has only loopback, so it cannot reach the
   provider gateway or the internet directly). The host runs a small HTTP(S) CONNECT proxy (`server/internal/egressproxy`)
   on a Unix socket bound into the jail at `/tmp/vc-egress` (not the masked gateway folder). The tool-shell wrapper
   starts `vibechat-server --proxy-relay` on `127.0.0.1:19201` inside the nested netns and sets `HTTP_PROXY` /
   `HTTPS_PROXY` to it. The proxy allows only the project's hosts (`Policy.AllowsHost`). The API says `perHostFilter: true`
   for Pi; the host note lists the hosts the same way as for the Cursor SDK.
4. **Install tools run by the host, asked for through a request file.** Before every run the host writes
   `.vibechat/install.sh` (POSIX sh) into the work folder. The agent runs
   `sh .vibechat/install.sh ui8kit add <items>`, `… bun add <pkg>[@<version>]` or `… font <family> [--variable]`. The
   script checks the characters, writes `.vibechat/install/<id>.request.json` (`{"args": [...]}`) and waits up to 15
   minutes for `<id>.code`, then prints `<id>.out` and exits with that code. While the run lasts, the host polls the folder
   every second, checks each request against the setting (`Policy.Command`: tool on, item and package names, package and
   font allowlists, the project has `ui8kit.config.json` / `package.json`), maps it to a fixed argv
   (`bun x ui8kit@3.7.3 add <items> --yes --no-cache`, `bun add …`, `bun add @fontsource[-variable]/<family>`) and runs
   it in the work folder in the tools jail (`runProjectTool`: host network, the Bun cache writable, 10 minutes, output
   capped at 64 KB and redacted). A refused request answers why, exit code 2; a failed tool its output, exit code 1. The
   changed `package.json`, `bun.lock` and kit files are committed with the run as usual (`node_modules` is ignored).
   Why a request file and not a custom tool: it works the same for both runtimes and needs nothing from them (no SDK
   custom tool, which runs in the bridge's JS process and cannot call back into the Go host; no Pi extension; no PATH or
   environment change). The sandbox already lets the agent write its work folder, and the host only acts on requests it
   validates; the agent never chooses the program or its flags. The tools work in every network mode.
5. **One note, one function.** `netpolicy.Note` writes the network part of the host notes: the mode (closed: do not
   retry installs or ask for network, never hand-write a package or registry item), the install commands that are on,
   with the allowlists. The harness notes file has a `{{network}}` placeholder where the old fixed "no network"
   paragraph was; a notes file edited without it gets no network note. The toolchain note (ADR 0011) no longer speaks
   about the network.
6. **ui8kit 3.7.2 / 3.7.3.** The CLI tells a network failure ("Could not reach the registry at … This is a network
   problem, not a missing component.", exit 1) and an HTTP error apart from a 404, and no longer fails or reports "not
   found" when `~/.ui8kit/cache` cannot be written (the tools jail mounts the home read-only).

## Consequences

- Closed stays the default and the agent still gets its components, packages and fonts, through the host, inside the
  limits the person set.
- Allowlist for the Cursor SDK relies on the SDK's own sandbox proxy (`HTTP(S)_PROXY`); Bun and curl honor it, Node's
  `fetch` does not. A live check (v0.2.26, a real Cursor key) confirmed: closed blocks `curl` in the hook; allowlist
  lets `registry.npmjs.org` through (HTTP 200) and returns CONNECT 403 for a host that is not listed; a team-admin
  "unavailable" clamp was not in effect (it would have closed allowlist too). Open mode failed in that check: the
  workspace file had `default: allow`, but the SDK caches the *requested* policy at `CreateAgent` and, when that request
  has no default-allow (a user-level file with no network field, or an agent first created in another mode), a team or
  default deny wins and the shell has no proxy (`curl` fails with DNS "Could not resolve host"). The host now writes the
  run's policy into the shared user-level `~/.cursor/sandbox.json` for the duration of `CreateAgent`, serializes Cursor
  creates so concurrent runs cannot clobber that file, restores the file afterwards (so a later allowlist run is not
  opened by `shouldPreserveAllowAllNetwork`), and does not resume an agent when switching into open mode.
- Pi allowlist uses the host egress proxy above (not the Cursor SDK proxy: the SDK overwrites `HTTP_PROXY` for its own
  shells). Direct egress from the tool shell stays blocked by `--unshare-net`.
- An install runs third-party code only as far as Bun does (lifecycle scripts of trusted dependencies), on the host
  side but in the tools jail (writes only to the work folder and the Bun cache). That is why packages need an allowlist
  and `*` is an explicit choice.
