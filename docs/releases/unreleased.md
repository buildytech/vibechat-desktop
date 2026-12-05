## Unreleased

### Added

- **Build state and `build.log` of the preview.** The preview now says whether a change was built: `phase` (idle | building | ready | failed), the build number, the source revision (git commit) and fingerprint that were built, `upToDate` (does the last build contain every change on disk), when the build started and finished, and the trimmed compiler error; the output of the compiler and generators goes to `.vibechat/build.log` (rotated, capped). Cargo and Go projects report from their dev loops; a Vite project (Svelte, React) is checked by the host after every change, asking the dev server for the page and the modules it imports, so a broken file shows without opening the preview. A failed rebuild no longer reads as "ready" while the old site still answers, and a site that dies while it starts fails the build with its own first output. The agent finds it in `.vibechat/preview-status.json` (`build`, and a `heartbeatAt` that only says the host is alive) and `.vibechat/build.log`, for every project with a dev server, not only Cargo; its prompt note says to read them once instead of polling. `GET /projects/:id/status` carries the same `build` object for every runner. Design: [ADR 0009](../adr/0009-build-state.md).

### Fixed

- **The project ZIP no longer carries the host's `.vibechat` folder.** It held the build state and log and, for a Go project, the preview binary and the PocketBase database of the preview (demo credentials included).
