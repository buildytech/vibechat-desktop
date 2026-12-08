# Contributing

## Layout

| Path | What |
| --- | --- |
| `desktop/` | the desktop app (Wails 3): start screen, SSH tunnel, setup wizard, window proxy. It links no server or agent code |
| `server/` | `vibechat-server`: the host seam, agents, previews, runners, managed mode, packaging inputs |
| `protocol/` | code shared by both sides (auth, the seam types) |
| `internal/` | small shared helpers |
| `third_party/studio` | submodule [buildytech/studio](https://github.com/buildytech/studio): the Studio web UI and the start screen |
| `server/third_party/templates` | submodule [buildytech/templates](https://github.com/buildytech/templates): project templates |
| `build/` | packaging files (systemd units, nfpm, installers) |
| `scripts/` | build, package, gate and CI scripts |
| `docs/` | [documentation](docs/README.md), [ADRs](docs/adr/README.md), [release notes](docs/releases) |

Architecture: [docs/concepts/architecture.md](docs/concepts/architecture.md).

## Build

Requirements: Go 1.26 or newer, Bun 1.4 (the Studio and start screen builds) and, for the desktop app on Linux,
`pkg-config libgtk-4-dev libwebkitgtk-6.0-dev`.

```bash
git clone --recurse-submodules https://github.com/buildytech/vibechat-desktop
cd vibechat-desktop
bash scripts/build-shell.sh                          # start screen → desktop/shell/dist
go build -o bin/vibechat ./desktop/cmd/vibechat      # the desktop app
bash scripts/check-desktop.sh bin/vibechat           # it links no server or local-agent code
bash scripts/build-frontend.sh                       # the Studio → server/frontend/dist
go build -o bin/vibechat-server ./server/cmd/vibechat-server
bash scripts/package-server.sh                       # the server .deb (Linux; fetches the agent runtime)
```

The Cursor agent needs its runtime next to the binary: `go run ./server/cmd/fetch-bridge -out bin/bridge` downloads
the pinned [cursor/sdk-bridge](https://github.com/cursor/sdk-bridge) release (`server/bridge.lock.json`) and rebuilds its
bundle on the pinned Bun **baseline** runtime, so it runs on x64 CPUs without AVX2. `-verify bin/bridge` checks a
bridge folder; `scripts/bridge-qemu-smoke.sh <dir>` runs it under QEMU without AVX2. Pi: `go run ./server/cmd/fetch-pi -out <dir>`.

## Installers

`bash scripts/package.sh` (after `scripts/build-shell.sh`) builds the unsigned installer of the current OS into
`dist/`: `vibechat_<version>_amd64.deb` (Linux), `vibechat-amd64-installer.exe` (NSIS, Windows),
`BuildY-VibeChat.dmg` (ad-hoc signed, macOS), plus the portable zip of that OS. `scripts/package-server.sh` writes
`vibechat-server-linux-amd64.deb`.

## Tests and the gate

Run `bash scripts/gate.sh` on `main` before every push. It runs gofmt, `go vet`, every unit test, the host seam
contract tests (server and desktop sides, against the pinned `host-seam.json`), the builds, `scripts/check-desktop.sh`
and `GOOS=windows go vet`.

CI (`.github/workflows/ci.yml`): `build` (the desktop app on Linux, macOS and Windows, installers), `server` (Studio,
server tests, template and Go e2e, the bridge on the baseline Bun and under QEMU, the `.deb`), `server-debian` and
`provision-debian` (Debian 13 Incus VMs: install, connection e2e, the wizard), and `release` (tags only).

Live tests need real keys and are skipped without them; never commit a key, a token or a URL with a password.

## Rules

- Work on `main` in small, logical commits. No force-push, no `--no-verify`, never move a tag.
- Keep the docs true to the code: when you change behaviour, change the page that describes it.
- English only in code, docs and tests. User-facing translations live in locale JSON files (`locales/*.json`,
  the Studio's i18n dictionaries); test data that needs another script uses `\u` escapes.
- A design decision gets an ADR ([index](docs/adr/README.md)).
- A release needs `docs/releases/v<version>.md`: the release job takes the GitHub release text from it and fails
  without it. Add the version to [CHANGELOG.md](CHANGELOG.md).
- Moving a submodule pin: commit in the submodule first, then move the pin here and run the gate.

Security issues: see [SECURITY.md](SECURITY.md), not public issues.
