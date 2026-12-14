package storage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"sync"
	"time"

	"nook/internal/db"
)

const (
	// MaxChunkBytes is the largest body of one upload PUT.
	MaxChunkBytes = 16 << 20
	// ChunkBytes is the chunk size clients are told to use.
	ChunkBytes = 8 << 20
	// uploadTTL is how long an unfinished upload may sit before it is removed.
	uploadTTL = 24 * time.Hour
	// maxOpenUploads bounds how many unfinished uploads one owner may hold.
	maxOpenUploads = 500
)

var (
	// ErrNoUpload: unknown, expired, or somebody else's upload.
	ErrNoUpload = errors.New("no such upload")
	// ErrTooLarge: the upload or chunk exceeds what was announced or allowed.
	ErrTooLarge = errors.New("too large")
	// ErrIncomplete: the upload has not received all its bytes yet.
	ErrIncomplete = errors.New("upload is not complete")
	// ErrTooManyUploads: the owner has too many unfinished uploads.
	ErrTooManyUploads = errors.New("too many unfinished uploads")
)

// OffsetError reports a chunk sent at the wrong position; Current is where
// the server actually is, so the client can resume from there.
type OffsetError struct{ Current int64 }

func (e *OffsetError) Error() string { return fmt.Sprintf("wrong offset, upload is at %d", e.Current) }

// Upload is one resumable upload session.
type Upload struct {
	ID        string
	OwnerKind string // "user" | "receive"
	OwnerID   int64
	Size      int64
	Received  int64
	ExpiresAt int64
}

// Uploads implements the upload protocol shared by Cloud, Transfers and Sync:
// create a session, append chunks at explicit offsets, then let the feature
// move the finished file into place.
type Uploads struct {
	store   *Store
	db      *db.DB
	maxSize int64
	now     func() time.Time

	mu     sync.Mutex
	states map[string]*uploadState
}

// uploadState is the in-memory side of a session: a lock so chunks of one
// upload never interleave, and the running SHA-256. The hash is only a
// cache; after a restart it is rebuilt from the bytes on disk.
type uploadState struct {
	mu     sync.Mutex
	hash   hash.Hash
	hashed int64 // how many bytes of the file the hash covers
}

// NewUploads returns the upload manager. maxSize is the per-file limit.
func NewUploads(store *Store, database *db.DB, maxSize int64) *Uploads {
	return &Uploads{store: store, db: database, maxSize: maxSize, now: time.Now, states: map[string]*uploadState{}}
}

// MaxSize is the per-file upload limit (NOOK_MAX_UPLOAD_BYTES).
func (u *Uploads) MaxSize() int64 { return u.maxSize }

func tmpName(id string) string { return "tmp/" + id }

func (u *Uploads) state(id string) *uploadState {
	u.mu.Lock()
	defer u.mu.Unlock()
	st := u.states[id]
	if st == nil {
		st = &uploadState{hash: sha256.New()}
		u.states[id] = st
	}
	return st
}

// Create starts an upload of exactly size bytes.
func (u *Uploads) Create(ctx context.Context, ownerKind string, ownerID, size int64) (Upload, error) {
	if size < 0 || size > u.maxSize {
		return Upload{}, ErrTooLarge
	}
	now := u.now()
	var open int
	if err := u.db.R.QueryRowContext(ctx, "SELECT count(*) FROM uploads WHERE owner_kind = ? AND owner_id = ? AND expires_at > ?",
		ownerKind, ownerID, now.Unix()).Scan(&open); err != nil {
		return Upload{}, err
	}
	if open >= maxOpenUploads {
		return Upload{}, ErrTooManyUploads
	}
	up := Upload{ID: NewID(), OwnerKind: ownerKind, OwnerID: ownerID, Size: size, ExpiresAt: now.Add(uploadTTL).Unix()}
	f, err := u.store.root.OpenFile(tmpName(up.ID), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return Upload{}, err
	}
	f.Close()
	if _, err := u.db.W.ExecContext(ctx,
		"INSERT INTO uploads(id, owner_kind, owner_id, size, received, created_at, expires_at) VALUES (?, ?, ?, ?, 0, ?, ?)",
		up.ID, ownerKind, ownerID, size, now.Unix(), up.ExpiresAt); err != nil {
		u.store.root.Remove(tmpName(up.ID))
		return Upload{}, err
	}
	return up, nil
}

// Get returns the session if it exists, has not expired and belongs to the
// given owner. Anything else is ErrNoUpload: no hint that the ID exists.
func (u *Uploads) Get(ctx context.Context, id, ownerKind string, ownerID int64) (Upload, error) {
	if !ValidID(id) {
		return Upload{}, ErrNoUpload
	}
	up := Upload{ID: id}
	err := u.db.R.QueryRowContext(ctx, "SELECT owner_kind, owner_id, size, received, expires_at FROM uploads WHERE id = ?", id).
		Scan(&up.OwnerKind, &up.OwnerID, &up.Size, &up.Received, &up.ExpiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Upload{}, ErrNoUpload
	}
	if err != nil {
		return Upload{}, err
	}
	if up.OwnerKind != ownerKind || up.OwnerID != ownerID || up.ExpiresAt <= u.now().Unix() {
		return Upload{}, ErrNoUpload
	}
	return up, nil
}

