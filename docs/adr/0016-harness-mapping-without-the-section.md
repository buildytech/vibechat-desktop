# ADR 0016 — Agent instructions without a Harness section

Status: accepted (2026-12-06). Supersedes [ADR 0014](0014-harness.md) and studio ADR 0009.

## Context

ADR 0014 added a Studio Harness section, three visibility levels (repo, private, system) and host-side storage
under `<data>/harness`. The owner then asked to drop the tab and everything that existed only for it, and to keep the
mapping that actually reaches the agent.

## Decision

- There is no Harness panel, no `/projects/:id/harness` routes, no Markdown editor that existed only for it, and no
  private or system level. The host does not keep instruction files under `<data>/harness`.
- **Host notes** are a plain project file, `.buildy/host-notes.md`, editable in the project tree. The host reads it
  from the work folder (or the project folder) and falls back to the built-in default (`host-notes.default.md`) if it
  is missing. The `{{network}}` placeholder and the no-network note for every template stay. An edited file without
  `{{network}}` gets no network note (the host does not inject it).
- **Pi mapping**, from the project's files: always-apply rules and the host notes go in front of the message; rules
  with globs or a description become generated skills under `.vibechat/harness/pi-skills`; the project's
  `.cursor/skills` and those generated skills are passed with `--skill`. `--no-skills` is kept (discovery off; explicit
  paths still load).
- **AGENTS.md has priority.** CLAUDE.md is only a fallback: when AGENTS.md exists, Pi skips CLAUDE.md entirely; Pi
  reads CLAUDE.md itself only when AGENTS.md is absent. Cursor keeps reading both as project files.
- **No system prompt from the host** for either runtime. Cursor already had none; Pi no longer gets
  `--append-system-prompt`.
- **Network & tools** (ADR 0015) is unchanged.

## Consequences

- Edited host notes that lived only in the host-side store of 0.2.24–0.2.25 are no longer read. To keep them, copy the
  text into the project's `.buildy/host-notes.md`.
- Private files the host used to copy into a worktree are no longer copied; gitignored files stay out of a worktree.
- A later Pages section that was going to reuse the Harness Markdown editor will need its own editor.
