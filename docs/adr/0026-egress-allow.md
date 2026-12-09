# ADR 0026: Allow provider hosts in the container's egress from the UI

Status: accepted (BUI-60, 2026-12-09). Builds on the setup wizard's egress step, git accounts
([ADR 0021](0021-git-accounts.md)) and Apply edition ([ADR 0025](0025-edition-apply.md)).

## Context

- The setup wizard puts the VibeChat container behind the Incus ACL `vibechat-egress`: TCP 443 (and, since ADR 0025,
  named ports) only to the addresses of the names in `/etc/vibechat/egress.domains` on the **host**; everything else is
  rejected. `/usr/local/sbin/vibechat-egress` (a timer every 10 minutes) resolves the names and rewrites the ACL.
- GitVerse is not in the default list. On the owner's RU server, adding a GitVerse token failed with
  "GitVerse is not reachable: dial tcp …:443: connect: connection refused"; the owner added `gitverse.ru` and
  `api.gitverse.ru` by hand on the host.
- vibechat-server runs unprivileged inside the container and cannot write host files. ADR 0025 already lets the
  desktop app run steps on the host as root with the app's admin key (pinned host key).
- The Pi providers editor (BUI-59) will need the same confirmation for model provider hosts.

## Decision

1. **The server detects the block and describes it, it never changes egress.** A failed call to a git provider whose
   error is a refused connection, unreachable network or timeout gets, next to `error`, `code: "egress_blocked"` and
   `egress: { hosts, reason }`. `hosts` are allowlist lines (`name` or `name:port`): GitVerse `gitverse.ru`,
   `api.gitverse.ru`; GitHub `github.com`, `api.github.com`; GitLab the instance host (with its port when not 443).
   `reason` is `git:<provider>`. The shape is generic (a host list and a reason) so the providers editor can send
   `provider:<id>` with its own hosts. An HTTP answer from the provider (401, 4xx) is never marked.
2. **The desktop app applies it** (`GET|POST /runtime/v1/desktop/egress`, answered by the app only, never by a server):
   `POST { hosts, reason }` validates every line (a host name or name:port, no IP literal, at most 20), asks the owner
   in a **native OS confirmation** that the page cannot click, then signs in to the host as root with the admin key and
   the pinned host key and runs a fixed script: it appends the lines from stdin to `/etc/vibechat/egress.domains` when
   missing (checked again by the script) and runs `/usr/local/sbin/vibechat-egress`. Lines already present are
   reported as `already`. Without an admin key or pinned host key the answer says so and gives the manual commands.
3. **The Studio** shows "Allow <hosts> in egress" under the error in Settings > Git accounts and Project settings >
   Git. In the desktop app it calls `POST /desktop/egress`; in a browser on the server (404) it shows the commands for
   the host's root shell.
4. **No request file from the container.** A drop file written by the server and picked up by the timer would let a
   compromised container widen its own egress. The desktop path keeps the decision with the owner's PC and the admin
   key; it is the same trust as Apply edition.

## Consequences

- Owners allow GitVerse (or a model provider) without SSH. The allowlist only grows, and only after a native
  confirmation; removing hosts stays a host-side edit.
- Servers set up without the wizard have no `/etc/vibechat/egress.domains`; the script stops with a clear message.
