# Running Nook

Backups, upgrades, recovery and the few things worth checking now and then. Commands are
for the Docker installation, run from the `deploy/` directory; without Docker, replace
`sudo docker compose exec nook nookd …` with
`sudo -u nook env NOOK_DATA_DIR=/srv/nook nookd …` and `/data` with `/srv/nook`.

## What is where

Everything is in the data directory (`/srv/nook` on the Pi, `/data` inside the container):

| Path | What it is | Back it up? |
|---|---|---|
| `nook.db` (+ `-wal`, `-shm`) | accounts, the file index, links, devices, the audit log | yes, through `nookd admin backup` (below), never by copying the files |
| `volumes/<id>/files/` | users' and spaces' files, as ordinary files with their real names | yes |
| `volumes/<id>/trash/` | deleted files, kept `NOOK_TRASH_DAYS` (30) days | yes |
| `transfers/` | copies held by send links | yes |
| `transfer.key` | the key transfer links are derived from | yes; without it existing links still work but cannot be shown again |
| `trash-users/` | files of deleted users and spaces, kept 30 days | your choice |
| `tmp/` | uploads in progress | no |
| `nook.db.bak-<version>` | the database as it was before an upgrade changed its schema | no |

Which number in `volumes/` belongs to whom: **Admin › Users** and **Admin › Shared
spaces** do not show it, the database does (`volumes` and `users` tables). After a
disaster you rarely need it: the folders contain the files as their owners named them.

## Backups

A disk in the same Pi is not a backup. Use [restic](https://restic.net) (or anything
that copies a directory) to another machine or a cloud bucket, encrypted by restic.

The one rule: **do not copy `nook.db` while Nook runs.** A live SQLite database is three
files that only make sense together at one instant. Ask Nook for a consistent copy
first, then back up the directory without the live database:

```sh
#!/bin/sh
# /usr/local/sbin/nook-backup, run nightly from root's crontab or a systemd timer
set -eu
cd /path/to/nook/deploy
rm -f /srv/nook/nook-backup.db
docker compose exec -T nook nookd admin backup /data/nook-backup.db
restic -r "$RESTIC_REPOSITORY" backup /srv/nook \
    --exclude /srv/nook/nook.db --exclude /srv/nook/nook.db-wal --exclude /srv/nook/nook.db-shm \
    --exclude /srv/nook/tmp --exclude '/srv/nook/nook.db.bak-*'
restic -r "$RESTIC_REPOSITORY" forget --keep-daily 7 --keep-weekly 4 --keep-monthly 6 --prune
```

`nookd admin backup` is safe while people are using Nook and refuses to overwrite an
existing file, hence the `rm`. The database copy is made first on purpose: files that
arrive between the two steps are in the backup without an index entry, and a rescan
(below) picks them up. The other order would leave index entries without files.

The backup contains password hashes and everyone's files. Protect the restic password
and repository accordingly, and keep the restic password somewhere that is not the Pi.

**Test a restore once.** A backup that has never been restored is a hope.

### Restoring

On a fresh installation (install.md steps 1 to 3), before starting Nook:

```sh
sudo restic -r "$RESTIC_REPOSITORY" restore latest --target /
sudo mv /srv/nook/nook-backup.db /srv/nook/nook.db
sudo chown -R 65532:65532 /srv/nook && sudo chmod 700 /srv/nook
sudo docker compose up -d
```

Then sign in as an administrator and run **Admin › System › Rescan now**: it brings the
index in line with the files that were restored.

Sync devices reconnect by themselves. They notice that the server came back from a
backup and merge instead of trusting what they remember: whatever exists only on a
computer (everything made since the backup) is uploaded again, files that differ are
kept twice as conflict copies, and nothing is deleted on either side. The price is that
files deleted since the backup come back, and have to be deleted once more.

To get one file back without restoring everything: `restic restore` into a scratch
directory and take it from `volumes/<id>/files/…`.

## Upgrades

```sh
git pull
sudo docker compose up -d --build
```

(With a prebuilt image: `sudo docker compose pull && sudo docker compose up -d`.)

