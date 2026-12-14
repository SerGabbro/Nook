# Nook sync protocol

How `nook-sync` (the daemon on a computer) and `nookd` (the server) keep a folder the same
on both sides. This describes version 1 of the protocol, under `/api/sync/v1/`, as
implemented in `internal/syncapi` (server) and `internal/agent` (daemon).

## The idea

- **The server is the source of truth and holds the configuration.** Which folders a
  device syncs is decided on the server's Sync page. The daemon has no settings to edit.
- **Hub and spoke.** Devices never talk to each other. Each one syncs with the server.
- **Whole files.** A changed file is sent again in full. There is no delta transfer.
- **Nothing is overwritten on a guess.** Every change a device sends names the version
  it replaces; the server refuses it if it has another one. Every change a device makes
  on disk re-checks the file just before. When both sides changed a file, both versions
  are kept.
- **Nothing a device deletes is gone.** Deletions sent by a device land in the server's
  trash, labelled with the device.

## Authentication

A device has one secret, its **device token**: 32 random bytes, base64url (43
characters), sent as `Authorization: Bearer <token>` on every request. The server stores
only its SHA-256. Device routes ignore cookies; a browser session is never a device.

A token that is unknown or revoked gets `401 {"error": {"code": "invalid_token"}}` on
any device route. The daemon then stops (exit status 3) instead of retrying.

A valid token whose user has been disabled gets `403 {"error": {"code":
"account_disabled"}}`. That is not final (an administrator can enable the account
again), so the daemon treats it like any failed cycle: it keeps its state, touches
nothing, and asks again, at most once a minute.

All errors have the server's usual shape: `{"error": {"code": "...", "message": "..."}}`.

## Enrollment

No token is involved yet; these two routes are open and rate limited per address.

1. `POST /api/sync/v1/enroll {name, platform, version}`
   → `201 {enrollId, code, pollSecret, approveUrl, expiresIn, interval}`.
   `code` is eight characters shown as `K7QD-M2XP` (no `0 O 1 I L`). It is valid for
   `expiresIn` seconds (600).
2. The daemon prints `approveUrl` and the code. A signed-in user opens the page, which
   shows the device's name and **the same code**, and confirms. Showing the code on both
   screens is what stops someone from getting their own device approved by another user.
3. `POST /api/sync/v1/enroll/{enrollId}/poll {pollSecret}` every `interval` seconds:
   - `200 {"status": "pending"}` until someone confirms;
   - `200 {"status": "approved", token, deviceId, name, user}` **once**. The enrollment
     is deleted in the same transaction; the token is never shown again;
   - `404` if the code expired, was cancelled, was already collected, or the secret is
     wrong.

The daemon saves `{serverUrl, token, root, deviceId, name, user}` in
`<user config dir>/nook-sync/config.json`, mode 0600.

## The device root

Everything the daemon touches is under one directory chosen on the device (`~/Nook`,
`%USERPROFILE%\Nook`, or `nook-sync up --root`), opened as an `os.Root`. The server only
ever sends:

- `localDir`: **one name** per synced folder. The daemon checks it with the shared name
  rules and refuses anything else (`../x`, `a/b`, `C:`, `.nook`);
- file paths relative to the synced folder, which the daemon checks segment by segment
  and drops if they are not plain relative paths.

A server that is compromised or buggy can therefore fill the synced folders with junk,
but cannot read or write anything else on the device.

`<root>/.nook/tmp/` holds downloads until they are complete and verified.

## Configuration

`GET /api/sync/v1/config[?since=<version>]`
→ `200 {version, deviceName, epoch, folders: [{id, localDir, paused, pausedReason, brakeAck}]}`

Without `since` the answer is immediate. With `since`, the server holds the request
until the device's configuration is newer than that, or for 60 seconds, and then answers
with the current one (same `version` = nothing changed; ask again).

