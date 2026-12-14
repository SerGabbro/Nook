package index

import (
	"context"
	"database/sql"
	"errors"

	"nook/internal/names"
)

// Entry is one indexed file or directory.
type Entry struct {
	Path    string
	IsDir   bool
	Size    int64
	Mtime   int64  // unix milliseconds
	Sha256  string // empty for directories
	Seq     int64
	Deleted bool
}

// Querier is the part of *sql.DB and *sql.Tx the index needs.
type Querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

const columns = "path, is_dir, size, mtime, COALESCE(sha256, ''), seq, deleted"

func scan(row interface{ Scan(...any) error }) (Entry, error) {
	var e Entry
	err := row.Scan(&e.Path, &e.IsDir, &e.Size, &e.Mtime, &e.Sha256, &e.Seq, &e.Deleted)
	return e, err
}

// Lookup finds the live entry whose path equals p ignoring letter case.
// Callers compare Entry.Path with p to tell "exists" from "exists under a
// different capitalization"; both block creating p.
func Lookup(ctx context.Context, q Querier, volumeID int64, p string) (Entry, bool, error) {
	e, err := scan(q.QueryRowContext(ctx,
		"SELECT "+columns+" FROM entries WHERE volume_id = ? AND path_fold = ? AND deleted = 0 LIMIT 1", volumeID, names.Fold(p)))
	if errors.Is(err, sql.ErrNoRows) {
		return Entry{}, false, nil
	}
	return e, err == nil, err
}

// Children lists the live entries directly inside dir ("" is the root).
func Children(ctx context.Context, q Querier, volumeID int64, dir string) ([]Entry, error) {
	rows, err := q.QueryContext(ctx,
		"SELECT "+columns+" FROM entries WHERE volume_id = ? AND parent = ? AND deleted = 0", volumeID, dir)
	if err != nil {
		return nil, err
	}
	return collect(rows)
}

// Subtree returns the live entry at p and every live entry below it.
func Subtree(ctx context.Context, q Querier, volumeID int64, p string) ([]Entry, error) {
	// '/' is followed by '0' in byte order, so [p+"/", p+"0") is exactly
	// the range of paths underneath p. No LIKE: names may contain % and _.
	rows, err := q.QueryContext(ctx,
		"SELECT "+columns+" FROM entries WHERE volume_id = ?1 AND deleted = 0 AND (path = ?2 OR (path > ?2 || '/' AND path < ?2 || '0')) ORDER BY path",
		volumeID, p)
	if err != nil {
		return nil, err
	}
	return collect(rows)
}

func collect(rows *sql.Rows) ([]Entry, error) {
	defer rows.Close()
	var out []Entry
	for rows.Next() {
		e, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// nextSeq reserves n consecutive sequence numbers and returns the first.
// Every changed row gets its own number: the sync protocol pages through
// changes by seq, and pages cannot split a group of equal numbers.
func nextSeq(ctx context.Context, tx *sql.Tx, volumeID int64, n int) (int64, error) {
	var seq int64
	if err := tx.QueryRowContext(ctx, "UPDATE volumes SET seq = seq + ? WHERE id = ? RETURNING seq", n, volumeID).Scan(&seq); err != nil {
		return 0, err
	}
	return seq - int64(n) + 1, nil
}

func put(ctx context.Context, tx *sql.Tx, volumeID int64, e Entry, seq int64) error {
	parent, _ := names.Split(e.Path)
	var sha any
	if !e.IsDir {
		sha = e.Sha256
	}
	_, err := tx.ExecContext(ctx, `
		INSERT INTO entries(volume_id, path, path_fold, parent, is_dir, size, mtime, sha256, seq, deleted)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 0)
		ON CONFLICT(volume_id, path) DO UPDATE SET
			path_fold = excluded.path_fold, parent = excluded.parent, is_dir = excluded.is_dir, size = excluded.size,
			mtime = excluded.mtime, sha256 = excluded.sha256, seq = excluded.seq, deleted = 0, deleted_at = NULL`,
		volumeID, e.Path, names.Fold(e.Path), parent, e.IsDir, e.Size, e.Mtime, sha, seq)
	return err
}

// tombstoneSQL turns one row into a tombstone, remembering when.
const tombstoneSQL = "UPDATE entries SET deleted = 1, deleted_at = unixepoch(), seq = ? WHERE volume_id = ? AND path = ?"

// Put inserts or replaces entries (a new file, a new version of a file,
// new directories) and gives each a fresh sequence number.
func Put(ctx context.Context, tx *sql.Tx, volumeID int64, entries ...Entry) error {
	if len(entries) == 0 {
		return nil
	}
	seq, err := nextSeq(ctx, tx, volumeID, len(entries))
	if err != nil {
		return err
	}
	for i, e := range entries {
		if err := put(ctx, tx, volumeID, e, seq+int64(i)); err != nil {
			return err
		}
	}
	return nil
}

// Tombstone marks p and everything below it as deleted. The rows stay so
// that sync clients learn about the deletion. It returns how many entries
// were removed and the bytes they held.
func Tombstone(ctx context.Context, tx *sql.Tx, volumeID int64, p string) (count int, bytes int64, err error) {
	entries, err := Subtree(ctx, tx, volumeID, p)
	if err != nil || len(entries) == 0 {
		return 0, 0, err
	}
	seq, err := nextSeq(ctx, tx, volumeID, len(entries))
	if err != nil {
		return 0, 0, err
	}
	for i, e := range entries {
		if _, err := tx.ExecContext(ctx, tombstoneSQL, seq+int64(i), volumeID, e.Path); err != nil {
			return 0, 0, err
		}
		bytes += e.Size
	}
	return len(entries), bytes, nil
}

// Move re-indexes from (and its descendants) under to: a tombstone at each
// old path and a live row at each new one, which is how sync clients see a
// rename (delete + add).
func Move(ctx context.Context, tx *sql.Tx, volumeID int64, from, to string) error {
	entries, err := Subtree(ctx, tx, volumeID, from)
	if err != nil || len(entries) == 0 {
		return err
	}
	seq, err := nextSeq(ctx, tx, volumeID, 2*len(entries))
	if err != nil {
		return err
	}
	// All tombstones first: with a case-only rename an old and a new path
	// can be the same row's neighbours, and the live row must win.
	for i, e := range entries {
		if _, err := tx.ExecContext(ctx, tombstoneSQL, seq+int64(i), volumeID, e.Path); err != nil {
			return err
		}
	}
	for i, e := range entries {
		e.Path = to + e.Path[len(from):]
		if err := put(ctx, tx, volumeID, e, seq+int64(len(entries)+i)); err != nil {
			return err
		}
	}
	return nil
}

// Usage returns the bytes held by live files and by the trash of a volume.
// Both count toward the quota.
func Usage(ctx context.Context, q Querier, volumeID int64) (files, trash int64, err error) {
	err = q.QueryRowContext(ctx, `SELECT
		(SELECT COALESCE(SUM(size), 0) FROM entries WHERE volume_id = ?1 AND deleted = 0 AND is_dir = 0),
		(SELECT COALESCE(SUM(size), 0) FROM trash WHERE volume_id = ?1)`, volumeID).Scan(&files, &trash)
	return files, trash, err
}