// Append writes body at offset and returns the new offset. If offset is not
// where the upload currently ends, nothing is written and an *OffsetError
// tells the client where to continue. A body cut short (dropped connection)
// keeps what arrived: the client asks for the offset and resumes.
func (u *Uploads) Append(ctx context.Context, up Upload, offset int64, body io.Reader) (int64, error) {
	st := u.state(up.ID)
	st.mu.Lock()
	defer st.mu.Unlock()

	// Re-read under the lock: another chunk may have landed meanwhile.
	up, err := u.Get(ctx, up.ID, up.OwnerKind, up.OwnerID)
	if err != nil {
		return 0, err
	}
	f, err := u.store.root.OpenFile(tmpName(up.ID), os.O_RDWR, 0)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return 0, ErrNoUpload
		}
		return 0, err
	}
	defer f.Close()

	// After a crash the file and the database may disagree; trust the
	// smaller of the two and drop any bytes beyond it.
	fi, err := f.Stat()
	if err != nil {
		return 0, err
	}
	received := min(up.Received, fi.Size())
	if fi.Size() != received {
		if err := f.Truncate(received); err != nil {
			return 0, err
		}
	}
	if offset != received {
		if received != up.Received {
			u.setReceived(ctx, up.ID, received)
		}
		return received, &OffsetError{Current: received}
	}
	if err := st.catchUp(f, received); err != nil {
		return received, err
	}
	if _, err := f.Seek(received, io.SeekStart); err != nil {
		return received, err
	}

	remaining := up.Size - received
	// Read one byte more than allowed so an oversized body is detected.
	n, copyErr := io.Copy(io.MultiWriter(f, st.hash), io.LimitReader(body, remaining+1))
	if n > remaining {
		// More than announced: undo this chunk entirely.
		f.Truncate(received)
		st.hashed = -1 // the hash saw the extra bytes; rebuild it next time
		return received, ErrTooLarge
	}
	received += n
	st.hashed = received
	if err := u.setReceived(ctx, up.ID, received); err != nil {
		return received, err
	}
	return received, copyErr
}

// catchUp makes the running hash cover exactly the first n bytes of f.
func (st *uploadState) catchUp(f *os.File, n int64) error {
	if st.hashed == n {
		return nil
	}
	st.hash = sha256.New()
	st.hashed = 0
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if _, err := io.CopyN(st.hash, f, n); err != nil {
		return err
	}
	st.hashed = n
	return nil
}

func (u *Uploads) setReceived(ctx context.Context, id string, received int64) error {
	_, err := u.db.W.ExecContext(context.WithoutCancel(ctx), "UPDATE uploads SET received = ? WHERE id = ?", received, id)
	return err
}

// Finish checks that every byte has arrived, flushes the file to disk and
// returns its SHA-256. The file stays in tmp/ for the caller to move into
// place; the caller then calls Forget (after deleting the row itself, in
// the same transaction as its own bookkeeping) or Remove.
func (u *Uploads) Finish(ctx context.Context, up Upload) (string, error) {
	st := u.state(up.ID)
	st.mu.Lock()
	defer st.mu.Unlock()

	up, err := u.Get(ctx, up.ID, up.OwnerKind, up.OwnerID)
	if err != nil {
		return "", err
	}
	f, err := u.store.root.OpenFile(tmpName(up.ID), os.O_RDWR, 0)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", ErrNoUpload
		}
		return "", err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return "", err
	}
	if up.Received != up.Size || fi.Size() != up.Size {
		return "", ErrIncomplete
	}
	if err := st.catchUp(f, up.Size); err != nil {
		return "", err
	}
	// The bytes must be on disk before the rename makes them the user's file.
	if err := f.Sync(); err != nil {
		return "", err
	}
	return hex.EncodeToString(st.hash.Sum(nil)), nil
}

// Forget drops the in-memory state of a session whose row is already gone.
func (u *Uploads) Forget(id string) {
	u.mu.Lock()
	delete(u.states, id)
	u.mu.Unlock()
}

// Remove cancels an upload: row, temporary file and state.
func (u *Uploads) Remove(ctx context.Context, id string) error {
	if !ValidID(id) {
		return ErrNoUpload
	}
	if _, err := u.db.W.ExecContext(ctx, "DELETE FROM uploads WHERE id = ?", id); err != nil {
		return err
	}
	u.Forget(id)
	if err := u.store.root.Remove(tmpName(id)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// PurgeExpired removes abandoned uploads, and temporary files that no
// session refers to any more (left behind by a crash).
func (u *Uploads) PurgeExpired(ctx context.Context) error {
	now := u.now()
	rows, err := u.db.R.QueryContext(ctx, "SELECT id FROM uploads WHERE expires_at <= ?", now.Unix())
	if err != nil {
		return err
	}
	var expired []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		expired = append(expired, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range expired {
		if err := u.Remove(ctx, id); err != nil {
			return err
		}
	}

	d, err := u.store.root.Open("tmp")
	if err != nil {
		return err
	}
	defer d.Close()
	entries, err := d.ReadDir(-1)
	if err != nil {
		return err
	}
	for _, e := range entries {
		info, err := e.Info()
		// Leave young files alone: a session being created right now has
		// its file before its row.
		if err != nil || now.Sub(info.ModTime()) < time.Hour {
			continue
		}
		var n int
		if err := u.db.R.QueryRowContext(ctx, "SELECT count(*) FROM uploads WHERE id = ?", e.Name()).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			u.store.root.Remove("tmp/" + e.Name())
		}
	}
	return nil
}

// SetClock replaces the time source (tests only).
func (u *Uploads) SetClock(now func() time.Time) { u.now = now }
