# ADR 0005: Rust projects: the cargo runner, ensure-rust, the build status preview

Status: accepted (owner decision of 2026-12-04, BUI-14). Builds on [ADR 0001](0001-import-adapters-and-go-runner.md)
(import adapters, the Go templ runner). Server only: no configurator, catalog (buildytech/templates) or edition change.

## Context

Owners want to bring Rust web projects (first of all [fastyrusty/starter](https://github.com/fastyrusty/starter),
Laravel Rust + MiniJinja + SQLite) into VibeChat the way they bring a UI8Kit or Go templ project: export a ZIP, import
it into an Empty project, chat with the agent, watch the preview. Rust differs from Go in three ways that shape the
design: the first build of a real project compiles hundreds of crates (minutes on a small server), the toolchain is
large (about 600 MB) and most projects build C code (bundled SQLite) and link with the system C compiler.

## Decision

### 1. A generic `cargo` runner, a hidden `rust` profile

- The server has a built-in runner `cargo` (`server/templates.go`): install `cargo fetch` (host side, with network,
  into the shared Cargo cache), dev `vibechat-server cargo-dev --port {port}`, build `cargo build --release`. It assumes
  nothing about the framework: any Cargo project whose default binary serves HTTP on `$PORT` works.
- The profile `rust` is built in and **hidden**: not in the template picker, refused by `POST /projects`, reached only
  by importing a ZIP into an Empty project. The catalog (buildytech/templates) is unchanged.
- The import adapter `rust` (`server/internal/host/import_rust.go`) takes a ZIP with `Cargo.toml` at the root and no
  `go.mod`. A UI8Kit config next to `Cargo.toml` (fastyrusty/starter ships `ui8kit.config.json` / `ui8kit.lock.json`)
  stays with this adapter: `Cargo.toml` wins over the Vite heuristics. A root `go.mod` still belongs to the templ
  adapter. It refuses a `target/` folder in the ZIP and a `rust-version` newer than the server's pinned Rust; it adds
  `target/` to `.gitignore`. Verify is `cargo build` (the debug profile, the one the preview runs, so the first preview
  starts from a warm `target/`), then the project's own `bun run verify` when it also has a `package.json` with one; no
  `package.json` is not an error. A Cargo import gets 30 minutes instead of 10 (toolchain on first use plus a cold
  build).
- The project archive leaves out `target/` of a Cargo project; a change of `Cargo.toml` / `Cargo.lock` landed by the
  agent reinstalls (`cargo fetch`) like `package.json` does.

### 2. The toolchain: `ensure-rust`, lazy

- `internal/rustpin` pins rustup-init 1.29.3 (size and SHA-256 per architecture, from static.rust-lang.org) and the
  toolchain **1.100.1**, profile `minimal` plus `rustfmt` and `clippy` (the agent formats and lints).
- `server/internal/rustinstall` installs it into a staging rustup home, checks that `rustc --version` reports the pin,
  and swaps it in; concurrent callers wait on one lock. The server installs it **lazily**, the first time a Rust project
  installs, into the service user's Rust cache (`~/.cache/vibechat-rust/toolchain`; `VIBECHAT_RUST_CACHE` overrides).
  `sudo vibechat-server ensure-rust` installs it ahead of time into `/opt/vibechat/rust`, which wins when present.
- The toolchain's own `bin` is on `PATH`; the rustup proxies are not used, so a project's `rust-toolchain.toml` is
  ignored (the equivalent of `GOTOOLCHAIN=local`): the pinned toolchain must be new enough (checked at import by
  `rust-version`).
- **The C compiler is not lazy.** The service runs as `vibechat` under `ProtectSystem=full` and cannot run apt; the
  package's postinstall cannot either (dpkg holds the apt lock). So: the `.deb` recommends `gcc` and `libc6-dev` (a
  fresh `apt install` pulls them in), the desktop wizard installs them in the container, `sudo vibechat-server
  ensure-rust` installs them when missing (an update by `dpkg -i` does not pull recommends), and a Rust project on a
  server without `cc` fails its install with that command in the message. `vibechat-server doctor` reports both.

