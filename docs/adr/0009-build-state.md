# ADR 0009: Build state and build.log of the preview

Status: accepted (owner request of 2026-12-06, epic item 3 from the session audit of 2026-12-05). Extends
[ADR 0005](0005-cargo-runner.md) (the agent's preview report); server only, no change to the catalog.

## Context

The agent could not tell whether its change was built. `.vibechat/preview.log` held only the proxied HTTP lines and
`preview-status.json` carried `updatedAt`, a heartbeat that moved every three seconds whatever the build did, so the
agent polled and waited three times for nothing. A failed rebuild was worse: the old site kept answering, so the status
page said "ready". Compiler output never reached the agent at all. And only Cargo projects had the files; a Vite or Go
preview had no status, though a broken `.svelte` file is just as easy to miss.

## Decision

### A state machine per project, in files

`server/internal/buildstate` owns it. One recorder per dev loop writes two files in the project folder:

- `.vibechat/build-state.json`: `phase`, `buildId`, `sourceRevision`, `sourceFingerprint`, `buildStartedAt`,
  `buildFinishedAt`, `durationMs`, `step`, `compiled`, `error`, `lastGood`, `runner`.
- `.vibechat/build.log`: the output of the builds, one section per build (`=== build #3 started ... ===`, the compiler
  output, `=== build #3 failed after 0.4s ===`).

Phases: `idle` (the preview just started, nothing built), `building`, `ready`, `failed`.

- **Cargo and Go** (`cargo-dev`, `go-dev`) write the files themselves, from inside the tools jail (the project folder is
  writable there; writes go through `os.Root`). A build starts at `Begin` (waiting for the server-wide build lock counts),
  ends `failed` when the compiler fails, and ends `ready` only when the **site answers** after the start; a site that dies
  while it starts fails the build, with its own first output (a panic, a bad migration) as the error. A failed rebuild
  keeps the old site running, and `lastGood` says which build that site came from.
- **Vite** has no build step: the dev server compiles a module when a browser asks for it. The host is the recorder
  (`preview/vitebuild.go`): it watches the sources, and after a settled change it asks the dev server for the page and
  every module it imports (what a browser does on a reload), so a broken file fails the build without a browser open.
  The error is the dev server's own message and code frame. Vite also compiles a saved file by itself for hot reload,
  reports a failure only in its log, and then serves the last good result; so the host also reads the dev server's
  `Pre-transform error` / `Internal server error` reports from its output, and keeps such an error against its file
  until the file is saved again.
- The state of an earlier run is never trusted: `Ensure` resets it to `idle` (the build number and `lastGood` carry
  over), and `.vibechat/` is kept out of git (`.git/info/exclude`) when a preview starts.

### Source revision and fingerprint

`sourceRevision` is the git HEAD of the project folder when the build started (12 hex, read from `.git`, no git
process). `sourceFingerprint` is a hash (16 hex) of the build inputs on disk (path, size, mtime), the same listing
the dev loop watches to decide a rebuild. The host adds `currentSourceFingerprint` and `upToDate`: `upToDate: true` means
the last build already contains every change on disk; `false` means a change is waiting to be built.

### Where the agent reads it

The host copies the state into the agent's work folder every three seconds while a run goes on (every project whose
template has a dev server, not only Cargo; `agentpreview.go`):

- `.vibechat/preview-status.json`: the older fields (`state`, `step`, `compiled`, `error`) and `build`, the object
  above, plus `heartbeatAt`. **The heartbeat is its own field**: it says the host is alive and nothing about the build.
  `updatedAt` stays, equal to `heartbeatAt`, for readers that already use it; it is not a build time. `workspace`
  appears when the agent works in a git worktree: the preview is built from the project folder (main), so the
  agent's change reaches it when the run ends (the host commits and merges the worktree, then the build runs).
- `.vibechat/build.log`: the end of the host's build log (at most 128 KiB, secrets masked by `redact`).
- `.vibechat/preview.log` (Cargo only, unchanged): the last lines of the dev loop output, build and site.

The note in front of the prompt tells the agent to read `build.phase`, `build.buildId`, `build.upToDate` and
`build.error` once after a change, and `build.log` for the output, instead of polling.

`state` is the older reading of the site (a PublicOrigin project says `ready` while the old site answers); `build.phase`
is the build and is what the agent should trust. For a PublicOrigin project the host's status now follows the phase
too: `building` during a rebuild behind a running site, `failed` after a failed rebuild.

### API

`GET /projects/:id/status` returns the same `build` object for every runner (it was Cargo only), with `phase`,
`buildId`, `runner`, `sourceRevision`, `sourceFingerprint`, `currentSourceFingerprint`, `upToDate`,
`buildStartedAt`, `buildFinishedAt`, `durationMs`, `error` (trimmed to 1500 bytes, masked) and `lastGood`, next to the
older `state`, `step`, `compiled` and, for Cargo, `log`. Additive: an older Studio ignores the new fields.

### Limits

`build.log` rotates to `build.log.1` at 256 KiB (checked when a build starts), one build adds at most 512 KiB, and the
dev server's lines between builds rotate it the same way. The error in the state is cut at 1500 bytes. A Vite check
walks at most 800 modules (and 90 s), stops at three errors, and does not walk dependencies. The Vite check sees what a
browser would see: a TypeScript type error is not one (Vite strips types), the project's own `bun run check` is.

## Consequences

- The agent can answer "was my change built, and did it work?" from one file read.
- Every preview that starts writes two small files in the project folder; they are ignored by git and the file tree
  (`.vibechat` is hidden and protected, ADR 0008) and by the dev loops' rebuild fingerprints.
- A Vite project now runs a short module walk after every change (about 0.5 s for the Svelte starter, 77 modules).
