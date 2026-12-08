# Your first project

Studio has two ways to start a project: a template, or an empty project that you fill by importing a ZIP. Each project
is a git repository (`main`) under `/var/lib/vibechat/projects` on the server.

## From a template

**New project** offers the templates of the pinned [buildytech/templates](https://github.com/buildytech/templates)
manifest (`templates.json`):

| Template | Stack | Runner |
| --- | --- | --- |
| `svelte` | Vite, Svelte 5, Tailwind 4, UI8Kit, Bun | `vite-bun` |
| `react` | Vite, React 19, Tailwind 4, UI8Kit, Bun | `vite-bun` |
| `templ` | Go, templ, PocketBase, Tailwind 4, UI8Kit (fastygo/starter) | `go-templ` |
| `empty` | a project with no files, for an import | `none` |

The server also has two hidden profiles that are reachable by import only: `go` (a Go site with `main.go` at the
root, such as fastygo/laravel-starter) and `rust` (Cargo). The `templ` and `go` templates need Go on the server
(`sudo vibechat-server ensure-go`; the wizard installs it). Rust is installed the first time a Rust project needs it.

## Import a ZIP

Create an **Empty** project, then choose **Import ZIP**. The project must have no files except `.git` (otherwise the
answer is 409). A single wrapping folder (`site/…`) is stripped.

**Which adapter takes the ZIP.** If the ZIP has a `manifest.json` in the `buildy.pack.v1` format, its `framework`
decides. Otherwise the checks run in this order:

| Adapter | Recognised by | Must have | Runner |
| --- | --- | --- | --- |
| `rust` | `Cargo.toml` at the root | sources only, **no `target/`**; `rust-version` not newer than the server's Rust | `cargo` |
| `go` | `go.mod` + `main.go` at the root, no `cmd/site` | `go.mod`, `go.sum`, `main.go`; no `go.work`, no `vendor/`; `go` / `toolchain` lines the server's Go can build | `go-templ` |
| `templ` | `go.mod` + `cmd/site/main.go` (fastygo/starter) | no `package.json`, no native code (`.c`, `.h`, `.s`, `.so`, `.a`, `.o`, `.dll`, `.dylib`, `.exe`, `.syso` …); only the allowed `go:generate` and `tool` lines | `go-templ` |
| `svelte`, `react` | `ui8kit.config.json` (framework svelte or react) | `ui8kit.lock.json`, `index.html`, `vite.config.ts`, `src/styles/index.css`, the entry files, `package.json` with `"type": "module"` and `dev` / `build` scripts, only allowlisted dependencies, no lifecycle scripts, no `bundledDependencies` | `vite-bun` |

**Always refused**, whatever the framework:

- `node_modules/` and `.git/` anywhere in the ZIP;
- environment files: anything named `.env*` except `.env.example`;
- symbolic links, absolute paths and paths that leave the project (`..`);
- executable binaries (ELF, Mach-O, PE) anywhere;
- a BuildY Chat export (`buildy.chat.v1`, `buildy:v2`): that is a chat, not a project.

**Limits**: 32 MiB compressed, 128 MiB uncompressed, 5000 files, 8 MiB per file. Installing dependencies and the first
check build may take up to 10 minutes (30 minutes for Rust, which may install the toolchain and build every crate).

When the checks pass, the files are written, the starter's tooling is filled in where the ZIP has none, dependencies
are installed (`bun install --ignore-scripts`, `go mod download` or `cargo fetch`, all in the tools jail), and the
import is committed as `Import ZIP (<framework>)`.

Note: `buildy.template.json` in a ZIP does **not** set the start command. The runner always starts the site itself
(see [runners and adapters](../concepts/runners-and-adapters.md)). Its `name` matters only for
[managed mode](../concepts/managed-mode.md), which recognises a starter by it.

## Preview

**Play** starts the project's dev server through its runner, in its own process group, inside the tools jail:

- Vite: `bun x vite --host 127.0.0.1 --port <port> --strictPort`, with hot reload over the gateway;
- Go: `vibechat-server go-dev --port <port>`: `templ generate`, `go build`, rebuild on change, ready when `/healthz`
  answers 200;
- Rust: `vibechat-server cargo-dev --port <port>`: a build status page while `cargo build` runs, then `cargo run`,
  rebuild on a Rust change.

The Studio frame opens the preview through the gateway at `http://<projectId>.preview.localhost:18121/`, never the dev
server directly. The host mints a one-time grant (60 s); afterwards the gateway accepts its session cookie or requests
the browser marks as coming from the preview itself, and answers everything else 403. Sites that forbid framing (Rust
apps with their own frame policy) open in a separate window instead.

The build state is in the project's `.vibechat/preview-status.json` (`build.phase`: idle, building, ready or failed),
the compiler output in `.vibechat/build.log` and the site's own output in `.vibechat/preview.log`.

Go (Laravel-style) and Rust starters keep demo data in SQLite (`storage/app/database.sqlite`); the templ starter uses
PocketBase (`.vibechat/pb_data`). **Reset preview data** backs the database up (the newest 5 are kept in
`.vibechat/backups`), wipes it and restarts the preview so the starter seeds again
([ADR 0012](../adr/0012-preview-data-reset.md)).

## Chats and branches

Every chat works in its own git worktree on branch `vibe/<chat>`, outside the project folder. Before a run the worktree
takes in `main`; after the run the host commits the work and merges it into `main` (the folder the preview runs from).
A conflict leaves the work on the branch and says so. Deleting a chat removes its worktree and branch. Edits made in
the Studio editor are committed as "Studio edits".
