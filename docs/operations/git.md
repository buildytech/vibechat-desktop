# Git accounts and repositories

Projects push to and pull from GitHub, GitVerse or GitLab with a personal access token. Design:
[ADR 0021](../adr/0021-git-accounts.md).

## Tokens

| Provider | Where | Rights |
| --- | --- | --- |
| GitHub | Settings > Developer settings > Personal access tokens | fine-grained: Contents read and write on the repositories (Administration write to create repositories from the Studio); classic: `repo` |
| GitVerse | Profile settings > Tokens (gitverse.ru/settings/tokens) | repository rights; one token covers personal and organisation repositories. A token without the profile right works, but its owner is not shown |
| GitLab | User settings > Access tokens (gitlab.com or your instance) | `api`, or `read_api` + `write_repository` |

Add the account in Settings > Git accounts. The server checks the token with the provider and saves it encrypted; the
Studio shows only its last four characters afterwards.

### Vault key outside the data folder (recommended)

Without it the key is `/var/lib/vibechat/git/vault.key`, next to the sealed tokens (a backup of the data folder then
carries both). With the credential file the key lives outside the data folder:

```sh
sudo sh -c 'umask 077; head -c 32 /dev/urandom | od -An -tx1 | tr -d " \n" > /etc/vibechat/credentials/VIBECHAT_GITVAULT_KEY' && \
  sudo chown vibechat:vibechat /etc/vibechat/credentials/VIBECHAT_GITVAULT_KEY && sudo systemctl restart vibechat-server
```

Changing the key makes saved tokens unreadable: add the accounts again. Keep the key in your password manager or the
backup of `/etc/vibechat`, not with the data backup.

## A project

Project settings > Git: choose the account, pick a repository (or create a new private one), a branch, then Bind.

- **Push** writes one commit with the project's files. Never pushed: `.env` and other env files (examples are),
  databases, keys, logs, uploads and storage, `.vibechat/`, `node_modules/`, `target/`, `pb_data/`.
- **Pull** brings the branch's new commits into the project, fast-forward only. When the project also has unpushed
  changes, nothing happens and the Studio says so.
- **Deploy from branch** pulls, then publishes the production version on the project's domain
  ([custom domains](custom-domains.md)).

Use an empty repository or a new branch name: the first Push creates the branch. A branch with history from elsewhere
is refused, never overwritten.

## Outbound allowlist

A server whose container may only reach listed hosts ([outbound allowlist](../getting-started/server.md#outbound-allowlist))
needs the provider's hosts on that list: GitHub's are there already (`github.com`, `api.github.com`); add `gitverse.ru`
and `api.gitverse.ru` for GitVerse, or your GitLab host, to the names file of the allowlist and run its refresh. Without
them adding the account fails with "GitVerse is not reachable".

## GitVerse notes

- A token without the profile right gets 403 from `GET /user`; the account is then checked through the repository list
  and shows no login. Set the commit author in Project settings > Git, or commits use a placeholder no-reply address.
- The API creates personal repositories only (`POST /user/repos`). For an organisation, create the repository on
  gitverse.ru and pick it from the list or type `owner/name` or its `https://gitverse.ru/...` address.
- A new repository's default branch is `master`; any branch name works, the first Push creates it.

## Checks

- `grep -r <a few characters of the token> /var/lib/vibechat` finds nothing (the token is sealed);
  `git -C <project> config --list` shows no remote and no header.
- The server log names pushes and pulls with the repository, branch and commit, never a token.
