# ADR 0011: The agent's offline toolchain and the CSS step of the preview

Status: accepted (owner approval of 2026-12-06, epic item 2 from the session audit of 2026-12-05); amended by
[ADR 0013](0013-ui8px-and-css-fingerprint.md) (ui8px in the agent's shell, CSS in the build fingerprint). Extends
[ADR 0005](0005-cargo-runner.md) (Rust projects) and [ADR 0009](0009-build-state.md) (build state); server only, no
change to the catalog or the Studio.

## Context

In the owner's session on the corporate preset the agent spent about 15 steps hunting for tools and then asked for
network escalations (refused: a local SDK run cannot ask for approval). Its shell had no working `cargo`, no `make`
(exit 127), no `rg`, and an unreadable HOME. It edited `crates/ui/styles/brand.css`, but nothing rebuilt the
committed `crates/ui/assets/ui8kit.css` that the binary embeds, so the preview kept the old styles.

What the reproduction on the box showed (Cursor SDK bridge 1.2.0, its `cursorsandbox` Landlock helper):

- The SDK builds the shell policy from the private home's `.cursor/sandbox.json` plus a fixed read list
  (`/usr/bin`, `/usr/lib`, `/usr/local/*`, a few toolchain folders in HOME, its bundled `rg`). `/usr/include` is not
  in it, so every build script that compiles C (cc-rs: `ring`, bundled SQLite) failed with
  `stdc-predef.h: Permission denied`: `cargo` existed but could not build the starter.
- `sandbox.json` was written once when the server started. Rust is installed lazily with the first Cargo project,
  so its folders were never readable to the agent of that server process.
- `make` and `ripgrep` were not installed in the server container, and the SDK's bundled `rg` was not on PATH.
- `scripts/css.sh` of both starters downloads Tailwind from GitHub unless `TAILWIND` points at a binary; the agent's
  shell has no network.

## Decision

1. **One toolchain description for every agent runtime** (`server/internal/agenttools`). `agenttools.Current()`
   answers, per run: the read-only paths (C headers, the pinned Rust toolchain, `CARGO_HOME`, the Tailwind binary, the
   pinned Go and its module cache), the writable paths (a shared agent `CARGO_TARGET_DIR` under the Rust cache and an
   agent `GOCACHE`), and the environment: `CARGO_HOME`, `CARGO_NET_OFFLINE=true`, `CARGO_TARGET_DIR`, `TAILWIND`,
   `TAILWIND_VERSION`, and for Go `GOPROXY=off`, `GOFLAGS=-mod=mod`, `GOTOOLCHAIN=local`, `GOMODCACHE`, `GOCACHE`.
   - Cursor SDK: the runner rewrites `sandbox.json` before every run (`additionalReadPaths` and the new
     `additionalReadwritePaths`), so a toolchain installed after start is visible on the next message. The bridge
     process gets the environment (and `CURSOR_RIPGREP_PATH`, which makes the SDK put its `rg` first on PATH)
     through `bridge.StartOptions.Extra`; HOME and other `CURSOR_*` variables cannot be overridden that way.
   - Pi: the same paths and environment go into its bwrap jail (`isolate.Command` ReadOnly / Writable / Env).
   - Nothing is writable except the workspace, the scratch TMPDIR and the two build caches. `CARGO_HOME`, the
     toolchains and Tailwind stay read-only; the network stays off.
2. **Provisioning on the host, with network, before the agent needs it.**
   - Tailwind 4.3.5 (the starters' pin) is downloaded at install of a Cargo or Go project that has `scripts/css.sh`
     into the tools cache (`VIBECHAT_TOOLS_CACHE`, default `~/.cache/vibechat-tools`, i.e.
     `/var/lib/vibechat/.cache/vibechat-tools` on a server), checked against the release's SHA256 for the OS and
     architecture, renamed into place atomically. A failed download does not fail the install: `css.sh` then keeps
     the committed CSS and the build log says why.
   - Crates come from `cargo fetch` at install (ADR 0005), Go modules from the host's `go mod download`; the agent
     builds offline against those caches.
   - `make` and `ripgrep`: the setup wizard installs them with the container packages, the `.deb` depends on `make`
     and recommends `ripgrep`, official updates install the package with `apt-get` so `make` is pulled, and
     `ensure-rust` (root) installs missing ones as a warning. It never runs apt inside the package's postinstall
     (dpkg holds the lock).
3. **The CSS step runs before the build** (`server/internal/cssstep`). `cargo-dev` and `go-dev` run
   `bash scripts/css.sh` (with `TAILWIND` from the jail) before `cargo build` / `go build` when the project has the
   script. A style-only change (a stylesheet or any file Tailwind scans; `storage/` and build output do not count)
   while the site runs re-runs only the CSS step: the starters serve assets from disk in debug with a content hash in
   the URL, so no restart is needed. The step is a build in the build state (ADR 0009): `step` is
   `css: bash scripts/css.sh`, its output is in `build.log`. A failing step fails the build, except on the first start
   where the committed CSS is served with a warning.
4. **Baselines after the build.** The change detectors take their baseline after a build, so what the build writes
   itself (the CSS, `Cargo.lock` on a first build) does not trigger a second build. This also fixes the spurious
   second `cargo build` of a fresh import.
5. **The agent is told, not left to search.** The host note in front of the prompt of a Cargo, Go or CSS-step project
   lists what is on PATH, says the shell is offline and must not ask for network, names the checks to run (`make
   check` / `cargo check` / `go vet`), and for a Go project names the build and start commands of the detected layout
   (`cmd/site/main.go` present: `go build -o site ./cmd/site` and `site dev --http`, PocketBase data in
   `.vibechat/pb_data`; otherwise a root `main.go` as in fastygo/laravel-starter: `go build -o site .` and
   `go run . dev --preset <preset> --port <port>`, SQLite in `storage/app`). It warns against piping gate scripts
   without `pipefail`, and says that the host runs the CSS step before every preview build while the agent should run
   `scripts/css.sh` itself and keep the regenerated CSS. `vibechat-server doctor` still probes tools in the shell, not
   a project's layout.
6. **`vibechat-server doctor` probes the real shell.** The new `agent shell` check runs a script in the bundled
   `cursorsandbox` with the policy the SDK would build (`sandbox.ShellPolicy` mirrors SDK 1.2.0's policy builder) and
   reports network, `make`, `rg`, `cargo`, `CARGO_HOME`, Tailwind, Go and the C headers. CI's provision job greps it.

## Alternatives

- **Per-project `CARGO_TARGET_DIR`**: impossible with one bridge process per server (its environment is shared), and a
  second target folder per project doubles the disk on a small server. The shared folder is locked by Cargo; the
  preview's own `target/` is never exposed to the agent.
- **A host "run checks" tool instead of tools in the shell**: the SDK has no host tool hook in 1.2.0; the shell is what
  the agent uses anyway.
- **Opening the network for `css.sh`**: rejected by the two-layer rules (the agent's shell never gets network).

## Limits

- ~~ui8px is not provisioned~~ (amended in 0.2.23): the host carries the pinned CLI and sets `UI8PX`, see ADR 0013.
- A plain ZIP of fastyrusty/starter carries `ui8kit.config.json` (framework `minijinja`) and is refused by the import;
  it imports as Rust with a `buildy.pack.v1` manifest (`"framework":"rust"`). A MiniJinja adapter is separate work.
- ~~The build state's `sourceFingerprint` covers the build inputs only~~ (amended in 0.2.23): it now includes the CSS
  inputs of a project with a CSS step, so `upToDate` flips on a style-only edit, see ADR 0013. An edit saved during a
  build is picked up with the next change.
- Real-server checks (the Debian container from the wizard, the `.deb`, a keyed SDK run, the owner's 2 vCPU timings)
  are not covered by the box test; `doctor` reports them on the server.
