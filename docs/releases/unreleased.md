## Unreleased (after 0.2.20)

Notes for the next release; renamed to `v<version>.md` when it is tagged (the release job reads `docs/releases/<tag>.md`).

### Added

- **File operations in the Studio editor.** The file tree has a toolbar and a right-click menu (also the context-menu key, F2 to rename, Delete to delete): New file, New folder, Rename or move (the path field takes a new folder too), Copy, Delete (a confirmation; a folder goes with everything in it). The open file follows a rename or move; Ctrl+S or Cmd+S saves from anywhere in the editor; switching files or closing the tab with unsaved changes asks first. Strings are RU and EN. The Studio entry bundle budget is now 140 kB gzip (was 125 kB).
- **Host routes** `POST /projects/:id/fs/create`, `/fs/rename`, `/fs/copy`, `/fs/delete`. Paths are confined to the project: no `..`, no absolute path, no symlink out of the project; `.git`, `.cursor` and `.vibechat` are protected (create, rename, move, copy and delete inside them, or of them, answer 403; a file inside `.cursor` can still be edited and saved); a parent folder that contains a nested `.cursor` can be deleted or moved, one that contains a nested `.git` or `.vibechat` cannot; a target is never overwritten; refused (409) while an agent run is active in the project. Each change is a "Studio edits" commit, so a delete can be undone from the history. Design: [ADR 0008](../adr/0008-editor-file-operations.md).

### Fixed

- **Export of the admin key on Windows.** Settings → Server → Export showed a warning with only OK (Wails v3.1.0
  renders a Warning dialog as `MessageBox` with `MB_OK` and ignores custom buttons), so the click never counted and
  the Save dialog never opened (the app waited up to five minutes, then treated it as Cancel). The confirmation is now
  a Question dialog (Export / Cancel, Cancel is the default), which Windows shows as a TaskDialog with those labels, or
  Yes/No if that is unavailable. Closing the dialog or pressing Cancel returns at once.

### Known limitations

- A copy leaves out symlinks and nested `.git`, `.cursor` and `.vibechat` folders and stops at 20000 files or 256 MiB.
- In the tree, `.cursor` stays visible but its structural actions are disabled with an explanation.
- Binary files are listed but still cannot be opened in the editor; there is no upload, drag and drop or multi-select in the tree.

### Upgrade note

Server: `sudo vibechat-server update` (or Settings > Server > Update now). No data migration. The Studio is served by the server, so it needs the same version.