`epoch` identifies the history of the server's database. It never changes while a
server lives; a database copy made with `nookd admin backup` (and the copy kept before
an upgrade) carries a different one. A daemon that remembers one epoch and is given
another is therefore talking to a server restored from a backup, whose files may be
older than what the daemon last saw. It then drops everything it remembers (bases and
cursors, not files) and treats each folder as newly added: files on one side only are
copied to the other, files that differ are kept twice, and nothing is deleted. Without
this, a file the restored server does not have would look "deleted on the server".

`pausedReason` is `user`, `safety_brake` or `access_removed`. A paused folder is not
synced. A folder that disappears from the list is forgotten by the daemon; **its files
stay on the device**.

## Folder calls

All under `/api/sync/v1/folders/{id}/`. Before doing anything, each call checks again:

| Answer | Meaning |
|---|---|
| `404 no_folder` | the mapping was removed (or belongs to another device) |
| `409 paused` | the folder is paused |
| `403 access_removed` | the user can no longer change that volume; the server also pauses the folder |

Paths in requests and answers are relative to the synced folder, `/`-separated, NFC,
valid under the shared name rules.

### What changed on the server

`GET changes?since=<seq>[&limit=<n>]`
→ `200 {entries: [{path, isDir, size, mtime, sha256, deleted, seq}], latestSeq, more}`

Entries whose `seq` is greater than `since`, oldest first, at most 1000 per page.
`deleted: true` is a tombstone. `mtime` is unix milliseconds; `sha256` is hex, empty for
folders. If `more` is true, ask again with `since` = the `seq` of the last entry;
otherwise the daemon has everything up to `latestSeq`, which becomes its cursor.

- `since=0` is a first sync: live entries only.
- Tombstones are kept for 90 days. A cursor from before that gets `410 resync`: the
  daemon forgets what it knew of the server's side (not its base, see below) and starts
  again from `since=0`.

`GET wait?since=<seq>` → `200 {changed, latestSeq}`: answers as soon as the volume's
`seq` differs from `since`, or after 60 seconds with `changed: false`. A change outside
the synced folder also counts; the daemon then finds no changes and moves its cursor.

### Download

`GET file?path=<path>` → the content, with `X-Sha256` (the hash the server has on
record), `X-Mtime` and an `ETag`. `Range` works.

### Upload

The same resumable protocol as the rest of Nook, owned by the device:

1. `POST uploads {size, path}` → `201 {id, chunkSize}`. `path` is where the file is
   meant to go, so the quota check only counts the growth of a replaced file.
2. `PUT /api/sync/v1/uploads/{id}` with `Upload-Offset: <n>` and a chunk of at most
   16 MiB → `200 {offset}`. A wrong offset is `409 wrong_offset`.
3. `HEAD /api/sync/v1/uploads/{id}` → `204` with `Upload-Offset`, to resume after a drop.
   `DELETE` cancels. Abandoned uploads expire after 24 hours.

### Commit, with a precondition

`POST commit {uploadId, path, baseSha256, conflictOf?, mtime?}` → `201` with the entry.

- `baseSha256: ""` → nothing may be at `path`;
- `baseSha256: "<hash>"` → a file with exactly that content must be there.

Otherwise `409 {"error": {"code": "conflict"}, "current": <entry or null>}` and nothing
changes. `current` is what is there now. If only the capitals of the name differ,
`current.path` shows the existing spelling.

`conflictOf` names the file this upload is a conflict copy of; the pair then appears on
the Sync page. `mtime` (unix ms) becomes the file's time. Missing parent folders are
created. `413 quota_exceeded` if the volume is full.

### Delete and mkdir

`POST delete {path, baseSha256}` → `204`. Same precondition as a commit. The file goes
to the trash. A folder needs `baseSha256: ""` and must be empty on the server
(`409 not_empty` otherwise). Something already gone is a success.

`POST mkdir {path}` → `204`, with parents, also if it exists.

