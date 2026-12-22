# BuildY VibeChat Desktop

BuildY VibeChat Desktop is a thin desktop client (Linux, Windows, macOS) over the
[buildytech/factory](https://github.com/buildytech/factory) Execution Plane contract.

The desktop app runs no local coding agent, no local project workspaces, and no embedded server.
When disconnected, it renders the start screen (`desktop/shell`, built from the pinned
[buildytech/studio](https://github.com/buildytech/studio) submodule) to connect to an existing
`factory-server` over SSH or provision a new Debian 13 host. Once connected, it tunnels to the
remote `factory-server` over `/v1/*` with Bearer / session authentication.

## Contract Alignment

- **HTTP & SSE contract**: [buildytech/factory](https://github.com/buildytech/factory)
  `spec/openapi.yaml` (`/v1/*`) and `spec/sse-events.schema.json`.
- **Declarative toolchain & runtime pins**: `toolchains.manifest.json` (synced verbatim from
  `buildytech/factory` and loaded by `internal/manifest`), providing pinned Go, Rust, Bun,
  Pi, Node.js, and default egress allowlist domains for the provisioner.
- **Authentication**: `FACTORY_GW_KEY` / host Bearer token stored in the OS keychain and
  exchanged for an interactive session cookie over the SSH tunnel.

## Repository Layout

| Path | Role |
| --- | --- |
| `desktop/cmd/vibechat` | Wails v3 desktop entrypoint (Linux, Windows, macOS) |
| `desktop/internal/remote` | SSH tunnel manager, `/v1/*` proxy, local `/v1/desktop/*` routes, OS keychain & admin vault |
| `desktop/internal/provision` | Idempotent Debian 13 / Incus setup wizard installing `factory-server` and manifest-pinned toolchains |
| `desktop/shell` | Embedded start screen built from `third_party/studio` |
| `internal/manifest` | Loader and validator for `toolchains.manifest.json` |
| `internal/appid`, `internal/applog`, `internal/privfile`, `internal/webapp` | Shared desktop identity, logging, private file, and CSP helpers |
| `toolchains.manifest.json` | Declarative pins synced from `buildytech/factory` |
| `third_party/studio` | Submodule [buildytech/studio](https://github.com/buildytech/studio) for the start screen |
| `build/`, `scripts/` | Platform installer definitions and build/verification scripts |

## Development

```bash
# Build the embedded start screen from third_party/studio
bash scripts/build-shell.sh

# Vet and run unit/contract tests
go vet ./...
go test -count=1 -race ./...

# Verify thin-client package boundaries
bash scripts/check-desktop.sh
```

See `scripts/package.sh` for building unsigned platform installers (Linux `.deb`, Windows NSIS
installer, macOS `.dmg`, and portable `.zip` archives).

## License

Apache-2.0. See [LICENSE](LICENSE).
