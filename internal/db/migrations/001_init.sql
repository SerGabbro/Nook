-- Initial schema. All timestamps are unix seconds unless noted.
-- STRICT tables: SQLite enforces the declared column types.

-- AUTOINCREMENT: a volume ID is never reused. IDs name directories on disk,
-- and a deleted space must not hand its number (and any leftover files) to
-- the next one.
CREATE TABLE volumes (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  kind        TEXT    NOT NULL CHECK (kind IN ('user', 'space')),
  name        TEXT    NOT NULL,
  quota_bytes INTEGER,                      -- NULL = unlimited
  seq         INTEGER NOT NULL DEFAULT 0,   -- change counter for sync
  -- Tombstones up to this seq have been purged: a sync client whose cursor is
  -- older can no longer learn what was deleted and must resync from scratch.
  tombstone_floor INTEGER NOT NULL DEFAULT 0,
  created_at  INTEGER NOT NULL
) STRICT;

-- AUTOINCREMENT: the audit log and unfinished uploads refer to a user by
-- number and outlive the account; a new user must not inherit them.
CREATE TABLE users (
  id                   INTEGER PRIMARY KEY AUTOINCREMENT,
  username             TEXT    NOT NULL UNIQUE COLLATE NOCASE,
  password_hash        TEXT    NOT NULL,
  is_admin             INTEGER NOT NULL DEFAULT 0,
  disabled             INTEGER NOT NULL DEFAULT 0,
  volume_id            INTEGER NOT NULL UNIQUE REFERENCES volumes(id),  -- personal volume
  must_change_password INTEGER NOT NULL DEFAULT 1,
  admin_reset_notice   TEXT,                -- shown once on next login
  theme                TEXT    NOT NULL DEFAULT 'system' CHECK (theme IN ('system', 'light', 'dark')),
  created_at           INTEGER NOT NULL
) STRICT;

CREATE TABLE space_members (
  volume_id INTEGER NOT NULL REFERENCES volumes(id) ON DELETE CASCADE,
  user_id   INTEGER NOT NULL REFERENCES users(id)   ON DELETE CASCADE,
  can_write INTEGER NOT NULL,
  PRIMARY KEY (volume_id, user_id)
) STRICT;
CREATE INDEX space_members_user ON space_members(user_id);

CREATE TABLE sessions (
  token_hash   TEXT    PRIMARY KEY,         -- sha256(token), hex
  user_id      INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  created_at   INTEGER NOT NULL,
  last_seen_at INTEGER NOT NULL,
  expires_at   INTEGER NOT NULL,
  ip           TEXT    NOT NULL,
  user_agent   TEXT    NOT NULL
) STRICT;
CREATE INDEX sessions_user ON sessions(user_id);

CREATE TABLE entries (
  volume_id INTEGER NOT NULL REFERENCES volumes(id) ON DELETE CASCADE,
  path      TEXT    NOT NULL,               -- relative, '/'-separated, NFC, no leading slash
  path_fold TEXT    NOT NULL,               -- lower-cased, for case-insensitive collisions + search
  parent    TEXT    NOT NULL,               -- directory part of path ('' at the root); makes listing a folder an index lookup
  is_dir    INTEGER NOT NULL,
  size      INTEGER NOT NULL,
  mtime     INTEGER NOT NULL,               -- unix milliseconds
  sha256    TEXT,                           -- hex; NULL for directories
  seq       INTEGER NOT NULL,
  deleted   INTEGER NOT NULL DEFAULT 0,     -- tombstone for sync
  deleted_at INTEGER,                       -- when it became a tombstone; they are purged after 90 days
  PRIMARY KEY (volume_id, path)
) STRICT;
CREATE INDEX entries_seq  ON entries(volume_id, seq);
CREATE INDEX entries_fold ON entries(volume_id, path_fold);
CREATE INDEX entries_parent ON entries(volume_id, parent);

CREATE TABLE devices (
  id             INTEGER PRIMARY KEY AUTOINCREMENT,  -- as for users: uploads refer to it
  user_id        INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  name           TEXT    NOT NULL,
  platform       TEXT    NOT NULL,
  version        TEXT    NOT NULL,
  token_hash     TEXT    NOT NULL UNIQUE,
  created_at     INTEGER NOT NULL,
  last_seen_at   INTEGER,
  revoked_at     INTEGER,
  config_version INTEGER NOT NULL DEFAULT 0
) STRICT;
CREATE INDEX devices_user ON devices(user_id);

CREATE TABLE trash (
  id                TEXT    PRIMARY KEY,
  volume_id         INTEGER NOT NULL REFERENCES volumes(id) ON DELETE CASCADE,
  original_path     TEXT    NOT NULL,
  is_dir            INTEGER NOT NULL,
  size              INTEGER NOT NULL,
  deleted_at        INTEGER NOT NULL,
  deleted_by_user   INTEGER REFERENCES users(id)   ON DELETE SET NULL,
  deleted_by_device INTEGER REFERENCES devices(id) ON DELETE SET NULL
) STRICT;
CREATE INDEX trash_volume ON trash(volume_id, deleted_at);

CREATE TABLE uploads (
  id         TEXT    PRIMARY KEY,
  owner_kind TEXT    NOT NULL CHECK (owner_kind IN ('user', 'receive', 'device')),
  owner_id   INTEGER NOT NULL,
  size       INTEGER NOT NULL,
  received   INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL,
  expires_at INTEGER NOT NULL
) STRICT;
CREATE INDEX uploads_expires ON uploads(expires_at);

