package trash

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"time"

	"nook/internal/db"
	"nook/internal/files"
	"nook/internal/httpx"
	"nook/internal/index"
	"nook/internal/names"
	"nook/internal/storage"
	"nook/internal/volumes"
)

// Service holds what the trash handlers and the purge job need.
type Service struct {
	db      *db.DB
	log     *slog.Logger
	store   *storage.Store
	volumes *volumes.Resolver
	days    int
	now     func() time.Time
}

// New returns the trash service; days is NOOK_TRASH_DAYS.
func New(database *db.DB, log *slog.Logger, store *storage.Store, resolver *volumes.Resolver, days int) *Service {
	return &Service{db: database, log: log, store: store, volumes: resolver, days: days, now: time.Now}
}

// SetClock replaces the time source (tests only).
func (s *Service) SetClock(now func() time.Time) { s.now = now }

var errNoItem = errors.New("no such trash item")

func (s *Service) fail(w http.ResponseWriter, r *http.Request, err error) {
	var nameErr *names.NameError
	switch {
	case errors.Is(err, volumes.ErrNotFound):
		httpx.Error(w, http.StatusNotFound, "not_found", "No such volume.")
	case errors.Is(err, volumes.ErrReadOnly):
		httpx.Error(w, http.StatusForbidden, "read_only", "You can view this space but not change it.")
	case errors.Is(err, errNoItem), errors.Is(err, storage.ErrNotFound):
		httpx.Error(w, http.StatusNotFound, "not_found", "That item is no longer in the trash.")
	case errors.Is(err, files.ErrCaseClash), errors.Is(err, files.ErrParentIsFile), errors.Is(err, storage.ErrExists), errors.As(err, &nameErr):
		httpx.Error(w, http.StatusConflict, "cannot_restore", "This item cannot be put back because its original folder is no longer available.")
	default:
		if r.Context().Err() == nil {
			s.log.Error("trash: internal error", "id", httpx.RequestID(r.Context()), "err", err)
		}
		httpx.Error(w, http.StatusInternalServerError, "internal", "Internal server error.")
	}
}

type itemJSON struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	OriginalPath string `json:"originalPath"`
	IsDir        bool   `json:"isDir"`
	Size         int64  `json:"size"`
	DeletedAt    int64  `json:"deletedAt"` // unix seconds
	ExpiresAt    int64  `json:"expiresAt"` // when it will be purged
	DeletedBy    string `json:"deletedBy"` // a username, or a device name for sync deletions
	ByDevice     bool   `json:"byDevice"`
}

