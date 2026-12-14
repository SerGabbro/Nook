package index

import (
	"context"
	"database/sql"
	"errors"

	"nook/internal/db"
)

// ErrCursorTooOld means the tombstones a sync client would need have been purged.
var ErrCursorTooOld = errors.New("sync cursor is older than the tombstone retention")

// Changes returns up to limit entries of the folder dir ("" is the whole
// volume) whose seq is greater than since, oldest change first, tombstones
// included, and the volume's seq at that moment.
//
// more reports that the page was full: the caller continues from the seq of
// the last entry. Otherwise it has seen everything up to latest.
//
// since = 0 is a first sync and returns only live entries: there is nothing
// to delete on a client that has nothing yet.
func Changes(ctx context.Context, d *db.DB, volumeID int64, dir string, since int64, limit int) (entries []Entry, latest int64, more bool, err error) {
	// One read transaction, so the list and the seq belong together.
	tx, err := d.R.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, 0, false, err
	}
	defer tx.Rollback()

	var floor int64
	if err := tx.QueryRowContext(ctx, "SELECT seq, tombstone_floor FROM volumes WHERE id = ?", volumeID).Scan(&latest, &floor); err != nil {
		return nil, 0, false, err
	}
	if since > 0 && since < floor {
		return nil, 0, false, ErrCursorTooOld
	}
	// '/' is followed by '0' in byte order: [dir+"/", dir+"0") is exactly
	// what lies underneath dir. No LIKE: names may contain % and _.
	rows, err := tx.QueryContext(ctx, "SELECT "+columns+` FROM entries
		WHERE volume_id = ?1 AND seq > ?2 AND (?3 = '' OR (path > ?3 || '/' AND path < ?3 || '0')) AND (?2 > 0 OR deleted = 0)
		ORDER BY seq LIMIT ?4`, volumeID, since, dir, limit+1)
	if err != nil {
		return nil, 0, false, err
	}
	if entries, err = collect(rows); err != nil {
		return nil, 0, false, err
	}
	if len(entries) > limit {
		entries, more = entries[:limit], true
	}
	return entries, latest, more, nil
}

// Seq returns the current change counter of a volume.
func Seq(ctx context.Context, q Querier, volumeID int64) (int64, error) {
	var seq int64
	err := q.QueryRowContext(ctx, "SELECT seq FROM volumes WHERE id = ?", volumeID).Scan(&seq)
	return seq, err
}

// PurgeTombstones forgets deletions made at or before cutoff (unix seconds)
// and raises each volume's tombstone_floor to the newest seq it dropped, so
// that a client still behind it is told to start over instead of silently
// keeping files that were deleted.
func PurgeTombstones(ctx context.Context, d *db.DB, cutoff int64) (int64, error) {
	tx, err := d.W.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE volumes SET tombstone_floor = max(tombstone_floor,
		(SELECT max(seq) FROM entries WHERE volume_id = volumes.id AND deleted = 1 AND deleted_at <= ?1))
		WHERE id IN (SELECT volume_id FROM entries WHERE deleted = 1 AND deleted_at <= ?1)`, cutoff); err != nil {
		return 0, err
	}
	res, err := tx.ExecContext(ctx, "DELETE FROM entries WHERE deleted = 1 AND deleted_at <= ?", cutoff)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, tx.Commit()
}