-- num is the owner_id of a receive link's upload sessions (uploads.owner_id
-- is an integer); AUTOINCREMENT so a deleted link never passes its unfinished
-- uploads on to a new one. Everything else refers to the random id.
CREATE TABLE transfers (
  num            INTEGER PRIMARY KEY AUTOINCREMENT,
  id             TEXT    NOT NULL UNIQUE,
  user_id        INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  kind           TEXT    NOT NULL CHECK (kind IN ('send', 'receive')),
  token_hash     TEXT    NOT NULL UNIQUE,   -- sha256(token), hex; the token itself is never stored
  title          TEXT    NOT NULL DEFAULT '',
  message        TEXT    NOT NULL DEFAULT '',
  password_hash  TEXT,
  expires_at     INTEGER NOT NULL,
  max_downloads  INTEGER,
  download_count INTEGER NOT NULL DEFAULT 0,
  max_bytes      INTEGER,
  max_files      INTEGER,
  received_bytes INTEGER NOT NULL DEFAULT 0,
  target_volume  INTEGER REFERENCES volumes(id) ON DELETE SET NULL,  -- receive: where uploads land
  target_dir     TEXT,
  created_at     INTEGER NOT NULL,
  revoked_at     INTEGER
) STRICT;
CREATE INDEX transfers_user    ON transfers(user_id);
CREATE INDEX transfers_expires ON transfers(expires_at);

-- Send links: the files on offer, stored in transfers/<transfer>/<id>; name
-- may be a relative path ("Album/a.jpg"). Receive links: a record of each
-- file that arrived (the file itself lives in the target folder).
CREATE TABLE transfer_files (
  id          TEXT    PRIMARY KEY,
  transfer_id TEXT    NOT NULL REFERENCES transfers(id) ON DELETE CASCADE,
  name        TEXT    NOT NULL,
  size        INTEGER NOT NULL,
  sha256      TEXT    NOT NULL,
  uploader    TEXT    NOT NULL DEFAULT '',  -- receive: the "your name" the sender typed
  created_at  INTEGER NOT NULL DEFAULT 0
) STRICT;
CREATE INDEX transfer_files_transfer ON transfer_files(transfer_id);

-- Notes left by people who sent files through a receive link.
CREATE TABLE transfer_notes (
  id          INTEGER PRIMARY KEY,
  transfer_id TEXT    NOT NULL REFERENCES transfers(id) ON DELETE CASCADE,
  uploader    TEXT    NOT NULL DEFAULT '',
  note        TEXT    NOT NULL,
  created_at  INTEGER NOT NULL
) STRICT;
CREATE INDEX transfer_notes_transfer ON transfer_notes(transfer_id);

CREATE TABLE device_enrollments (
  id               TEXT    PRIMARY KEY,
  code             TEXT    NOT NULL UNIQUE, -- 8 chars shown in the terminal AND on the approve page
  poll_secret_hash TEXT    NOT NULL,
  name             TEXT    NOT NULL,
  platform         TEXT    NOT NULL,
  version          TEXT    NOT NULL,
  approved_by      INTEGER REFERENCES users(id) ON DELETE CASCADE,
  expires_at       INTEGER NOT NULL
) STRICT;
CREATE INDEX device_enrollments_expires ON device_enrollments(expires_at);

CREATE TABLE device_folders (
  id            INTEGER PRIMARY KEY,
  device_id     INTEGER NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
  volume_id     INTEGER NOT NULL REFERENCES volumes(id) ON DELETE CASCADE,
  remote_path   TEXT    NOT NULL,
  local_dir     TEXT    NOT NULL,           -- relative to the device root
  paused        INTEGER NOT NULL DEFAULT 0,
  paused_reason TEXT,                       -- 'user' | 'safety_brake' | 'access_removed'
  -- Counts the times the owner resumed after a safety brake. The daemon
  -- compares it with the last value it saw: a higher one means "the mass
  -- deletion is intended, let it through once".
  brake_ack     INTEGER NOT NULL DEFAULT 0,
  last_seq      INTEGER NOT NULL DEFAULT 0,
  last_sync_at  INTEGER,
  status        TEXT,                       -- JSON reported by the daemon
  UNIQUE (device_id, local_dir)
) STRICT;
CREATE INDEX device_folders_volume ON device_folders(volume_id);

CREATE TABLE conflicts (
  id            INTEGER PRIMARY KEY,
  volume_id     INTEGER NOT NULL REFERENCES volumes(id) ON DELETE CASCADE,
  path          TEXT    NOT NULL,
  conflict_path TEXT    NOT NULL,
  device_id     INTEGER REFERENCES devices(id) ON DELETE SET NULL,
  created_at    INTEGER NOT NULL,
  resolved_at   INTEGER
) STRICT;
CREATE INDEX conflicts_volume ON conflicts(volume_id, resolved_at);

-- Append-only: rows are never updated or deleted by the application, and
-- user_id deliberately has no foreign key so entries outlive the account.
CREATE TABLE audit_log (
  id      INTEGER PRIMARY KEY,
  ts      INTEGER NOT NULL,
  user_id INTEGER,
  ip      TEXT    NOT NULL DEFAULT '',
  action  TEXT    NOT NULL,
  detail  TEXT    NOT NULL DEFAULT '{}'     -- JSON
) STRICT;
CREATE INDEX audit_user ON audit_log(user_id, ts);
CREATE INDEX audit_ts   ON audit_log(ts);

-- epoch names this database's history. Every backup copy gets a new one
-- (see DB.BackupTo), so a server started from a backup is recognisable:
-- sync daemons that remember another epoch know the server went back in
-- time, and merge their folders instead of trusting what they remember.
CREATE TABLE meta (
  key   TEXT PRIMARY KEY,
  value TEXT NOT NULL
) STRICT;
INSERT INTO meta(key, value) VALUES ('epoch', lower(hex(randomblob(16))));
