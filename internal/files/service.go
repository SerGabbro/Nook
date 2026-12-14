package files

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"nook/internal/db"
	"nook/internal/httpx"
	"nook/internal/index"
	"nook/internal/names"
	"nook/internal/storage"
	"nook/internal/volumes"
)

// Service holds what the Cloud handlers need.
type Service struct {
	db      *db.DB
	log     *slog.Logger
	store   *storage.Store
	uploads *storage.Uploads
	volumes *volumes.Resolver
	now     func() time.Time
}

// New returns the Cloud service.
func New(database *db.DB, log *slog.Logger, store *storage.Store, uploads *storage.Uploads, resolver *volumes.Resolver) *Service {
	return &Service{db: database, log: log, store: store, uploads: uploads, volumes: resolver, now: time.Now}
}

var (
	errQuota      = errors.New("quota exceeded")
	errBadRequest = errors.New("bad request")
	errIntoItself = errors.New("cannot move a folder into itself")
)

var (
	// ErrCaseClash: a name differing only in letter case already exists.
	ErrCaseClash = errors.New("a name differing only in letter case exists")
	// ErrParentIsFile: part of the path is a file, not a folder.
	ErrParentIsFile = errors.New("a parent of the path is a file")
)

// fail maps an error to the uniform JSON error response.
func (s *Service) fail(w http.ResponseWriter, r *http.Request, err error) {
	var nameErr *names.NameError
	var offsetErr *storage.OffsetError
	switch {
	case errors.As(err, &nameErr):
		httpx.Error(w, http.StatusBadRequest, "invalid_name", "That name cannot be used: "+nameErr.Reason+".")
	case errors.As(err, &offsetErr):
		w.Header().Set("Upload-Offset", itoa(offsetErr.Current))
		httpx.WriteJSON(w, http.StatusConflict, map[string]any{
			"error":  map[string]string{"code": "wrong_offset", "message": "The upload is at a different position."},
			"offset": offsetErr.Current,
		})
	case errors.Is(err, volumes.ErrNotFound):
		httpx.Error(w, http.StatusNotFound, "not_found", "No such volume.")
	case errors.Is(err, volumes.ErrReadOnly):
		httpx.Error(w, http.StatusForbidden, "read_only", "You can view this space but not change it.")
	case errors.Is(err, storage.ErrNotFound):
		httpx.Error(w, http.StatusNotFound, "not_found", "No such file or folder.")
	case errors.Is(err, storage.ErrNoUpload):
		httpx.Error(w, http.StatusNotFound, "not_found", "No such upload. It may have expired.")
	case errors.Is(err, storage.ErrExists):
		httpx.Error(w, http.StatusConflict, "exists", "Something with that name already exists here.")
	case errors.Is(err, ErrCaseClash):
		httpx.Error(w, http.StatusConflict, "exists", "A file or folder with the same name in different capitals already exists here.")
	case errors.Is(err, ErrParentIsFile), errors.Is(err, storage.ErrNotDir):
		httpx.Error(w, http.StatusConflict, "not_a_folder", "Part of that path is a file, not a folder.")
	case errors.Is(err, storage.ErrIsDir):
		httpx.Error(w, http.StatusConflict, "is_a_folder", "That is a folder, not a file.")
	case errors.Is(err, storage.ErrIncomplete):
		httpx.Error(w, http.StatusConflict, "upload_incomplete", "The upload has not finished yet.")
	case errors.Is(err, storage.ErrTooLarge):
		httpx.Error(w, http.StatusRequestEntityTooLarge, "too_large", "The file is larger than allowed.")
	case errors.Is(err, storage.ErrTooManyUploads):
		httpx.Error(w, http.StatusTooManyRequests, "too_many_uploads", "Too many unfinished uploads. Wait for some to finish.")
	case errors.Is(err, errQuota):
		httpx.Error(w, http.StatusRequestEntityTooLarge, "quota_exceeded", "Not enough storage space left.")
	case errors.Is(err, errIntoItself):
		httpx.Error(w, http.StatusBadRequest, "bad_request", "A folder cannot be moved into itself.")
	case errors.Is(err, errBadRequest):
		httpx.Error(w, http.StatusBadRequest, "bad_request", "Invalid request.")
	default:
		if r.Context().Err() == nil {
			s.log.Error("files: internal error", "id", httpx.RequestID(r.Context()), "err", err)
		}
		httpx.Error(w, http.StatusInternalServerError, "internal", "Internal server error.")
	}
}

// entryJSON is how a file or folder looks in API responses.
type entryJSON struct {
	Name  string `json:"name"`
	Path  string `json:"path"`
	IsDir bool   `json:"isDir"`
	Size  int64  `json:"size"`
	Mtime int64  `json:"mtime"` // unix milliseconds
}

func toJSON(e index.Entry) entryJSON {
	_, name := names.Split(e.Path)
	return entryJSON{Name: name, Path: e.Path, IsDir: e.IsDir, Size: e.Size, Mtime: e.Mtime}
}

// checkQuota verifies that adding delta bytes keeps the volume within quota.
func (s *Service) checkQuota(ctx context.Context, q index.Querier, vol *volumes.Volume, delta int64) error {
	if !vol.Quota.Valid || delta <= 0 {
		return nil
	}
	files, trash, err := index.Usage(ctx, q, vol.ID)
	if err != nil {
		return err
	}
	if files+trash+delta > vol.Quota.Int64 {
		return errQuota
	}
	return nil
}

// MissingDirs returns the ancestors of p that do not exist yet, outermost
// first, after checking that the existing ones really are folders with
// exactly this spelling.
func MissingDirs(ctx context.Context, q index.Querier, volumeID int64, p string) ([]string, error) {
	var missing []string
	parts := strings.Split(p, "/")
	for i := 1; i < len(parts); i++ {
		dir := strings.Join(parts[:i], "/")
		e, found, err := index.Lookup(ctx, q, volumeID, dir)
		switch {
		case err != nil:
			return nil, err
		case !found:
			missing = append(missing, dir)
		case e.Path != dir:
			return nil, ErrCaseClash
		case !e.IsDir:
			return nil, ErrParentIsFile
		}
	}
	return missing, nil
}

// MakeDirs creates directories on disk and returns their index entries.
func MakeDirs(fs *storage.VolumeFS, dirs []string) ([]index.Entry, error) {
	entries := make([]index.Entry, 0, len(dirs))
	for _, d := range dirs {
		// A directory already on disk but missing from the index (out-of-band
		// change, not yet reconciled) is adopted rather than refused.
		if err := fs.Mkdir(d); err != nil && !errors.Is(err, storage.ErrExists) {
			return nil, err
		}
		info, err := fs.Stat(d)
		if err != nil {
			return nil, err
		}
		if !info.IsDir {
			return nil, ErrParentIsFile
		}
		entries = append(entries, index.Entry{Path: d, IsDir: true, Mtime: info.Mtime.UnixMilli()})
	}
	return entries, nil
}

// inTx runs fn in a write transaction.
func (s *Service) inTx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	// The filesystem change has already happened; a client going away must
	// not stop the index from recording it.
	return s.db.InTx(context.WithoutCancel(ctx), fn)
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