### Safety brake

`POST brake {deletes, total}` → `204`: the daemon refuses a mass deletion and asks the
server to pause the folder with reason `safety_brake`. When the owner resumes it on the
Sync page, the folder's `brakeAck` in the configuration goes up by one. A daemon that
sees a `brakeAck` higher than the one it stored lets the deletions through, once, and
stores the new value.

## Status

`POST /api/sync/v1/status {folders: [{id, state, pending, lastError, lastSeq, skipped}]}`
→ `204`. Sent after every cycle and at least every 30 seconds; it is also the heartbeat
that makes a device show as connected. `state` is `idle`, `syncing`, `error` or
`paused`. `skipped` lists names that cannot be synced.

## What the daemon does

For each folder it keeps, in `state.db`:

- **cursor**: the `seq` up to which it knows the server's changes;
- **remote**: the server's files as of the cursor;
- **base**: per path, what both sides had the last time they agreed.

One cycle:

1. Fetch `changes` since the cursor into **remote**.
2. Scan the folder into **local**. A file whose size and time match the base is not read
   again. Symlinks and special files do not exist for sync.
3. For each path, compare local and remote with the base:

   | Local | Remote | Action |
   |---|---|---|
   | unchanged | unchanged | nothing |
   | changed or new | unchanged | upload, commit on the remote version |
   | deleted | unchanged | delete on the server |
   | unchanged | changed or new | download to the temp folder, verify the hash, check the local file again, rename into place |
   | unchanged | deleted | delete here, if the file is still the one both sides had |
   | changed | changed, same content | record the new base |
   | changed | changed, different | **conflict** |
   | changed | deleted | upload again: an edit beats a deletion |
   | deleted | changed | download: an edit beats a deletion |

4. **Conflict**: the server's version keeps the name. The local file is renamed to
   `<name> (conflict <device> <YYYY-MM-DD HHMM>).<ext>` and uploaded with `conflictOf`;
   then the server's version is downloaded.
5. A `409` on commit or delete means the server moved on: the folder is looked at again
   (up to four passes per cycle).
6. Folders are created before what goes into them; deletions come last, deepest first.

A cycle is triggered by file events in the folder (quiet for 2 seconds), by `wait`
returning, by a new configuration, and every 10 minutes regardless.

### Rules

- **Renames and moves** are a deletion and a new file.
- **Empty folders** are synced. Permissions and extended attributes are not. A
  downloaded file gets the server's modification time.
- **Ignored**, on both sides: `.nook/`, `.DS_Store`, `Thumbs.db`, `desktop.ini`, `~$*`,
  `.~lock.*`, `*.tmp`, `*.swp`, and the globs in the folder's `.nookignore` (one per
  line, `#` for comments, `**` for any number of folders, a trailing `/` for folders
  only, no `/` at all to match a name anywhere). `.nookignore` is itself synced, and is
  fetched before anything else when it changes. Ignoring is not deleting: an ignored
  file that already exists on either side stays there.
- **Names that are not valid on every system** (`a:b.txt`, `CON`, a trailing dot) are
  not synced and are reported in `skipped`. They are never renamed.
- **Names that differ only in capitals** from one on the other side are not synced
  either, and are reported, with the other spelling.
- **A file that is busy** (locked, unreadable, changing while it is read or sent) is
  left for the next cycle.
- **Safety brake**: a cycle that would delete more than half of the folder's files from
  the server, and more than 20, is not carried out. A synced folder that is missing
  entirely on the device is treated the same way, whatever its size.
- **A folder that already has files** when it is first synced is merged: identical files
  are matched by content, different ones become conflicts, the rest is copied across.
- **Interrupted transfers**: an upload continues from where the server got to, unless
  the file changed in between. A download starts over; nothing partial is ever in the
  synced folder.
- **Stopping** (SIGINT, SIGTERM): the file in hand is finished, then the daemon exits.
