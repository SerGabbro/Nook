package files

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"nook/internal/index"
	"nook/internal/names"
	"nook/internal/storage"
	"nook/internal/volumes"
)

// Collision says what Commit does when something is already at the path.
type Collision int

const (
	Refuse    Collision = iota // fail with storage.ErrExists
	Overwrite                  // replace the file
	Rename                     // keep both: "name (1).ext", "name (2).ext", …
)

// ErrQuota means the volume has no room for the file.
var ErrQuota = errQuota

// CommitOptions are the knobs of Commit; the zero value refuses to replace
// anything and keeps the upload time as the file's time.
type CommitOptions struct {
	OnCollision Collision
	Mtime       time.Time // the file's own modification time, if known
	// Precondition, if set, sees what is at the path right now (found = false
	// if nothing; the entry may differ from the path in letter case) and can
	// refuse the commit. It runs under the volume lock, so what it saw is
	// still true when the file lands: this is the sync protocol's optimistic
	// concurrency check.
	Precondition func(existing index.Entry, found bool) error
	// Extra, if set, runs inside the transaction that records the file, with
	// the entry as it was finally named.
	Extra func(tx *sql.Tx, e index.Entry) error
}

// Commit turns a finished upload into the file p of vol: the one way a new
// file enters a volume, shared by the Cloud, receive links and sync. The
// caller has already resolved vol for writing.
func (s *Service) Commit(ctx context.Context, vol *volumes.Volume, up storage.Upload, p string, opt CommitOptions) (index.Entry, error) {
	var none index.Entry
	onCollision, mtime, extra := opt.OnCollision, opt.Mtime, opt.Extra
	defer s.store.Lock(vol.ID)()

	existing, found, err := index.Lookup(ctx, s.db.R, vol.ID, p)
	if err != nil {
		return none, err
	}
	if opt.Precondition != nil {
		if err := opt.Precondition(existing, found); err != nil {
			return none, err
		}
	}
	if found && onCollision == Rename {
		if p, err = s.freeName(ctx, vol.ID, p); err != nil {
			return none, err
		}
		existing, found = index.Entry{}, false
	}
	switch {
	case found && existing.Path != p:
		return none, ErrCaseClash
	case found && existing.IsDir:
		return none, storage.ErrIsDir
	case found && onCollision != Overwrite:
		return none, storage.ErrExists
	}
	// Checked again here, at finish: the volume may have filled up since
	// the upload was started.
	if err := s.checkQuota(ctx, s.db.R, vol, up.Size-existing.Size); err != nil {
		return none, err
	}
	dirs, err := MissingDirs(ctx, s.db.R, vol.ID, p)
	if err != nil {
		return none, err
	}
	sha, err := s.uploads.Finish(ctx, up)
	if err != nil {
		return none, err
	}
	entries, err := MakeDirs(vol.FS, dirs)
	if err != nil {
		return none, err
	}
	info, err := vol.FS.PlaceUpload(up.ID, p, mtime)
	if err != nil {
		return none, err
	}
	file := index.Entry{Path: p, Size: info.Size, Mtime: info.Mtime.UnixMilli(), Sha256: sha}
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		if err := index.Put(ctx, tx, vol.ID, append(entries, file)...); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM uploads WHERE id = ?", up.ID); err != nil {
			return err
		}
		if extra != nil {
			return extra(tx, file)
		}
		return nil
	})
	if err != nil {
		return none, err
	}
	s.uploads.Forget(up.ID)
	return file, nil
}

// freeName returns p, or p with " (1)", " (2)", … before the extension: the
// first that nothing in the volume uses. The caller holds the volume lock.
func (s *Service) freeName(ctx context.Context, volumeID int64, p string) (string, error) {
	for n := 1; n < 10000; n++ {
		candidate, err := names.CleanPath(names.WithSuffix(p, fmt.Sprintf(" (%d)", n)))
		if err != nil {
			return "", err
		}
		if _, found, err := index.Lookup(ctx, s.db.R, volumeID, candidate); err != nil || !found {
			return candidate, err
		}
	}
	return "", storage.ErrExists
}

