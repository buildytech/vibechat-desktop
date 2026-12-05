# ADR 0008: Editor file operations (create, rename or move, copy, delete)

Status: accepted (owner request of 2026-12-05, BUI-22). Builds on the host seam
([studio ADR 0002](https://github.com/buildytech/studio/blob/main/docs/adr/0002-host-seam-contract.md)); the routes and
the Studio side are [studio ADR 0008](https://github.com/buildytech/studio/blob/main/docs/adr/0008-editor-file-operations.md).
Ships after 0.2.20 (not tagged yet). Amended 2026-12-06: protected paths (`.cursor` added, 403).

## Context

The Studio editor could read and write one file (`GET`/`PUT /projects/:id/file`, up to 1 MiB, never under `.git`) and
nothing else. Structure changes (a new file, a moved folder, a delete) needed an agent run.

## Decision

`server/internal/host/fsops.go` serves four seam routes, `POST /projects/:id/fs/{create,rename,copy,delete}`, behind
the same auth as every seam route (the session cookie or the host token, nothing new).

### Confinement

- A path is checked as typed (`cleanEntryPath`): relative, slash form, no `..`, no empty or `.` segment, no backslash
  or control character, at most 1024 bytes in all and 255 per segment (400). A segment named `.git`, `.cursor` or
  `.vibechat` (any depth, any case) is a protected path and answers 403.
- Then it is resolved (`resolveEntry`): the folders above the entry go through `EvalSymlinks` (the nearest existing one,
  so a new folder works), the entry itself does not, so an operation acts on a link and never on its target. The result
  must lie inside the project's real root, not be the root, and must not pass through `.git`, `.cursor` or `.vibechat`
  once resolved (403), so a symlink inside the project cannot reach the repository, the owner's rules or the host's
  own folder, and none can lead out.
- Protected paths: `.git`, `.cursor` and `.vibechat`, one list (`fsProtected`). Create, rename, move, copy and delete
  refuse with 403 and a readable message when the source or the destination is such a folder or lies inside one. The
  first version of this ADR protected only `.git` and `.vibechat` (answered 400) and let the Studio change `.cursor`;
  that was wrong against the owner's decision and is corrected. `.cursor` stays visible in the tree and readable, and
  `PUT /file` inside it stays allowed (the owner edits and saves rules there); the agent's sandbox mounts it read-only
  on its own, unchanged. A project-level `.cursor/hooks.json` or `sandbox.json` is still refused by
  `sandbox.CheckWorkspace` before every run.
- A parent folder that contains a protected folder deeper down (for example `apps/web/.cursor`): delete and move of the
  parent are **allowed when the nested folder is `.cursor`** (only the contents of `.cursor` itself are protected; the
  rules go or travel with their parent). A nested `.git` or `.vibechat` is host internals (a cloned repository, the
  host's runtime files), so `nestedProtected` walks the folder (symlinks are not followed) and keeps refusing the
  delete or move with 403 naming the nested folder. `fsNestedAllowed` is the list of names that may travel. A copy
  leaves every nested protected folder out and counts them (`skipped`).
- Symlinks are never moved or copied (the tree hides them as well); deleting one removes only the link. Special files
  are not copied.
- A target is never overwritten (409). A path cannot move or copy into itself (400). A folder needs `recursive: true`
  to be deleted with content (409 otherwise).

### Concurrency and history

- One operation at a time per project (a mutex), and 409 while an agent run is active in the project (`activeRun`
  now carries `projectID`) or a ZIP import is open: a rename or delete under a running worktree would only return as a
  merge conflict when the run lands. `PUT /file` keeps its existing behaviour (an editor save is merged by `landRun`).
- Every operation ends with `gitx.CommitAll(..., "Studio edits")`, the message the host already uses for editor saves.
  A delete commits first, so what was only saved so far is in the history and the delete can be undone with git.
  The commit is best effort: a git failure is logged and the answer is still `ok` (the files did change).

### Limits

- `create` content up to 1 MiB (`fileMaxBytes`, like `PUT /file`).
- `copy` up to 20000 files and 256 MiB (413); it is staged in a hidden `.vc-copy-*` folder next to the target and moved
  into place, so a failed copy leaves nothing.

## Consequences

- The seam has four more routes; the host pins the Studio commit that declares them (the router panics on a route the
  seam lacks, and `TestHostSeamContract` fails on a seam route without a handler).
- A copy of a folder with symlinks or a nested `.git`, `.cursor` or `.vibechat` leaves those out and says how many
  (`skipped`).
- Cost of the nested check: a delete or a move of a folder walks it once under the project lock.
- Known gaps: the check and the operation are not one atomic step against a process that swaps a folder for a symlink
  in between (the operations hold a per-project lock and refuse during an agent run, which narrows it to a local process
  of the owner's own server); `PUT /file` still allows `.vibechat/*` (it did before); `delete` of a very large folder runs in the
  request.