// HandleList is GET /api/trash?vol=.
func (s *Service) HandleList(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	vol, err := s.volumes.Resolve(ctx, r.URL.Query().Get("vol"), false)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	rows, err := s.db.R.QueryContext(ctx, `
		SELECT t.id, t.original_path, t.is_dir, t.size, t.deleted_at, COALESCE(d.name, u.username, ''), d.id IS NOT NULL
		FROM trash t
		LEFT JOIN users u ON u.id = t.deleted_by_user
		LEFT JOIN devices d ON d.id = t.deleted_by_device
		WHERE t.volume_id = ? ORDER BY t.deleted_at DESC, t.id`, vol.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	defer rows.Close()
	items := []itemJSON{}
	var total int64
	for rows.Next() {
		var it itemJSON
		if err := rows.Scan(&it.ID, &it.OriginalPath, &it.IsDir, &it.Size, &it.DeletedAt, &it.DeletedBy, &it.ByDevice); err != nil {
			s.fail(w, r, err)
			return
		}
		_, it.Name = names.Split(it.OriginalPath)
		it.ExpiresAt = it.DeletedAt + int64(s.days)*86400
		total += it.Size
		items = append(items, it)
	}
	if err := rows.Err(); err != nil {
		s.fail(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": items, "size": total, "days": s.days, "canWrite": vol.CanWrite})
}

type idsRequest struct {
	Vol string   `json:"vol"`
	IDs []string `json:"ids"`
}

// decodeIDs reads {vol, ids[]} and resolves the volume for writing.
func (s *Service) decodeIDs(w http.ResponseWriter, r *http.Request) (*volumes.Volume, []string, bool) {
	var in idsRequest
	if !httpx.DecodeJSON(w, r, &in) {
		return nil, nil, false
	}
	vol, err := s.volumes.Resolve(r.Context(), in.Vol, true)
	if err != nil {
		s.fail(w, r, err)
		return nil, nil, false
	}
	if len(in.IDs) == 0 || len(in.IDs) > 1000 {
		httpx.Error(w, http.StatusBadRequest, "bad_request", "Invalid request.")
		return nil, nil, false
	}
	for _, id := range in.IDs {
		if !storage.ValidID(id) {
			s.fail(w, r, errNoItem)
			return nil, nil, false
		}
	}
	return vol, in.IDs, true
}

// HandleRestore is POST /api/trash/restore {vol, ids[]}. Each item goes back
// to where it was; missing parent folders are recreated, and if something
// else now has its name it comes back as "name (restored).ext".
func (s *Service) HandleRestore(w http.ResponseWriter, r *http.Request) {
	vol, ids, ok := s.decodeIDs(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	defer s.store.Lock(vol.ID)()
	restored := []string{}
	for _, id := range ids {
		p, err := s.restore(ctx, vol, id)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		restored = append(restored, p)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"restored": restored})
}

func (s *Service) restore(ctx context.Context, vol *volumes.Volume, id string) (string, error) {
	var original string
	// volume_id in the condition: an ID from another volume's trash finds nothing.
	err := s.db.R.QueryRowContext(ctx, "SELECT original_path FROM trash WHERE id = ? AND volume_id = ?", id, vol.ID).Scan(&original)
	if errors.Is(err, sql.ErrNoRows) {
		return "", errNoItem
	}
	if err != nil {
		return "", err
	}
	dest, err := s.freeName(ctx, vol.ID, original)
	if err != nil {
		return "", err
	}
	dirs, err := files.MissingDirs(ctx, s.db.R, vol.ID, dest)
	if err != nil {
		return "", err
	}
	entries, err := files.MakeDirs(vol.FS, dirs)
	if err != nil {
		return "", err
	}
	if err := vol.FS.RestoreFromTrash(id, dest); err != nil {
		return "", err
	}
	// Index what came back. Hashes are reused from the tombstones left at
	// deletion when size and time still match, so restoring a large folder
	// does not mean reading it all again.
	parent, _ := names.Split(dest)
	err = vol.FS.Walk(dest, func(rel string, info storage.Info, _ func() (*os.File, error)) error {
		p := names.Join(parent, rel)
		e := index.Entry{Path: p, IsDir: info.IsDir, Size: info.Size, Mtime: info.Mtime.UnixMilli()}
		if !info.IsDir {
			was := original + p[len(dest):]
			if sha, ok := index.Reuse(ctx, s.db.R, vol.ID, was, e.Size, e.Mtime); ok {
				e.Sha256 = sha
			} else if e.Sha256, _, err = vol.FS.HashFile(p); err != nil {
				return err
			}
		}
		entries = append(entries, e)
		return nil
	})
	if err != nil {
		return "", err
	}
	tx, err := s.db.W.BeginTx(context.WithoutCancel(ctx), nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if err := index.Put(ctx, tx, vol.ID, entries...); err != nil {
		return "", err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM trash WHERE id = ?", id); err != nil {
		return "", err
	}
	return dest, tx.Commit()
}

// freeName returns original if nothing is there, otherwise the first free
// "name (restored).ext", "name (restored 2).ext", …
func (s *Service) freeName(ctx context.Context, volumeID int64, original string) (string, error) {
	for n := 0; n < 100; n++ {
		candidate := original
		switch {
		case n == 1:
			candidate = names.WithSuffix(original, " (restored)")
		case n > 1:
			candidate = names.WithSuffix(original, fmt.Sprintf(" (restored %d)", n))
		}
		p, err := names.CleanPath(candidate)
		if err != nil {
			return "", err
		}
		if _, taken, err := index.Lookup(ctx, s.db.R, volumeID, p); err != nil {
			return "", err
		} else if !taken {
			return p, nil
		}
	}
	return "", storage.ErrExists
}

// HandleDelete is POST /api/trash/delete {vol, ids[]}: erase for good.
func (s *Service) HandleDelete(w http.ResponseWriter, r *http.Request) {
	vol, ids, ok := s.decodeIDs(w, r)
	if !ok {
		return
	}
	defer s.store.Lock(vol.ID)()
	deleted := 0
	for _, id := range ids {
		n, err := s.erase(r.Context(), vol.FS, vol.ID, id)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		deleted += n
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": deleted})
}

// HandleEmpty is POST /api/trash/empty {vol}: erase everything in the trash.
func (s *Service) HandleEmpty(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Vol string `json:"vol"`
	}
	if !httpx.DecodeJSON(w, r, &in) {
		return
	}
	ctx := r.Context()
	vol, err := s.volumes.Resolve(ctx, in.Vol, true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	defer s.store.Lock(vol.ID)()
	ids, err := s.ids(ctx, "SELECT id FROM trash WHERE volume_id = ?", vol.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	deleted := 0
	for _, id := range ids {
		n, err := s.erase(ctx, vol.FS, vol.ID, id)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		deleted += n
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": deleted})
}

// erase removes one item from disk and from the table. The row goes first:
// if the process dies in between, what is left is an unlisted directory in
// trash/, never a listed item whose data is half gone.
func (s *Service) erase(ctx context.Context, fs *storage.VolumeFS, volumeID int64, id string) (int, error) {
	res, err := s.db.W.ExecContext(context.WithoutCancel(ctx), "DELETE FROM trash WHERE id = ? AND volume_id = ?", id, volumeID)
	if err != nil {
		return 0, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return 0, nil // already gone, or not this volume's: nothing to do
	}
	return 1, fs.RemoveTrash(id)
}

func (s *Service) ids(ctx context.Context, query string, args ...any) ([]string, error) {
	rows, err := s.db.R.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// PurgeExpired erases items that have been in the trash longer than
// NOOK_TRASH_DAYS. It is run by the scheduler.
func (s *Service) PurgeExpired(ctx context.Context) error {
	cutoff := s.now().Unix() - int64(s.days)*86400
	rows, err := s.db.R.QueryContext(ctx, "SELECT id, volume_id FROM trash WHERE deleted_at <= ?", cutoff)
	if err != nil {
		return err
	}
	type item struct {
		id     string
		volume int64
	}
	var items []item
	for rows.Next() {
		var it item
		if err := rows.Scan(&it.id, &it.volume); err != nil {
			rows.Close()
			return err
		}
		items = append(items, it)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, it := range items {
		fs, err := s.store.Volume(it.volume)
		if err != nil {
			return err
		}
		unlock := s.store.Lock(it.volume)
		_, err = s.erase(ctx, fs, it.volume, it.id)
		unlock()
		if err != nil {
			return err
		}
	}
	if len(items) > 0 {
		s.log.Info("trash: purged expired items", "count", len(items))
	}
	return nil
}
