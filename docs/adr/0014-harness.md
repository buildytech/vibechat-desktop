# ADR 0014 — The project harness: one source of agent instructions, three levels, mapped per runtime

Status: superseded (2026-12-06) by [ADR 0016](0016-harness-mapping-without-the-section.md)

## Context

What the agent was told came from two places: the project's files (AGENTS.md, `.cursor/rules`, `.cursor/skills`, the
brief), read by the Cursor SDK itself, and the host's Go code (`previewAgentNote`, `previewAgentNoteDev`, the toolchain
and seed-data notes) put in front of every message. The owner could not see or change the host's part, could not keep a
rule out of git, and Pi got none of the rules: it ran with `--no-skills` and nothing appended. A Svelte project also got
no "your sandbox has no network" note, and its agent kept trying `bun add`, `curl` and `ui8kit add`.

## Decision

**Files and levels** (`server/internal/harness`). A harness file is AGENTS.md, CLAUDE.md, a root `*.md`,
`.cursor/rules/**/*.mdc` (three folders deep at most), `.cursor/skills/<name>/SKILL.md`, or a Markdown or JSON file
under `.buildy` (`harness.CleanPath`; never `.cursor/*.json`, never `..` or another hidden folder). Each is at one level:

| Level | Where | git | ZIP | agent |
| --- | --- | --- | --- | --- |
| `repo` | the project | committed | yes | yes |
| `private` | the project, listed in a host-managed `.gitignore` block | no | yes | yes |
| `system` | `<data>/harness/<project>/system/` | no | no | yes, from the host |

`harness.Levels` carries those properties; a later `manual` level (cursorignore-like: in the ZIP, hidden from git and the
agent) is one more row with `Available: false` until it is served. Which project files are private is
`<data>/harness/<project>/meta.json`. A project that is deleted loses its harness folder.

**Host notes.** The notes left the Go code: `harness/host-notes.default.md` is the default of the system-level file
`.buildy/host-notes.md`. Blocks `{{#public-origin}}` and `{{#dev-preview}}` keep the old preview notes word for word for
the matching projects, `{{toolchain}}` and `{{seed-data}}` are filled at run time (agenttools, previewdata.go), HTML
comments are not sent, and a new paragraph tells every template, Svelte included, that the sandbox has no network, how
the host installs dependencies (`bun install` on create, on a new worktree and after a run that changed package.json or
bun.lock) and that registry components and web fonts cannot be fetched. Until the owner edits it the default is rendered
for the project's kind; deleting the stored file goes back to it.

**Seam** (studio ADR 0009): `GET /projects/:id/harness` (levels, runtimes, files with their rule or skill frontmatter
and per-runtime use), `GET|PUT harness/file`, `POST harness/level` (move between levels), `POST harness/delete`,
`GET harness/plan?runtime=`. A `repo` save writes the file and commits it ("Harness: <path>", the answer carries the
short hash) so it can be rolled back; earlier editor edits are committed first as "Studio edits". `private` writes the
file, updates the `.gitignore` block, takes it out of the index if it was tracked and commits only that. `system` is
stored host-side. Project-level changes answer 409 while the agent works in the project. A brief that is not a JSON
object answers 422.

**Runtime mapping** (`harness.Build`, before every run in `prepareHarness`). Private files are copied into the chat's
worktree (gitignored files are not in a worktree); what the host generates goes to `.vibechat/harness/` in the work
folder (excluded from git, rewritten every run).

| File | Cursor SDK | Pi |
| --- | --- | --- |
| AGENTS.md / CLAUDE.md (project) | reads it | AGENTS.md has priority: Pi reads AGENTS.md itself; CLAUDE.md only when AGENTS.md is absent (otherwise skipped, shown in the Studio as "skipped: AGENTS.md present") |
| rule, `alwaysApply` (project) | reads it | appended to the system prompt |
| rule with globs or a description (project) | reads it | a generated skill `rule-<name>` whose description has the globs |
| manual rule | reads it (applied when mentioned) | nothing |
| skill (project) | reads it | `--skill <work>/.cursor/skills` |
| host notes | in front of the message (Cursor has no system prompt from the harness; Plan.SystemAppend stays empty) | appended to the system prompt |
| system doc / always rule | in front of the message | appended to the system prompt |
| system glob rule / skill | a copy in `.vibechat/harness/system/`, listed in front of the message with what it applies to | a generated skill (`host-rule-<name>`, or the skill itself) |
| brief | a file it reads when asked | the same |

**Pi flags, checked against the vendored Pi 1.7.0** (pi.lock.json, the tarball's integrity matched): `--skill <path>`
loads a skill file or folder and is repeatable; `--no-skills` disables discovery only and explicit `--skill` paths still
load (the resource loader merges them), so the host keeps `--no-skills` (no discovery of `~/.pi`, `.agents/skills` or
anything else the workspace could plant) and passes its folders explicitly; `--append-system-prompt <text|path>` appends
text or an existing file and is repeatable. A run with the real Pi 1.7.0 and a capture provider showed the appended text
in `<addendum>`, AGENTS.md in `<project_context>` and the skill in `<available_skills>` of the system prompt. The
appended text is a file in the run's read-only folder (next to the relay), the skill folders must be inside the work
folder (the jail shows nothing else).

## Consequences

- Cursor chats see the same instructions as before plus the network note; Pi chats now get the rules.
- The Cursor SDK's own system prompt is still not ours; system-level files reach it as text in front of the message.
- An agent's edit of a private file in a worktree is overwritten by the host's copy before the next run (the project
  folder's file is the source).
- The host notes have a `{{network}}` placeholder (ADR 0015). An edited file without it gets no network note (the host
  does not inject it); the Studio shows a warning in the Harness section.
- Not covered: the `manual` level, a skill's supporting files at system level (only `SKILL.md`), a host tool that adds
  registry components or fonts for an offline agent.