If the new version changes the database, it first writes `nook.db.bak-<old version>`
next to the database and then migrates, each step in a transaction. If an upgrade goes
wrong: stop Nook, put the previous image back, replace `nook.db` with that `.bak` file
(delete `nook.db-wal` and `nook.db-shm`), start. Remove old `.bak` files once you are
satisfied.

Upgrade the sync program on each computer by replacing the `nook-sync` file and running
`systemctl --user restart nook-sync` (Linux) or logging out and in (Windows). Older
daemons keep working with a newer server within the same protocol version (`/v1/`).

Without Docker: `make release`, then `sudo deploy/install.sh dist/nookd-linux-arm64`.

## Everyday administration

- **Forgotten password:** Admin › Users › reset password gives a temporary one. If the
  only administrator forgot theirs:
  `sudo docker compose exec nook nookd admin reset-password alice`.
- **Someone leaves:** disable the account (keeps everything, stops access and sync) or
  delete it (the files stay in `trash-users/` for 30 days, then are erased).
- **A lost laptop:** its owner removes it on the Sync page; or disable the account until
  they can.
- **Who did what:** Admin › Activity.
- **List accounts from the shell:** `sudo docker compose exec nook nookd admin list`.

### Recovering a deleted user or space

For 30 days the files are in `/srv/nook/trash-users/user-<n>-<time>/files/` (or
`space-<n>-…`), exactly as they were. There is no "undelete" in Nook: create the user or
space again, then upload the files through the website, or copy them into the new
volume's `files/` directory (as user 65532) and run **Rescan now**.

### Putting files in by hand

Copying files straight into `volumes/<id>/files/` is supported: keep the owner (65532,
or `nook` without Docker), then **Rescan now**. Names that are not valid on every system
(`: * ? " < > |`, trailing dots, Windows device names) are not indexed, and symlinks are
ignored. The rescan also runs at every start and every 6 hours.

## When the disk fills up

Above 90% every user sees a warning. At 100% uploads and sync fail, and so can the
database. Before that:

1. Admin › Users shows who stores how much; trash counts.
2. Users empty their trash (Trash › Empty); it would empty itself after 30 days.
3. `trash-users/` and old `nook.db.bak-*` files can be deleted by hand.
4. Set quotas (Admin › Users, Admin › Shared spaces) so one person cannot fill it again.

The data directory must be on a real disk, never on a RAM disk (`tmpfs`): there, every
uploaded byte counts as the container's memory, and a large upload ends with the
container being killed at its 512 MB limit.

Moving to a larger disk: stop Nook, copy `/srv/nook` with `rsync -aHAX`, mount the new
disk in its place, start.

## Logs and health

- `sudo docker compose logs -f nook` (without Docker: `journalctl -u nookd -f`). One
  JSON object per line; every request has an `id`, which is also what an "Internal
  server error" message in the browser refers to.
- `sudo docker compose ps` shows `healthy` when `GET /healthz` answers.
- `NOOK_LOG_LEVEL=debug` in `nook.env` for more detail; `warn` for less.
- On a computer: `nook-sync status`, and `journalctl --user -u nook-sync` on Linux.

## Performance check on the Pi

Worth doing once after installing, and again if things feel slow. Targets for a Pi 5
with an SSD:

| Check | How | Target |
|---|---|---|
| Memory at rest | Admin › System, ten minutes after the last sign-in (a sign-in briefly uses 64 MB for the password hash) | under 60 MB |
| Large upload | upload a 2 GB file from a wired computer on the tailnet; time it | at least 80% of what `iperf3` between the two machines reports |
| Large download | download it again | same |
| A big folder | put 5,000 small files in one folder (sync them, or copy by hand and rescan); open it in the browser with the developer tools' Network tab open | the `/api/files` request under 300 ms |

If uploads are much slower than the link: check that the two machines talk directly
(`tailscale status` should not say `relay`), and that the data directory is on the SSD
and not on the SD card.

## Removing Nook

```sh
sudo docker compose down
sudo docker image rm nook:latest
sudo rm -rf /srv/nook            # every file of every user: be sure
```

On each computer: `nook-sync down` (the files in `~/Nook` stay).
