package agent

import (
	"context"
	"database/sql"
	"net/url"
	"os"

	_ "modernc.org/sqlite" // registers the "sqlite" driver
)

// item is a file or folder as the daemon remembers it. For base entries
// Mtime is the local file's time in nanoseconds (it tells an untouched file
// from one to hash again); for remote entries it is the server's time in
// milliseconds.
type item struct {
	IsDir bool
	Sha   string
	Size  int64
	Mtime int64
}

// same reports whether two sides hold the same thing at a path.
func same(a item, aok bool, b item, bok bool) bool {
	if aok != bok {
		return false
	}
	if !aok {
		return true
	}
	return a.IsDir == b.IsDir && (a.IsDir || a.Sha == b.Sha)
}

// state is the daemon's memory between runs (state.db). Per folder: the
// cursor into the server's changes, the server's files as of that cursor
// (remote), and what both sides had when they last agreed (base).
type state struct{ db *sql.DB }

const stateSchema = `
CREATE TABLE IF NOT EXISTS folders (
  id            INTEGER PRIMARY KEY,
  local_dir     TEXT    NOT NULL,
  cursor        INTEGER NOT NULL DEFAULT 0,
  brake_ack     INTEGER NOT NULL DEFAULT 0,
  state         TEXT    NOT NULL DEFAULT '',
  pending       INTEGER NOT NULL DEFAULT 0,
  last_error    TEXT    NOT NULL DEFAULT '',
  last_sync_at  INTEGER
);
CREATE TABLE IF NOT EXISTS base (
  folder_id INTEGER NOT NULL, path TEXT NOT NULL,
  is_dir INTEGER NOT NULL, sha256 TEXT NOT NULL, size INTEGER NOT NULL, mtime INTEGER NOT NULL,
  PRIMARY KEY (folder_id, path)
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS remote (
  folder_id INTEGER NOT NULL, path TEXT NOT NULL,
  is_dir INTEGER NOT NULL, sha256 TEXT NOT NULL, size INTEGER NOT NULL, mtime INTEGER NOT NULL,
  PRIMARY KEY (folder_id, path)
) WITHOUT ROWID;
-- A local file renamed aside in a conflict, not yet uploaded: when it is,
-- the server is told which file it is a conflict copy of.
CREATE TABLE IF NOT EXISTS pending_conflicts (
  folder_id INTEGER NOT NULL, path TEXT NOT NULL, original TEXT NOT NULL,
  PRIMARY KEY (folder_id, path)
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT NOT NULL) WITHOUT ROWID;
-- An upload that was cut off, so the next attempt continues it.
CREATE TABLE IF NOT EXISTS pending_uploads (
  folder_id INTEGER NOT NULL, path TEXT NOT NULL, sha256 TEXT NOT NULL, upload_id TEXT NOT NULL,
  PRIMARY KEY (folder_id, path)
) WITHOUT ROWID;
`

func openState(path string) (*state, error) {
	// Create the file ourselves so it is 0600 whatever the umask.
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	f.Close()
	db, err := sql.Open("sqlite", "file:"+(&url.URL{Path: path}).EscapedPath()+
		"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)&_txlock=immediate")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(stateSchema); err != nil {
		db.Close()
		return nil, err
	}
	return &state{db: db}, nil
}

func (s *state) close() error { return s.db.Close() }

type folderState struct {
	Cursor   int64
	BrakeAck int64
}

// folder returns the stored state of a folder, creating it on first sight.
// A folder ID that comes back with another local name is a new mapping:
// what was remembered under the old name is dropped.
func (s *state) folder(ctx context.Context, id int64, localDir string) (folderState, error) {
	var fs folderState
	var dir string
	err := s.db.QueryRowContext(ctx, "SELECT local_dir, cursor, brake_ack FROM folders WHERE id = ?", id).Scan(&dir, &fs.Cursor, &fs.BrakeAck)
	if err == nil && dir == localDir {
		return fs, nil
	}
	if err != nil && err != sql.ErrNoRows {
		return fs, err
	}
	if err := s.forget(ctx, id); err != nil {
		return fs, err
	}
	_, err = s.db.ExecContext(ctx, "INSERT INTO folders(id, local_dir) VALUES (?, ?)", id, localDir)
	return folderState{}, err
}

// epoch is the server epoch seen last ("" before the first contact).
func (s *state) epoch(ctx context.Context) (string, error) {
	var v string
	err := s.db.QueryRowContext(ctx, "SELECT value FROM meta WHERE key = 'epoch'").Scan(&v)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return v, err
}

func (s *state) setEpoch(ctx context.Context, v string) error {
	_, err := s.db.ExecContext(ctx, "INSERT INTO meta(key, value) VALUES ('epoch', ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value", v)
	return err
}

// forget drops everything remembered about a folder. Files are not touched.
func (s *state) forget(ctx context.Context, id int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, table := range []string{"base", "remote", "pending_conflicts", "pending_uploads"} {
		if _, err := tx.ExecContext(ctx, "DELETE FROM "+table+" WHERE folder_id = ?", id); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM folders WHERE id = ?", id); err != nil {
		return err
	}
	return tx.Commit()
}

// folderIDs lists the folders the state knows.
func (s *state) folderIDs(ctx context.Context) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT id FROM folders")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (s *state) load(ctx context.Context, table string, folder int64) (map[string]item, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT path, is_dir, sha256, size, mtime FROM "+table+" WHERE folder_id = ?", folder)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]item{}
	for rows.Next() {
		var p string
		var it item
		if err := rows.Scan(&p, &it.IsDir, &it.Sha, &it.Size, &it.Mtime); err != nil {
			return nil, err
		}
		out[p] = it
	}
	return out, rows.Err()
}

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func putItem(ctx context.Context, q execer, table string, folder int64, path string, it item) error {
	_, err := q.ExecContext(ctx, "INSERT OR REPLACE INTO "+table+"(folder_id, path, is_dir, sha256, size, mtime) VALUES (?, ?, ?, ?, ?, ?)",
		folder, path, it.IsDir, it.Sha, it.Size, it.Mtime)
	return err
}

func dropItem(ctx context.Context, q execer, table string, folder int64, path string) error {
	_, err := q.ExecContext(ctx, "DELETE FROM "+table+" WHERE folder_id = ? AND path = ?", folder, path)
	return err
}

// applyChanges records a page of the server's changes and the cursor that
// goes with it, together: after a crash the two still belong to each other.
func (s *state) applyChanges(ctx context.Context, folder int64, entries []Entry, cursor int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, e := range entries {
		if e.Deleted {
			err = dropItem(ctx, tx, "remote", folder, e.Path)
		} else {
			err = putItem(ctx, tx, "remote", folder, e.Path, item{IsDir: e.IsDir, Sha: e.Sha256, Size: e.Size, Mtime: e.Mtime})
		}
		if err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, "UPDATE folders SET cursor = ? WHERE id = ?", cursor, folder); err != nil {
		return err
	}
	return tx.Commit()
}

// resetRemote forgets what the server had, for a full resync. The base is
// kept: it is what tells a file deleted on the server from a new local one.
func (s *state) resetRemote(ctx context.Context, folder int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "DELETE FROM remote WHERE folder_id = ?", folder); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE folders SET cursor = 0 WHERE id = ?", folder); err != nil {
		return err
	}
	return tx.Commit()
}
