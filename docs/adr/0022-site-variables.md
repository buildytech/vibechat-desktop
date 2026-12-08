# ADR 0022: Site variables (`[[NAME]]` macros)

Status: accepted (owner decision of 2026-12-09 00:42 MSK, chaosbun #166 step 5: "a simple parser that finds `[[ ]]`
inserts and fills macros"). Builds on [ADR 0017](0017-managed-mode.md) (records through the site's own API),
[ADR 0020](0020-custom-domains.md) (Publish) and [ADR 0021](0021-git-accounts.md) (the project's git history).

## Context

- Site texts are written before every fact is known: legal pages carry `[[PUBLIC_EMAIL]]`, `[[EDITION_DATE]]`, bank
  requisites and the like (the IT Garage site has 11 such keys in its legal pages, a code constant and tests).
- The same key stands in several places: Markdown content, templates, `resources/lang/*.json`, code constants, test
  snapshots and, once a site is managed, in its database records (seeded from the Markdown once).
- Starters must not know BuildY. A published site must not show a `[[...]]`.

## Decision

1. **Syntax and engine** in `github.com/buildytech/mcp/macros` (shared with the `macros` command for shells and CI):
   `[[NAME]]`, `[[NAME|default]]`, `\[[` for a literal; a name starts with a letter or `_`; anything else after `[[`
   (shell tests, Go types, arrays, TOML `[[table]]` headers) is not a macro. Single pass, idempotent; a value may not
   contain `[[`.
2. **Values: `macros.json` in the project root**, plain data the starter never reads:
   `{ macros: { NAME: { value?, source?, type?, group?, needs? } }, applied: { NAME: { value, at, places } } }`.
   Type (`text`, `multiline`, `email`, `phone`, `url`, `date`) and group (`contacts`, `legal`, `requisites`, `seo`,
   `other`) are inferred from the name, the context and the place, and can be set. Saving checks each value against its
   type and commits the file.
3. **Registry on the host** (`GET /projects/:id/variables`): the project's text files (Markdown, HTML and templates,
   JSON, YAML, TOML, XML, Go and Rust; not `node_modules`, `vendor`, `target`, `storage`, `.vibechat`, builds) and, for a
   managed site whose preview runs, every record's title, excerpt, content and string metadata through the site's
   `/api/v1` with the Studio token. Uses are grouped by name with their count and places (`path:line`,
   `db:<entry>/<field>:line`) and a status: `empty`, `filled` (has a value to apply), `applied`, `unused`.
4. **Apply** (`POST /projects/:id/variables/apply`) replaces every macro that has a value, escaped for where it stands
   (Markdown and text verbatim, HTML escaped in markup files, a JSON string body in `.json`, a quoted string body in
   `.go`/`.rs`); defaults are not applied (they are hints in the Studio). Records are saved first, through the same API
   as the editor and an MCP agent (`PUT /api/v1/entries/:id` with the version read, `X-Buildy-Source: studio`: each
   save is a revision); then the files are written; `macros.json` records what was inserted where (`applied`); files
   and `macros.json` go into one commit, `Site variables: apply NAME, ... (N files, M records)`. Revert = revert that
   commit (records: their revisions).
5. **Re-apply.** After apply the text holds the value, not the macro. When a value changes, Apply writes the new one
   where the old one was inserted, but only where the old value still stands exactly as many times as recorded; a place
   edited since is a conflict, reported and left for a hand edit (and dropped from the record). A short value that also
   occurs by chance in the same place is caught by the count check only: apply when the values are final.
6. **Publish gate.** Production Publish (and Deploy from branch) refuses while a macro remains in the files or the
   records (409, the names in the message); the Domain section shows the same reason from the files. When the records
   of a managed site cannot be read (its preview is stopped), Publish refuses instead of guessing. Previews are
   unaffected.
7. **No MCP tool.** The registry needs the project's files and `macros.json`, which the site does not see, and the
   records side is already the site's entry tools; so the MCP contract is unchanged (no `list_placeholders` /
   `fill_placeholders`). An outside agent uses the `macros` command (`remote` mode over the entry tools) or the entry
   tools; the owner uses the Studio.
8. **Studio:** Project settings > Site variables: groups, one field per key with its type, status and use count,
   expandable places, Save, Apply (with the commit it made and any conflicts).

## Consequences

- Records and files of a managed site change together; Apply refuses while the preview is stopped.
- A project's tests that assert a macro (`[[BANK]]` in a snapshot) are filled with the rest, so they keep passing.
- Wiki-style `[[Page]]` links in project docs count as macros; write them as `\[[Page]]`.
- Values live in the repository (`macros.json`) and are pushed with it; they are site content by definition, never
  secrets.
