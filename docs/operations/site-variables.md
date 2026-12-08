# Site variables

A site's texts can hold `[[NAME]]` inserts for facts that are filled later: contacts, legal dates, bank requisites,
links. Project settings > **Site variables** lists them and fills them. Design: [ADR 0022](../adr/0022-site-variables.md).

## Writing macros

| Write | Result |
| --- | --- |
| `[[PUBLIC_EMAIL]]` | the value of `PUBLIC_EMAIL` |
| `[[CITY\|Moscow]]` | the value, else the default is shown in the Studio as a hint (Apply does not insert defaults) |
| `\[[NOT_A_MACRO]]` | a literal `[[NOT_A_MACRO]]` |

Names: a letter or `_` first, then letters, digits, `_`, `-`, `.`; any script; case sensitive.

## Where the host looks

- Project files: Markdown, HTML and templates, JSON (`resources/lang/*.json`), YAML, TOML, XML, Go and Rust sources
  and tests. Skipped: `node_modules`, `vendor`, `target`, `dist`, `build`, `storage`, `.vibechat`, minified files,
  lock files, `macros.json` itself.
- A managed site's records (title, excerpt, content, string metadata), read through the site's API while its preview
  runs. A stopped preview shows a note; Apply and Publish wait for it.

## Values: `macros.json`

The Studio writes `macros.json` in the project root (and commits it):

```json
{
  "macros": {
    "PUBLIC_PHONE": { "value": "+1 555 0100", "source": "owner", "type": "phone" },
    "BANK": { "needs": "bank of the settlement account" }
  },
  "applied": {
    "PUBLIC_PHONE": { "value": "+1 555 0100", "at": "2026-12-09T01:00:00Z", "places": { "content/pages/terms.md": 2 } }
  }
}
```

Types: `text`, `multiline`, `email`, `phone`, `url` (`https://...` or `/path`), `date` (`DD.MM.YYYY` or `YYYY-MM-DD`).
Groups: contacts, legal, requisites, SEO, other. Both are guessed from the name, the place and the context and can be
changed.

## Apply

**Apply** replaces every macro that has a value, escaped for its place (HTML in markup, a JSON string in `.json`, a
string literal in `.go`/`.rs`, verbatim in Markdown), saves the changed records (one revision each), records the
inserted places in `macros.json` and commits everything in one commit:
`Site variables: apply NAME, ... (N files, M records)`.

- **Undo:** revert that commit in the project (records: restore their revision in the content editor).
- **Change a value later:** edit it and Apply again. The new value is written where the old one was inserted, as long
  as the old value is still there the same number of times; otherwise the place is listed as a conflict to edit by
  hand.
- Apply refuses while the agent is working or an import runs.

## Publish

Production Publish (and Deploy from branch) refuses while any macro is left in the files or the records:
"Fill the site variables first ... N left: NAME, ...". Previews are not affected.

## From a shell

`go run github.com/buildytech/mcp/cmd/macros@main report -values macros.json -format md .` lists the same registry;
`fill -values macros.json -write .` fills files; `check .` exits 1 while a macro is left (a CI gate). See
buildytech/mcp `docs/macros.md`.
