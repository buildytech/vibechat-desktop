# ADR 0021: Git accounts and repository binding

Status: accepted (owner decision of 2026-12-08 22:31 MSK, chaosbun #166, the git epic of comment 7526396058: "git with a
token"; GitHub is the pilot of the EU edition, GitVerse of the RU edition, one GitVerse token covers personal and
organisation repositories). Builds on [ADR 0020](0020-custom-domains.md) (Deploy from branch ends in its Publish) and
the git control plane of [ADR 0004](0004-licenses-security-deploy.md) section 7.

## Context

- A project lives in its own local repository on the server (the agent's turns, worktrees merged back). Owners want
  the code in their forge, changes made there (by people or CI) back in the project, and a deploy from a branch.
- The local history is the agent's working history: commit identities `VibeChat <vibechat@localhost>`, and files that
  must never leave the server (the preview's `.env`, SQLite databases, uploads, `.vibechat/` with the production binary).
- The server runs every project tool in a jail; git itself runs on the host (package `gitx`: hooks, fsmonitor, filters,
  credential helpers and every program-running setting off, a repository config holding one is refused).

## Decision

1. **Accounts by personal access token, server-wide** (one owner per server). Providers: GitHub (`api.github.com`),
   GitVerse (`api.gitverse.ru`, `Accept: application/vnd.gitverse.object+json;version=1`), GitLab (gitlab.com or a
   self-hosted `https://` base URL; same code, not tested live in this release). A token is checked before it is saved
   (`GET /user`; GitLab also `GET /personal_access_tokens/self` for scopes and expiry; GitHub scopes and expiry from the
   `X-OAuth-Scopes` and `GitHub-Authentication-Token-Expiration` headers). GitVerse answers 403 to `GET /user` for a
   token without the profile right although the token lists and pushes repositories: the check then falls back to
   `GET /user/repos` and the account shows "owner not shown to this token".
2. **Storage.** `<data>/git/accounts.json` (0600) holds each token sealed with AES-256-GCM (the account id as
   associated data) under a 32-byte key: the credential file `VIBECHAT_GITVAULT_KEY` (`/etc/vibechat/credentials`,
   outside the data folder, so a backup of the data folder alone cannot open the tokens) or, without it,
   `<data>/git/vault.key` (0600, made on first use). Answers never carry a token: `token` is a masked hint (the last
   four characters). Nothing logs a token.
3. **Git over HTTPS with the token as a header, scoped and ephemeral.** git gets
   `http.<provider prefix>.extraHeader = Authorization: Basic base64(x-access-token:<token>)` (GitLab: `oauth2:`)
   through `GIT_CONFIG_COUNT`/`GIT_CONFIG_KEY_0`/`GIT_CONFIG_VALUE_0` in the environment of that one git process. Never
   in argv, a remote URL, `.git/config` (no remote is added; git is given the URL), a credential helper or a log; git's
   errors are cleaned of the header. The header is scoped to the provider's URL prefix, and a bound repository must be
   on that prefix (`owner/name` or an `https://` URL of the provider; no user info, query or other host).
   The project's tools cannot see it: they run in a jail with their own PID namespace and the data folder hidden.
4. **Binding:** a project has one repository and branch (`<data>/git/projects.json`), an optional commit author
   (default: the account login and its no-reply address, e.g. `<id>+<login>@users.noreply.github.com`). Repositories are
   picked from the provider's list (personal and organisation ones) or typed; a new empty private repository of the
   token's owner can be created (`POST /user/repos`; GitLab `POST /projects`; GitVerse has no organisation create in its
   API). Binding writes a default `.gitignore` when the project has none.
5. **Push = a snapshot commit, never the local history.** The tree is the project's current files (what `.gitignore`
   lets in, through a temporary index) minus local-only files that are never pushed whatever `.gitignore` says: env
   files except `*.example`/`*.sample`/`*.dist`/`*.template`, `*.db`/`*.sqlite*`, keys and certificates, logs, uploads
   and storage of the starters, `.vibechat/`, `node_modules/`, `target/`, `pb_data/`. One commit on top of the last
   synced commit ("synced", kept as `refs/buildy/synced`), pushed without force. A branch that moved since the sync is
   refused ("Pull first"); a branch with history this project never synced is refused (bind an empty repository or a
   new branch name).
6. **Pull = fast-forward only.** The branch must contain the synced commit and the project must have no unpushed
   changes; then the branch's changes since the sync are applied to the files (`git diff --binary | git apply`,
   local-only paths skipped, a symlink or submodule stops the pull) and committed in the project's own history. When
   both sides changed, nothing is changed and the answer says so; a merge is the owner's, in their forge.
7. **Deploy from branch** = Pull, then the Publish of ADR 0020 (verified domain, managed site), with the same 202 and
   `GET domains` polling.
8. **The Publish build runs at low priority** (nice 15 and the idle I/O class for its process group), so the Studio
   and the previews stay responsive on a small server.
9. **Studio:** Settings > Git accounts (add, check, remove; the token field is a password field and is cleared after
   every attempt) and Project settings > Git (bind, Push with a message, Pull, Deploy from branch, Unbind, the last
   synced commit and whether either side changed).

## Consequences

- The forge history is a sequence of snapshot commits (one per Push), not the agent's turn-by-turn history.
- A project bound to a branch with outside history cannot import it in this version (bind an empty repository or a
  new branch; an import is a later step).
- When both sides changed, the owner pushes after reverting local changes or merges in the forge; there is no merge UI.
- Tokens are readable by the server process (it must use them); the sealing protects copies of the data folder.
