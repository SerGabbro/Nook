package index

import (
	"context"
	"database/sql"
	"log/slog"

	"nook/internal/db"
	"nook/internal/names"
	"nook/internal/storage"
)

// ScanStats counts what a reconciliation changed in the index.
type ScanStats struct {
	Added   int // on disk but not indexed
	Updated int // indexed, but size, time or type differed
	Removed int // indexed but gone from disk
}

// Changed reports whether the scan found anything to fix.
func (s ScanStats) Changed() bool { return s.Added+s.Updated+s.Removed > 0 }

// Reconcile makes the index of one volume match its files on disk. Normal
// operation keeps the two in step; this repairs what happens outside it:
// a crash between the file operation and the index update, a restored
// backup, files copied in by hand.
//
// The disk wins: files found are indexed (and hashed if they look changed),
// entries without a file become tombstones. It never touches the disk.
func Reconcile(ctx context.Context, d *db.DB, store *storage.Store, volumeID int64) (ScanStats, error) {
	var stats ScanStats
	fs, err := store.Volume(volumeID)
	if err != nil {
		return stats, err
	}
	// Writers are held off so the scan sees one consistent state.
	defer store.Lock(volumeID)()

	rows, err := d.R.QueryContext(ctx, "SELECT "+columns+" FROM entries WHERE volume_id = ? AND deleted = 0", volumeID)
	if err != nil {
		return stats, err
	}
	list, err := collect(rows)
	if err != nil {
		return stats, err
	}
	live := make(map[string]Entry, len(list))
	for _, e := range list {
		live[e.Path] = e
	}

	seen := make(map[string]bool, len(live))
	var puts []Entry
	var walk func(dir string) error
	walk = func(dir string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		infos, err := fs.ReadDir(dir)
		if err != nil {
			return err
		}
		// Two names that differ only in letter case cannot both be offered
		// (Windows and macOS could not hold them). Keep the one the index
		// already knows, else the first; the other stays on disk, unlisted.
		chosen := map[string]string{}
		for _, info := range infos {
			fold := names.Fold(info.Name)
			_, indexed := live[names.Join(dir, info.Name)]
			if cur, taken := chosen[fold]; !taken || (indexed && !isLive(live, names.Join(dir, cur))) {
				chosen[fold] = info.Name
			}
		}
		for _, info := range infos {
			if chosen[names.Fold(info.Name)] != info.Name {
				continue
			}
			p := names.Join(dir, info.Name)
			seen[p] = true
			old, known := live[p]
			if info.IsDir {
				if !known || !old.IsDir {
					puts = append(puts, Entry{Path: p, IsDir: true, Mtime: info.Mtime.UnixMilli()})
					count(&stats, known)
				}
				if err := walk(p); err != nil {
					return err
				}
				continue
			}
			if known && !old.IsDir && old.Size == info.Size && old.Mtime == info.Mtime.UnixMilli() {
				continue // same size and time: trust the stored hash
			}
			sha, hashed, err := fs.HashFile(p)
			if err != nil {
				continue // vanished or unreadable right now; the next scan will see
			}
			puts = append(puts, Entry{Path: p, Size: hashed.Size, Mtime: hashed.Mtime.UnixMilli(), Sha256: sha})
			count(&stats, known)
		}
		return nil
	}
	if err := walk(""); err != nil {
		return stats, err
	}
	var gone []string
	for p := range live {
		if !seen[p] {
			gone = append(gone, p)
		}
	}
	stats.Removed = len(gone)
	if !stats.Changed() {
		return stats, nil
	}

	tx, err := d.W.BeginTx(ctx, nil)
	if err != nil {
		return stats, err
	}
	defer tx.Rollback()
	if err := tombstoneEach(ctx, tx, volumeID, gone); err != nil {
		return stats, err
	}
	if err := Put(ctx, tx, volumeID, puts...); err != nil {
		return stats, err
	}
	return stats, tx.Commit()
}

func isLive(live map[string]Entry, p string) bool {
	_, ok := live[p]
	return ok
}

func count(stats *ScanStats, known bool) {
	if known {
		stats.Updated++
	} else {
		stats.Added++
	}
}

// tombstoneEach marks exactly the given paths as deleted, each with its own
// sequence number.
func tombstoneEach(ctx context.Context, tx *sql.Tx, volumeID int64, paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	seq, err := nextSeq(ctx, tx, volumeID, len(paths))
	if err != nil {
		return err
	}
	for i, p := range paths {
		if _, err := tx.ExecContext(ctx, tombstoneSQL, seq+int64(i), volumeID, p); err != nil {
			return err
		}
	}
	return nil
}

// ReconcileAll reconciles every volume, logging what it repaired. One
// volume failing does not stop the others.
func ReconcileAll(ctx context.Context, d *db.DB, store *storage.Store, log *slog.Logger) error {
	rows, err := d.R.QueryContext(ctx, "SELECT id FROM volumes ORDER BY id")
	if err != nil {
		return err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range ids {
		stats, err := Reconcile(ctx, d, store, id)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			log.Error("reconcile: volume failed", "volume", id, "err", err)
			continue
		}
		if stats.Changed() {
			log.Warn("reconcile: index repaired", "volume", id, "added", stats.Added, "updated", stats.Updated, "removed", stats.Removed)
		}
	}
	return nil
}

// Reuse finds a tombstone at path whose size and time match, so a restored
// file can keep its known hash instead of being read again.
func Reuse(ctx context.Context, q Querier, volumeID int64, path string, size, mtime int64) (string, bool) {
	var sha string
	err := q.QueryRowContext(ctx,
		"SELECT COALESCE(sha256, '') FROM entries WHERE volume_id = ? AND path = ? AND deleted = 1 AND is_dir = 0 AND size = ? AND mtime = ?",
		volumeID, path, size, mtime).Scan(&sha)
	return sha, err == nil && sha != ""
}
