# Changelog

Release notes live in [`docs/releases`](docs/releases), one file per version; the GitHub release text is
taken from them. Newest first.

- [0.3.1](docs/releases/v0.3.1.md): Legacy `vibechat-server` detection on port `18120` (`/runtime/v1/host/hello` probe), in-place SSH server upgrade directly from the start window (`/v1/desktop/upgrade`, stops legacy `vibechat-server.service`, installs latest `buildytech/factory` release, refreshes host token), and `third_party/studio` updated to `800a8a7a`.
- [0.3.0](docs/releases/v0.3.0.md): Thin desktop client over the `buildytech/factory` Execution Plane (`/v1/*` + SSE) with `third_party/studio` updated to `01fdda96` (`VerifyPanel`, `verify.*` SSE events, `/v1/*` routes) and declarative `toolchains.manifest.json` pins.
- [0.2.47](docs/releases/v0.2.47.md): Pi providers editor after install (Settings → Agents → Pi → Providers): GigaChat, Cloud.ru, OpenRouter, xAI, Custom; write-only keys, Test with model picks, egress offer, contour policy, Apply by restart; Domain and HTTPS from the desktop app (setup step and Settings → Server → Domain and HTTPS: DNS check, Caddy with on-demand TLS on the host, ports 80/443, the server's names).
- [0.2.46](docs/releases/v0.2.46.md): Editions from the desktop app: an Edition step in the setup wizard and Settings → Server → Edition (Pi, Sber GigaChat or Cloud.ru, keys to 0600 secret storage, egress by port), no reinstall; Allow a blocked git provider in egress; Git accounts no longer stuck on Loading.
- [0.2.45](docs/releases/v0.2.45.md): Headless sites (no embedded /admin, remote admin over /api/v1) built from the template's mode, with 409 guards before the build, and an admin panel switch for full sites.
- [0.2.44](docs/releases/v0.2.44.md): Several servers in the desktop app: File → Add server / Switch server, one connection at a time, a token, host key pin and local port per server; on by default, a switch turns it off.
- [0.2.43](docs/releases/v0.2.43.md): Site variables ([[NAME]] macros); managed mode (PostgreSQL) on new servers; security: Go 1.27.4 builds, sign-in limit, www certificate checks; sites wake on a token request; 127.0.0.1 MCP address; Studio backlog.
- [0.2.42](docs/releases/v0.2.42.md): Git fix: exact GitHub no-reply author address; allowlist and GitVerse notes.
- [0.2.41](docs/releases/v0.2.41.md): Git accounts by token (GitHub, GitVerse, GitLab): push, fast-forward pull and deploy from a branch.
- [0.2.40](docs/releases/v0.2.40.md): Custom domains: a project's own domain (CNAME or A, TXT check) serves its published production site, with certificates on demand.
- [0.2.39](docs/releases/v0.2.39.md): One MCP contract for both managed starters (buildytech/mcp), a recommended token preset, and the content editor for every kind of entry.
- [0.2.38](docs/releases/v0.2.38.md): MCP clients on the desktop reach a managed site's `/mcp` through the local preview name.
- [0.2.37](docs/releases/v0.2.37.md): Security release: no Cursor key in the agent's shell, its own PID namespace, provider keys out of the environment, sign-out and two-factor sign-in.
- [0.2.36](docs/releases/v0.2.36.md): A managed site's first request after a restart waits for the site instead of failing.
- [0.2.35](docs/releases/v0.2.35.md): Managed sites come back by themselves after a server restart or update.
- [0.2.34](docs/releases/v0.2.34.md): Managed mode for the Rust starter (read API and tokens).
- [0.2.33](docs/releases/v0.2.33.md): Back up, export, import and reset the data of a managed site.
- [0.2.32](docs/releases/v0.2.32.md): A map of a managed site: its routes, pages, posts and how they link.
- [0.2.31](docs/releases/v0.2.31.md): Cursor's Open network mode works, and agent replies read as separate paragraphs.
- [0.2.30](docs/releases/v0.2.30.md): Managed sites get API tokens, an MCP endpoint and a content editor in Studio.
- [0.2.29](docs/releases/v0.2.29.md): Previews of the private-browser edition open from any browser at `https://<projectId>.<suffix>/`.
- [0.2.28](docs/releases/v0.2.28.md): Network fixes for the agents, `make` in the agent's shell, and two managed-mode fixes.
- [0.2.27](docs/releases/v0.2.27.md): Managed mode, phase 1: on a server with a PostgreSQL cluster, a project on the Go Laravel starter can move from its SQLite file to its own PostgreSQL database …
- [0.2.26](docs/releases/v0.2.26.md): The Harness tab is gone. The mapping that actually reaches the agent stays: host notes in the project tree, rules for Pi, AGENTS.md over CLAUDE.md, and no …
- [0.2.25](docs/releases/v0.2.25.md): The project's Network & tools setting, the host's ui8kit CLI 3.7.3, and three Harness fixes after 0.2.24.
- [0.2.24](docs/releases/v0.2.24.md): The project's Harness section: every file that tells the agent what to do, in one place, at a level you choose, and the same instructions for the Cursor SDK …
- [0.2.23](docs/releases/v0.2.23.md): The agent's offline shell now has the ui8px gate, and the preview's build state notices a style-only change. Two loose ends of 0.2.22.
- [0.2.22](docs/releases/v0.2.22.md): The preview reports whether a change was built, you can send a message while the agent works, preview data can be reset and restored, and the agent's shell has …
- [0.2.21](docs/releases/v0.2.21.md): The Studio editor can now create, rename, copy and delete files in the project. Exporting the admin key on Windows works again.
- [0.2.20](docs/releases/v0.2.20.md): A Rust (Cargo) preview no longer pretends to be a frame: it opens in its own window, with an honest build status, and the agent is told what that means. The …
- [0.2.19](docs/releases/v0.2.19.md): Settings > Server can update the server now, through the same official-release installer the daily timer uses, without giving the service user or the agents …
- [0.2.18](docs/releases/v0.2.18.md): Rust previews load their CSS and the admin sign-in works: a Cargo app is shown at the origin the browser opened, in a new window. Settings > Agents can search …
- [0.2.17](docs/releases/v0.2.17.md): The preview of a Rust site (and any app that emits absolute asset URLs) now loads its stylesheet through the preview gateway.
- [0.2.16](docs/releases/v0.2.16.md): Rust projects: import a Cargo project as a ZIP into an Empty project, chat with the agent, watch it build in the preview.
- [0.2.15](docs/releases/v0.2.15.md): Settings > Agents: the server now decides which agents a user can run, and a private edition can be deployed with `control-plane deploy`.
- [0.2.14](docs/releases/v0.2.14.md): - **Sites with their own sign-in now work in the preview.** The preview proxy removed every `Cookie` header from requests to the project's dev server, so a …
- [0.2.13](docs/releases/v0.2.13.md): Cloud.ru GigaChat-4 for the Pi contour, and a contour can now offer models of several providers, the first one being the default.
- [0.2.12](docs/releases/v0.2.12.md): A second coding agent for the Russian contour: Pi with a model provider you choose, in a jail with no secrets and no network for its shell. Cursor stays the …
- [0.2.11](docs/releases/v0.2.11.md): Settings with sections, light and dark themes, skins; File → Settings works again; an empty project opens the Editor.
- [0.2.10](docs/releases/v0.2.10.md): The Go templ preview shows in the Studio frame; syntax highlighting; calmer waits.
- [0.2.9](docs/releases/v0.2.9.md): Go templ projects on a server behind the egress allowlist: module downloads work.
- [0.2.8](docs/releases/v0.2.8.md): Go templ projects: a new Go template and Import ZIP of BuildY Chat's templ export, built and previewed on the server.
- [0.2.7](docs/releases/v0.2.7.md): Import ZIP into an empty project, svelte or react only.
- [0.2.6](docs/releases/v0.2.6.md): Project tools are isolated from secrets; host limits, firewall and snapshots.
- [0.2.5](docs/releases/v0.2.5.md): Real wizard substeps and start screens.
