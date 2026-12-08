# Backups

## Container snapshots (wizard servers)

The wizard sets Incus snapshots on the container `vibechat-owner`: daily (`@daily`), kept 7 days, plus a snapshot
named `provisioned` taken at the end of the setup, which is not expired. On the host:

```sh
incus snapshot list vibechat-owner
incus snapshot restore vibechat-owner <name>
```

Snapshots live on the same disk as the container. They protect against mistakes, not against losing the machine.

## Off-site: restic to S3

Studio → Settings → Server has a backups help section with these commands (`server-help.ts` in the Studio):

1. `apt install restic`, and a root-only credentials file `/root/.vibechat-backup.env` (mode 600) with the restic
   repository and S3 credentials;
2. `restic init`;
3. a daily systemd timer that runs `restic backup /var/lib/vibechat` and
   `restic forget --keep-daily 7 --keep-weekly 4 --keep-monthly 6 --prune`;
4. `restic snapshots` to check, `restic restore latest --target /` to restore.

`/var/lib/vibechat` contains the plain-text secrets (`secrets/`) and the sealed git tokens (`git/`; their key is `git/vault.key` unless the `VIBECHAT_GITVAULT_KEY` credential holds it, see [git](git.md)). Keep the restic password safe: it is what encrypts
the backup.

## Per project

- **Preview data** (SQLite or PocketBase of a starter): Reset preview data first saves a copy to
  `.vibechat/backups` (the newest 5 are kept).
- **Managed mode**: Dump now writes a gzip tar to `.vibechat/pg-backups/<id>` (the newest 5). Switching on, Restore and
  Reset also dump or back up first. See [managed mode](../concepts/managed-mode.md#data).
- **Code**: every project is a git repository; agent chats work in their own worktrees and are merged back.
