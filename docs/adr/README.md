# Architecture decision records

Each record keeps the decision as it was taken; later changes are added as dated notes or a new record.

| ADR | Decision | Status |
| --- | --- | --- |
| [0001](0001-import-adapters-and-go-runner.md) | Import adapters, the Go templ runner, core + data layers | accepted |
| [0002](0002-coding-agent-adapters.md) | Coding-agent adapters, contour-based runtime (EU/US = Cursor SDK, RU = Pi) | accepted |
| [0003](0003-editions.md) | Editions, profiles and the cloud (cell) mode | accepted |
| [0004](0004-licenses-security-deploy.md) | Licenses, security levels, configuration layers, deploy through Git, updates | accepted |
| [0005](0005-cargo-runner.md) | Rust projects: the cargo runner, ensure-rust, the build status preview | accepted |
| [0006](0006-server-admin-key.md) | The server admin key (an age vault in the app) and diagnostics without SSH | accepted |
| [0007](0007-on-demand-update.md) | On-demand official server update, without giving the service user root | accepted |
| [0008](0008-editor-file-operations.md) | Editor file operations (create, rename or move, copy, delete) | accepted |
| [0009](0009-build-state.md) | Build state and build.log of the preview | accepted |
| [0010](0010-follow-up-messages.md) | Follow-up messages while the agent works | accepted |
| [0011](0011-agent-toolchain.md) | The agent's offline toolchain and the CSS step of the preview | accepted |
| [0012](0012-preview-data-reset.md) | Reset the preview data | accepted |
| [0013](0013-ui8px-and-css-fingerprint.md) | ui8px in the agent's offline shell, and the CSS in the build fingerprint | accepted |
| [0014](0014-harness.md) | The project harness: one source of agent instructions, three levels, mapped per runtime | superseded |
| [0015](0015-network-and-tools.md) | Network & tools, a project setting | accepted |
| [0016](0016-harness-mapping-without-the-section.md) | Agent instructions without a Harness section | accepted |
| [0017](0017-managed-mode.md) | BuildY managed mode, phase 1 (a project's own PostgreSQL database) | accepted |
| [0018](0018-public-preview-gateway.md) | Public preview gateway for the private-browser profile | accepted |
| [0019](0019-security-hardening.md) | Security hardening after the December 2026 audit | accepted |
| [0020](0020-custom-domains.md) | Custom domains and published sites | accepted |
| [0021](0021-git-accounts.md) | Git accounts and repository binding (push, pull, deploy from branch) | accepted |
| [0022](0022-site-variables.md) | Site variables: `[[NAME]]` macros, `macros.json`, apply and the publish gate | accepted |
| [0023](0023-multi-server.md) | Several saved servers in the desktop app, one connection at a time | accepted |
| [0024](0024-headless-sites.md) | Headless sites (remote admin) and the admin panel switch | accepted |
| [0025](0025-edition-apply.md) | Apply an edition from the desktop app (wizard step, Settings → Server → Edition) | accepted |
| [0026](0026-egress-allow.md) | Allow provider hosts in the container's egress from the UI (desktop app, native confirmation) | accepted |
| [0027](0027-pi-providers-editor.md) | Pi providers editor after install (write-only keys, Test, policy, egress offer, apply by restart) | accepted |
| [0028](0028-domain-https.md) | Domain and HTTPS from the desktop app (DNS check, Caddy on the host, 80/443, server names) | accepted |

The Studio has its own records in [buildytech/studio](https://github.com/buildytech/studio/tree/main/docs/adr), and the
templates in [buildytech/templates](https://github.com/buildytech/templates).

New record: copy the shape of a recent one (title, Status with the date and the decision, Context, Decision,
Consequences), take the next number, and add it to this table.