### 3. Egress

The allowlist gets `static.rust-lang.org` (rustup-init and the toolchain), `crates.io`, `index.crates.io` (the sparse
index) and `static.crates.io` (crate downloads) (`internal/rustpin.Domains`, the wizard's `DefaultDomains`).

### 4. Caches and the sandboxes

- One shared `CARGO_HOME` per server user (`<rust cache>/cargo`: registry index and crate sources), one `target/` per
  project (inside the project, ignored by git and the archive). Cargo builds take the server-wide build lock (the same
  `golock` file lock in `CARGO_HOME`), so two projects never compile at once on a small server.
- Project tools (install, verify, the dev loop) run in the tools jail: the toolchain roots read-only (`Profile.ReadOnly`,
  the data dir stays hidden), `CARGO_HOME` writable, `CARGO_*` set explicitly (the jail's environment is an allowlist).
- The coding agent runs cargo **offline**: the server's environment carries `CARGO_HOME`, `CARGO_NET_OFFLINE=true` and
  the toolchain on `PATH` (the Cursor SDK bridge inherits it; the Pi jail gets them in its spec), and the toolchain and
  `CARGO_HOME` are read-only paths of the agent sandbox. `cargo build`, `test`, `fmt` and `clippy` work against the
  crates the host fetched; a new dependency is fetched by the host after the run lands (`Cargo.toml` changed).

### 5. The preview while compiling

`vibechat-server cargo-dev` (`server/internal/cargodev`) holds the preview port itself while it builds: 503 with a
small page that shows the current `Compiling ...` step, the crate count and the elapsed time, and reloads itself when
the build is over; after a failed first build, 500 with the end of the log (refreshed every 5 s). It then runs the site
with `cargo run` and `PORT`, `HOST=127.0.0.1`, `APP_ENV=local`, `APP_DEBUG=true`, and waits for `/healthz` or `/`.
It polls the build inputs (`*.rs`, `*.toml`, `Cargo.lock`, `*.sql`; not `target/`, `.git`, templates or assets) and
rebuilds on change; a failed rebuild keeps the previous site running.

Origin and security (v0.2.18). Every preview already has its own origin without a path prefix
(`<projectId>.preview.localhost:<port>`, app served from `/`). For a Cargo project (`Profile.PublicOrigin`) the proxy
forwards the origin the browser opened: `X-Forwarded-Host`, `X-Forwarded-Proto` (a TLS reverse proxy in front of the
gateway wins) and `X-Forwarded-For`; `Host` stays the loopback dev server. `Origin`, the app's cookies and its own
`X-Frame-Options` / CSP pass through unchanged (the proxy strips frame headers only for dev servers shown in the
Studio iframe, like Vite). The site starts with `APP_URL=<preview origin>` and `TRUSTED_PROXIES=127.0.0.1` (the
exact peer, never `*`), so Laravel Rust builds `vendor_asset()` URLs (`/vendor/ui/ui.css`) from the browser's host
and accepts the forwarded headers only from the proxy. No `ASSET_URL` (no prefix). A starter that emits root-relative
asset URLs works the same.

Consequence: the Studio window and the preview are cross-site (desktop: `127.0.0.1:<port>` vs
`<id>.preview.localhost:<port>`), so the app's `SameSite=Lax` session and CSRF cookies are not sent in the iframe and
`X-Frame-Options: SAMEORIGIN` blocks it. The preview of a Cargo app opens in its own window (Preview toolbar, "open
in a new window"), where `/admin` sign-in holds its session and POSTs pass CSRF (419 only without a token).

Outside the frame, honestly (v0.2.20). The Studio used to mount the iframe anyway and show "refused to connect", and
the agent could not tell that from a dead site. Now:

- The host marks the project and its status (`public_origin` / `publicOrigin`, additive) and the Studio does not mount
  the iframe: the Preview panel shows a card (why it is not framed, the build state, "Open in new window"; one named
  window per project, brought to the front on later clicks). Studio ADR 0006 addendum.
- "Running" and "ready" were wrong for a Cargo preview: the build status page holds the dev port and answers HTTP from the
  first second, so the first poll said ready during a cold build. For a PublicOrigin project the preview manager asks
  the cargo-dev status (`/.vibechat/build-status`: building, failed, step, crates compiled, the end of the log) and
  reports `build.state` building | ready | failed; building is `starting`, not ready, and the ready wait is not spent
  while a build runs.
- The agent: a short host note in front of its prompt (the stored message stays what the user typed) says the preview
  runs through cargo-dev, opens in its own window, a framed "refused to connect" is expected, and not to inspect the
  server binary; and two read-only files in its work folder, refreshed every 3 s while a run goes on:
  `.vibechat/preview-status.json` (state, step, error) and `.vibechat/preview.log` (the last 150 lines of the build and
  site output). Secrets are masked first (`redact`: values of password/token/secret/key/cookie/session names, Bearer
  tokens, preview grants, `base64:` keys, long opaque tokens). The files are written with `os.Root` (the agent owns the
  folder; a link planted as `.vibechat` or inside it is replaced, never followed), kept out of git through
  `.git/info/exclude`, out of the file tree, and out of the rebuild fingerprint. The jail is unchanged: no ports, no
  host files, no preview API.
- While a ZIP import is open, `GET /projects/:id/status` carries `setup` (toolchain, fetch, build, the last output line,
  crates compiled so far) and the import wait shows it instead of a bare spinner.

Addendum (ADR 0009): the files above now also carry the build state machine (`build.phase`, the built revision, start and
finish times, the error), `heartbeatAt` replaces `updatedAt` as the heartbeat (the old field stays), `build.log` holds the
compiler output, and every project with a dev server gets them, not only Cargo ones.

### 6. Templates from disk, no rebuild

Laravel Rust's `embed!` reads the files from the source folder when `APP_DEBUG` is on (owner confirmed for MiniJinja),
so a template or asset edit shows on reload without a rebuild; `cargo-dev` does not watch those files. A release
build embeds them.

### 7. SQLite

Rust projects use SQLite through `rusqlite` with the `bundled` feature (or `libsqlite3-sys` bundled under sqlx): one
binary, no system libsqlite3, the C compiler above builds it. No server package for SQLite.

## Measured (fastyrusty/starter 236780e, laravel-rust 0.2.0; 8 vCPU box, fast network)

| Step | Time |
| --- | --- |
| Lazy toolchain install (rustup-init + minimal + rustfmt + clippy) | 7 s |
| `cargo fetch` (cold registry) | 3 s |
| Import verify, cold `cargo build` (debug) | 32 s (import request 42 s in total) |
| Preview from an empty `target/`: status page / site 200 | 0.07 s / 34 s |
| Rust edit to new page through the gateway | 2.6 s |
| Template edit to new page (no rebuild, same process) | under 0.1 s |

Reported on the owner's server (v0.2.19, 2 vCPU, 4 GiB, starter ed93d7d, the lazy toolchain in the data folder, crates through
the egress allowlist): the first start took about 8 minutes, not the "up to a minute" the wait hint said; that is the same
steps as the table, several times slower. The hint now says several minutes, 5 to 10 on 2 vCPU (the split of the 8 minutes
was not measured on that server).

Sizes: toolchain 624 MB, `CARGO_HOME` 602 MB (shared), `target/` 1.3 to 1.6 GB per project. On the wizard's container
(2 vCPU, 4 GiB) expect the cold build to be several times slower.

## Gaps

- No Rust template in the catalog and no "new Rust project" button (out of scope: import only).
- The deploy-to-domain path does not build Cargo projects yet (out of scope).
- `target/` is per project and large; nothing prunes it yet (a 15 GiB container fits a handful of Rust projects).
- The agent cannot add a crate during a run (offline); it lands, the host fetches, the next build has it.
- `static.crates.io` is a CDN: the IP-pinned allowlist has the same rotation caveat as the other CDN hosts.
