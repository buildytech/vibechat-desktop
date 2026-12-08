# Runners and import adapters

Two separate ideas: an **import adapter** decides whether a ZIP may become a project and prepares it. A **runner**
builds and serves the project's preview. Each template profile names one runner (`templates.json` `runner`).

## Runners

| Runner | Profiles | Start | Ready when | Rebuild |
| --- | --- | --- | --- | --- |
| `vite-bun` | `svelte`, `react` | `bun x vite --host 127.0.0.1 --port <port> --strictPort` after `bun install` | Vite answers | Vite HMR over the gateway port |
| `go-templ` | `templ`, `go` | `vibechat-server go-dev --port <port>` | `/healthz` answers 200 (within a minute) | on a Go, templ or asset change |
| `cargo` | `rust` | `vibechat-server cargo-dev --port <port>` | `/healthz`, else `/`, answers | on a Rust source or manifest change; templates are read from disk |
| `none` | `empty` | nothing | | |

`go-dev` runs the project's `//go:generate` lines, `templ generate` when a `.templ` file is newer than its `_templ.go`,
the project's CSS step, then `go build -o .vibechat/bin/site`. It then starts the site:

- with `cmd/site` (the templ starter): `site dev --http 127.0.0.1:<port>`, data in `.vibechat/pb_data`;
- with `main.go` at the root (the Laravel-style Go starter): `site dev --port <port>` with `PORT` and `HOST`. The
  site runs `migrate --force` and `db:seed --force` on boot.

The preset comes from `APP_PRESET=` in the project's `.env` or `PRESET ?=` in its `Makefile` (passed as `--preset`).
`buildy.template.json` is not read by the runner.

Only **one Go build runs at a time** on a server (`server/internal/golock`). Large packages are memory-heavy, see
[troubleshooting](../operations/troubleshooting.md#go-build-killed-out-of-memory).

`cargo-dev` shows a build status page while `cargo build` runs, then `cargo run`. In managed mode it adds the
PostgreSQL Cargo features (`VIBECHAT_CARGO_FEATURES`).

All runners write `.vibechat/preview-status.json`, `.vibechat/build.log` and `.vibechat/preview.log`
([ADR 0009](../adr/0009-build-state.md)). A failed rebuild keeps the previous site running and records the error.

Toolchains: Go is pinned (`internal/gopin`, installed by `ensure-go` into `/opt/vibechat/go`); Rust is pinned
(`internal/rustpin`, installed lazily or by `ensure-rust`); Bun is installed by the wizard. All builds run in the tools
jail with module downloads through the official proxies only.

## Import adapters

`server/internal/host/import_adapter.go` is the registry. `import.go` runs the checks that every framework shares
(emptiness, size limits, path safety, symbolic links, environment files, executables), then the chosen adapter adds
its own checks, fills its core tooling from the template and verifies the result.

| Adapter | Runner | Detects | Verifies |
| --- | --- | --- | --- |
| `rust` | `cargo` | `Cargo.toml` at the root | `cargo fetch`, `cargo build` (debug), then a `verify` script if there is one |
| `go` | `go-templ` | `go.mod` and `main.go` at the root, no `cmd/site` | `go mod download`, `go build` |
| `templ` | `go-templ` | `go.mod` and `cmd/site/main.go` | templ generate, `go build` |
| `svelte`, `react` | `vite-bun` | `ui8kit.config.json` | `bun install --ignore-scripts`, then `bun run verify` when `package.json` has a `verify` script |

A `manifest.json` in the `buildy.pack.v1` format names the adapter directly. The user-facing rules are in
[first project](../getting-started/first-project.md#import-a-zip). Design: [ADR 0001](../adr/0001-import-adapters-and-go-runner.md),
[ADR 0005](../adr/0005-cargo-runner.md).

## Adding a template

A template whose runner already exists needs no code: add it to the templates repository and move the submodule pin.
A new stack needs a runner (and usually an import adapter) in this repository.