// EnsureDir creates the folder p of vol, with its parents, unless it is
// already there.
func (s *Service) EnsureDir(ctx context.Context, vol *volumes.Volume, p string) error {
	if p == "" {
		return nil
	}
	defer s.store.Lock(vol.ID)()
	// p + "/x": MissingDirs looks at the ancestors of a path, and p itself
	// must be one of them.
	dirs, err := MissingDirs(ctx, s.db.R, vol.ID, p+"/x")
	if err != nil || len(dirs) == 0 {
		return err
	}
	entries, err := MakeDirs(vol.FS, dirs)
	if err != nil {
		return err
	}
	return s.inTx(ctx, func(tx *sql.Tx) error { return index.Put(ctx, tx, vol.ID, entries...) })
}

// CheckQuota reports ErrQuota if vol cannot take size more bytes.
func (s *Service) CheckQuota(ctx context.Context, vol *volumes.Volume, size int64) error {
	return s.checkQuota(ctx, s.db.R, vol, size)
}

// Deleter says who is moving something to the trash: a user, or one of
// their devices through sync (the trash then shows the device's name).
type Deleter struct {
	UserID   int64
	DeviceID int64
}

// Trash moves p (a file, or a folder with everything in it) to the trash of
// vol. Nothing is erased. precondition, if set, sees the entry under the
// volume lock and can refuse. A path that does not exist is storage.ErrNotFound.
func (s *Service) Trash(ctx context.Context, vol *volumes.Volume, p string, by Deleter, precondition func(e index.Entry) error) error {
	defer s.store.Lock(vol.ID)()
	return s.trashLocked(ctx, vol, p, by, precondition)
}

func (s *Service) trashLocked(ctx context.Context, vol *volumes.Volume, p string, by Deleter, precondition func(e index.Entry) error) error {
	e, found, err := index.Lookup(ctx, s.db.R, vol.ID, p)
	if err != nil {
		return err
	}
	if !found || e.Path != p {
		return storage.ErrNotFound
	}
	if precondition != nil {
		if err := precondition(e); err != nil {
			return err
		}
	}
	trashID := storage.NewID()
	if err := vol.FS.MoveToTrash(p, trashID); err != nil {
		return err
	}
	var user, device any
	if by.DeviceID != 0 {
		device = by.DeviceID
	} else if by.UserID != 0 {
		user = by.UserID
	}
	return s.inTx(ctx, func(tx *sql.Tx) error {
		_, bytes, err := index.Tombstone(ctx, tx, vol.ID, p)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx,
			"INSERT INTO trash(id, volume_id, original_path, is_dir, size, deleted_at, deleted_by_user, deleted_by_device) VALUES (?, ?, ?, ?, ?, ?, ?, ?)",
			trashID, vol.ID, p, e.IsDir, bytes, s.now().Unix(), user, device)
		return err
	})
}

// Move renames and/or moves from to the full new path to, within vol. The
// destination's parent must exist; something already at the destination is
// storage.ErrExists.
func (s *Service) Move(ctx context.Context, vol *volumes.Volume, from, to string) (index.Entry, error) {
	var none index.Entry
	defer s.store.Lock(vol.ID)()

	src, found, err := index.Lookup(ctx, s.db.R, vol.ID, from)
	if err != nil {
		return none, err
	}
	if !found || src.Path != from {
		return none, storage.ErrNotFound
	}
	if from == to {
		return src, nil
	}
	if names.Within(to, from) {
		return none, errIntoItself
	}
	// Something at the destination blocks the move, unless it is the source
	// itself under a new capitalization ("photo.JPG" → "photo.jpg").
	if dst, found, err := index.Lookup(ctx, s.db.R, vol.ID, to); err != nil || (found && dst.Path != from) {
		return none, cmpErr(err, storage.ErrExists)
	}
	if parent, _ := names.Split(to); parent != "" {
		pe, found, err := index.Lookup(ctx, s.db.R, vol.ID, parent)
		switch {
		case err != nil:
			return none, err
		case !found:
			return none, storage.ErrNotFound
		case pe.Path != parent:
			return none, ErrCaseClash
		case !pe.IsDir:
			return none, ErrParentIsFile
		}
	}
	if err := vol.FS.Rename(from, to); err != nil {
		return none, err
	}
	if err := s.inTx(ctx, func(tx *sql.Tx) error { return index.Move(ctx, tx, vol.ID, from, to) }); err != nil {
		return none, err
	}
	src.Path = to
	return src, nil
}
