# ADR 0013: ui8px in the agent's offline shell, and the CSS in the build fingerprint

Status: accepted (owner approval of 2026-12-06, "do item 3": the two loose ends of the v0.2.22 epic). Amends
[ADR 0011](0011-agent-toolchain.md) (agent toolchain: its "ui8px is not provisioned" and "style-only rebuild keeps the
same fingerprint" limits) and [ADR 0009](0009-build-state.md) (build state); server only, no change to the catalog or
the Studio.

## Context

- The starters' 8+4 class gate is `scripts/ui8px.sh` (`make ui8px`). Without `UI8PX` it clones
  `github.com/ui8kit/ui8px-cli` at the pinned tag (v0.5.0, commit `7e5eb9a`), refuses a tree with another commit, runs
  `npm ci` and `npm run build`, and lints. All of that needs git, npm and the network; the agent's shell has none of
  them (ADR 0011), so the agent could not run the gate its own AGENTS.md asks for. Both scripts already honor
  `UI8PX="node /path/to/dist/index.js"` (word-split, so a command line).
- ui8px 0.5.0 is not on the npm registry (the latest published version is 0.3.0); the starters build the tag.
- The build state's `sourceFingerprint` covered the Rust build inputs only (`.rs`, `.toml`, `Cargo.lock`, `.sql`). A
  style-only edit (`brand.css`, the Tailwind input, `ui8kit.config.json`, a view) ran the CSS step as build #N+1, but
  `upToDate` stayed true the whole time: the fingerprint did not move, so an agent or the Studio could not tell that the
  served CSS was stale until the step ended, and could not tell afterwards which build had its edit.
- In Go projects the fingerprint covers every file, so the stylesheet the CSS step itself writes
  (`resources/assets/ui8kit.css`) was part of it: the step rewrote it during the build, and `upToDate` would read false
  right after a build.

## Decision

### ui8px

1. **The host carries the CLI.** ui8px is a Node CLI without runtime dependencies, so the compiled `dist/` of the pinned
   commit (plus `package.json`, which says `"type": "module"`, and `LICENSE`; 27 KB packed) is embedded in the server
   binary (`server/internal/agenttools/ui8px-0.5.0.tgz`). Nothing is downloaded at run time: no network, no npm, no git,
   no dependency on the registry. Alternatives below.
2. **Pinned and checked like Tailwind.** `agenttools.UI8PXVersion` / `UI8PXCommit` name the release the starters pin.
   `UI8PXTreeSHA256` is a digest over the packed files (path + SHA-256 of each file, in path order). `EnsureUI8PX` unpacks
   into the tools cache (`<cache>/ui8px-0.5.0`, next to `tailwindcss-4.3.5`): regular files and folders only, no path
   that leaves the folder, a size cap, the tree must hash to the pin, a marker is written last, the folder is renamed
   into place atomically, concurrent callers take a lock. A modified archive or a changed file fails the digest and
   nothing is installed.
3. **Reproducible from source.** `go run ./server/cmd/fetch-ui8px -out server/internal/agenttools/ui8px-0.5.0.tgz` clones
   the tag, refuses a tree whose commit is not `UI8PXCommit`, runs `npm ci` and `npm run build` there and packs
   deterministically (sorted, no owners, epoch times); `-check` rebuilds and compares with the pin and with the
   embedded archive. Changing the version means: new tag and commit in `agenttools`, run the tool, update the digest, and
   update `scripts/ui8px.sh` of the starters.
4. **Shown to the agent read-only, with `UI8PX` set.** `agenttools.Agent` unpacks the CLI when needed (cheap, local) and
   adds `UI8PX=node <cache>/ui8px-0.5.0/dist/index.js` to the environment (the form the starters' own script uses; a cache
   path with whitespace gets none, since the script word-splits it) and the folder to the read-only paths of the Cursor
   SDK sandbox (`sandbox.json`) and the Pi jail. It is never writable. The environment is set whether or not a project
   uses it: the bridge keeps the environment it started with.
5. **It runs on the shell's `node`.** The server container has Bun only; `sandbox.EnsureNode` already makes `node` a
   Bun symlink and the sandbox reads that folder. Both runtimes were checked to lint offline in the Landlock sandbox: real
   Node, and Bun under the name `node`.
6. **The agent is told.** For a project with `scripts/ui8px.sh` the host note lists `ui8px 0.5.0 as $UI8PX` (use
   `scripts/ui8px.sh` or `make ui8px`, no clone, no npm; or `$UI8PX lint <paths>`), or says why it is not usable (no
   node in the shell, CLI not unpacked).
7. **`doctor` probes it in the real shell.** The `agent shell` check lints a clean and a violating file with `$UI8PX` in
   the SDK sandbox policy: it reports `ui8px` when both come out right and warns with the reason otherwise (no
   `UI8PX`, no node, cannot lint offline). CI's provision job requires it in the Debian container (Bun as `node`).
   `TestProbeShellLive` and `TestProbeShellLiveProject` (gated by `VIBECHAT_BRIDGE_DIR`, `VIBECHAT_LIVE_PROJECT`) run the
   same, and a starter's own `scripts/ui8px.sh`, in the sandbox.

### Build fingerprint

8. **`StateFingerprint`** (what the build state records as `sourceFingerprint` and the status compares as
   `currentSourceFingerprint`) is the Rust build inputs plus, for a project with a CSS step (`scripts/css.sh`), every CSS
   input (`cssstep.Input`: stylesheets such as `brand.css` and the Tailwind input, `ui8kit.config.json` and other JSON,
   the views and code Tailwind scans). `upToDate` therefore turns false at the edit and true again when the CSS step's
   build (a build number of its own) is ready. The loop's change detector keeps its two separate fingerprints, so a
   style edit still does not rebuild the binary. Vite and Go already fingerprinted every file.
9. **The step's own output is a result, not an input.** `cssstep.Output` reads the script's `OUT=` line
   (`crates/ui/assets/ui8kit.css`, `resources/assets/ui8kit.css`); Rust's style fingerprint and Go's fingerprint leave
   that file out, so a build never makes itself stale. A script without a readable `OUT=` keeps the old behavior.

## Alternatives

- **Download the tag and build on the host (as the starters do):** needs git, npm and the network on every server and a
  second place to keep the pin; a failed download leaves the agent without the gate. Rejected.
- **Download a tarball with a pinned checksum:** GitHub's source tarballs have no `dist/`, and are not byte-stable;
  ui8px is not on the npm registry at 0.5.0. Rejected.
- **A single-file bundle (esbuild):** one more tool in the build for a 240 KB program with no dependencies. Rejected.
- **Recompute the fingerprint at the end of every build:** hides an edit made while the build ran. Rejected; excluding
  the one known output is exact.

## Limits

- The embedded CLI is the starters' pin (v0.5.0). A starter that pins another ui8px keeps its own script's clone and
  build unless it honors `UI8PX` (both current ones do; policy files stay the project's).
- `node` must be on the shell's PATH (Node or Bun as `node`); a desktop Windows setup without it gets the note and a
  doctor warning only on Linux (the agent-shell probe is Linux only).
- `cargo` first builds of a project without a `Cargo.lock` still write the lock during the build, which is an input: its
  first build reads as stale until the next one. `cargo fetch` at install writes it before the first build, so imports
  are not affected.
- A change to `.md` files under the project also counts as a CSS input (Tailwind scans them), as in the style detector.
