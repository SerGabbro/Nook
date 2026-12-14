package transfers

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"nook/internal/audit"
	"nook/internal/auth"
	"nook/internal/config"
	"nook/internal/db"
	"nook/internal/files"
	"nook/internal/httpx"
	"nook/internal/names"
	"nook/internal/storage"
	"nook/internal/volumes"
)

const (
	maxFilesPerSend  = 1000
	maxTitleRunes    = 120
	maxMessageRunes  = 2000
	maxUploaderRunes = 80
	maxNotesPerLink  = 100
	minPasswordLen   = 4
	maxPasswordLen   = 128
	minLifetime      = 60 // seconds

	// Defaults of a receive link.
	defaultMaxBytes = 2 << 30
	defaultMaxFiles = 100
	maxMaxFiles     = 10000

	unlockCookieTTL = time.Hour
	resumeCookieTTL = 24 * time.Hour
)

// Service holds what the transfer handlers and the expiry job need.
type Service struct {
	db      *db.DB
	log     *slog.Logger
	store   *storage.Store
	uploads *storage.Uploads
	files   *files.Service
	volumes *volumes.Resolver
	audit   *audit.Log
	proxies httpx.Proxies
	cfg     *config.Config
	key     []byte
	now     func() time.Time

	// Password guessing on a link: failures per link and address back off
	// exponentially; attempts per link are also capped whatever the address,
	// for the case where every request seems to come from the same proxy
	// (or the attacker has many addresses).
	unlockFails    *httpx.Backoff
	unlockPerLink  *httpx.Limiter
	receivePerAddr *httpx.Limiter // upload sessions and notes through receive links, per address

	// finish serializes "check the link's limits, then store the file" for
	// receive links, so two uploads finishing together cannot both take the
	// last free slot.
	finish sync.Mutex
}

// New returns the transfer service. It reads, or creates on first start,
// the key that link tokens are derived from.
func New(cfg *config.Config, database *db.DB, log *slog.Logger, store *storage.Store, uploads *storage.Uploads,
	fileSvc *files.Service, resolver *volumes.Resolver, auditLog *audit.Log) (*Service, error) {
	key, err := loadKey(filepath.Join(cfg.DataDir, "transfer.key"))
	if err != nil {
		return nil, err
	}
	s := &Service{
		db: database, log: log, store: store, uploads: uploads, files: fileSvc, volumes: resolver, audit: auditLog,
		proxies: httpx.Proxies{Trusted: cfg.TrustedProxies}, cfg: cfg, key: key,
	}
	s.SetClock(time.Now)
	return s, nil
}

// SetClock replaces the time source (tests only). It also forgets the rate limits.
func (s *Service) SetClock(now func() time.Time) {
	s.now = now
	s.unlockFails = httpx.NewBackoff(now)
	s.unlockPerLink = httpx.NewLimiter(100, time.Hour, now)
	s.receivePerAddr = httpx.NewLimiter(600, 10*time.Minute, now)
}

// loadKey reads the 32-byte server key, creating it the first time.
//
// Why a key at all: the database stores only sha256(token), as the plan
// requires, yet the owner must be able to copy a link again later. So the
// token is not random but HMAC(key, transfer ID): the server can re-derive
// it for the owner, and a leaked database alone still reveals no link.
func loadKey(path string) ([]byte, error) {
	key, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		key = make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			return nil, err
		}
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return nil, err
		}
		_, err = f.Write(key)
		if err == nil {
			err = f.Sync() // a key lost in a power cut would orphan every link made with it
		}
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		return key, err
	}
	if err == nil && len(key) != 32 {
		err = fmt.Errorf("%s: expected 32 bytes, found %d", path, len(key))
	}
	return key, err
}

func (s *Service) mac(parts ...string) string {
	h := hmac.New(sha256.New, s.key)
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return base64.RawURLEncoding.EncodeToString(h.Sum(nil))
}

// token is the secret in a link's URL: 32 bytes, base64url.
func (s *Service) token(id string) string { return s.mac("token", id) }

// transfer is one row of the transfers table.
type transfer struct {
	Num           int64
	ID            string
	UserID        int64
	Kind          string // "send" | "receive"
	TokenHash     string
	Title         string
	Message       string
	PasswordHash  sql.NullString
	ExpiresAt     int64
	MaxDownloads  sql.NullInt64
	DownloadCount int64
	MaxBytes      sql.NullInt64
	MaxFiles      sql.NullInt64
	ReceivedBytes int64
	TargetVolume  sql.NullInt64
	TargetDir     sql.NullString
	CreatedAt     int64
	RevokedAt     sql.NullInt64
	// Inbox: a receive link whose files stay in the transfer (Transfers
	// page) instead of landing in a cloud folder.
	Inbox bool
}

const columns = `num, id, user_id, kind, token_hash, title, message, password_hash, expires_at, max_downloads, download_count,
	max_bytes, max_files, received_bytes, target_volume, target_dir, created_at, revoked_at, inbox`

func scan(row interface{ Scan(...any) error }) (transfer, error) {
	var t transfer
	err := row.Scan(&t.Num, &t.ID, &t.UserID, &t.Kind, &t.TokenHash, &t.Title, &t.Message, &t.PasswordHash, &t.ExpiresAt,
		&t.MaxDownloads, &t.DownloadCount, &t.MaxBytes, &t.MaxFiles, &t.ReceivedBytes, &t.TargetVolume, &t.TargetDir,
		&t.CreatedAt, &t.RevokedAt, &t.Inbox)
	return t, err
}

// status is "active", or why the link no longer works.
func (t *transfer) status(now time.Time) string {
	switch {
	case t.RevokedAt.Valid:
		return "revoked"
	case t.ExpiresAt <= now.Unix():
		return "expired"
	case t.Kind == "send" && t.MaxDownloads.Valid && t.DownloadCount >= t.MaxDownloads.Int64:
		return "exhausted"
	}
	return "active"
}

var (
	// errGone is every reason a public link does not work: unknown, expired,
	// revoked, used up, or its owner or target folder gone. Visitors are
	// never told which.
	errGone       = errors.New("link not available")
	errLocked     = errors.New("password required")
	errFull       = errors.New("link cannot take more files")
	errNotFound   = errors.New("no such transfer")
	errRevoked    = errors.New("transfer is revoked")
	errBadRequest = errors.New("bad request")
	errNoFiles    = errors.New("no files")
	errTooMany    = errors.New("too many files")
)

// invalid is a bad request with a message worth showing to the user.
type invalid struct{ message string }

func (e *invalid) Error() string { return e.message }

func (s *Service) fail(w http.ResponseWriter, r *http.Request, err error) {
	var nameErr *names.NameError
	var offsetErr *storage.OffsetError
	var inv *invalid
	switch {
	case errors.Is(err, errGone):
		httpx.Error(w, http.StatusNotFound, "gone", "This link is no longer available.")
	case errors.Is(err, errLocked):
		httpx.Error(w, http.StatusUnauthorized, "password_required", "This link is protected by a password.")
	case errors.Is(err, errFull):
		httpx.Error(w, http.StatusRequestEntityTooLarge, "link_full", "This link cannot accept more files.")
	case errors.Is(err, files.ErrQuota):
		httpx.Error(w, http.StatusRequestEntityTooLarge, "quota_exceeded", "Not enough storage space left.")
	case errors.Is(err, errNotFound):
		httpx.Error(w, http.StatusNotFound, "not_found", "No such transfer.")
	case errors.Is(err, errRevoked):
		httpx.Error(w, http.StatusConflict, "revoked", "This link has been revoked.")
	case errors.Is(err, errNoFiles):
		httpx.Error(w, http.StatusBadRequest, "no_files", "Add at least one file.")
	case errors.Is(err, errTooMany):
		httpx.Error(w, http.StatusBadRequest, "too_many_files", fmt.Sprintf("A transfer can hold at most %d files.", maxFilesPerSend))
	case errors.As(err, &inv):
		httpx.Error(w, http.StatusBadRequest, "invalid", inv.message)
	case errors.As(err, &nameErr):
		httpx.Error(w, http.StatusBadRequest, "invalid_name", "That name cannot be used: "+nameErr.Reason+".")
	case errors.As(err, &offsetErr):
		w.Header().Set("Upload-Offset", fmt.Sprint(offsetErr.Current))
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
	case errors.Is(err, storage.ErrIncomplete):
		httpx.Error(w, http.StatusConflict, "upload_incomplete", "The upload has not finished yet.")
	case errors.Is(err, storage.ErrTooLarge):
		httpx.Error(w, http.StatusRequestEntityTooLarge, "too_large", "The file is larger than allowed.")
	case errors.Is(err, storage.ErrTooManyUploads):
		httpx.Error(w, http.StatusTooManyRequests, "too_many_uploads", "Too many unfinished uploads. Wait for some to finish.")
	case errors.Is(err, storage.ErrExists), errors.Is(err, storage.ErrIsDir), errors.Is(err, storage.ErrNotDir),
		errors.Is(err, files.ErrCaseClash), errors.Is(err, files.ErrParentIsFile):
		httpx.Error(w, http.StatusConflict, "exists", "A file or folder with that name is in the way.")
	case errors.Is(err, errBadRequest), errors.Is(err, files.ErrBadRequest):
		httpx.Error(w, http.StatusBadRequest, "bad_request", "Invalid request.")
	default:
		if r.Context().Err() == nil {
			s.log.Error("transfers: internal error", "id", httpx.RequestID(r.Context()), "err", err)
		}
		httpx.Error(w, http.StatusInternalServerError, "internal", "Internal server error.")
	}
}

// cleanText trims s and checks it is at most max characters with no control
// characters (newlines allowed when multiline).
func cleanText(s, what string, max int, multiline bool) (string, error) {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n"))
	if !utf8.ValidString(s) || utf8.RuneCountInString(s) > max {
		return "", &invalid{fmt.Sprintf("The %s can be at most %d characters.", what, max)}
	}
	for _, r := range s {
		if unicode.IsControl(r) && !(multiline && r == '\n') {
			return "", &invalid{fmt.Sprintf("The %s contains characters that cannot be used.", what)}
		}
	}
	return s, nil
}

// lifetime validates a requested "expires in" (seconds) and returns the
// expiry time.
func (s *Service) lifetime(expiresIn int64) (int64, error) {
	if expiresIn < minLifetime || expiresIn > int64(s.cfg.TransferMaxDays)*86400 {
		return 0, &invalid{fmt.Sprintf("Links can last from one minute to %d days.", s.cfg.TransferMaxDays)}
	}
	return s.now().Unix() + expiresIn, nil
}

// passwordHash hashes an optional link password ("" = none).
func passwordHash(password string) (any, error) {
	if password == "" {
		return nil, nil
	}
	if n := utf8.RuneCountInString(password); n < minPasswordLen || len(password) > maxPasswordLen {
		return nil, &invalid{fmt.Sprintf("A link password needs %d to %d characters.", minPasswordLen, maxPasswordLen)}
	}
	return auth.HashPassword(password)
}

// PurgeExpired deletes transfers past their expiry: the row, a send link's
// stored files, a receive link's unfinished uploads. What a receive link
// already delivered stays: in its target folder, or in the inbox, where an
// expired link with files is kept (closed) until its owner deletes it.
// Run by the scheduler every 10 min.
func (s *Service) PurgeExpired(ctx context.Context) error {
	now := s.now()
	// Inbox links that received something only lose their unfinished uploads.
	kept, err := s.db.R.QueryContext(ctx, `SELECT num FROM transfers t WHERE expires_at <= ? AND inbox = 1
		AND EXISTS (SELECT 1 FROM transfer_files f WHERE f.transfer_id = t.id)
		AND EXISTS (SELECT 1 FROM uploads u WHERE u.owner_kind = 'receive' AND u.owner_id = t.num)`, now.Unix())
	if err != nil {
		return err
	}
	var closed []int64
	for kept.Next() {
		var num int64
		if err := kept.Scan(&num); err != nil {
			kept.Close()
			return err
		}
		closed = append(closed, num)
	}
	kept.Close()
	if err := kept.Err(); err != nil {
		return err
	}
	for _, num := range closed {
		if err := s.dropUploads(ctx, num); err != nil {
			return err
		}
	}

	rows, err := s.db.R.QueryContext(ctx, `SELECT num, id FROM transfers t WHERE expires_at <= ?
		AND NOT (inbox = 1 AND EXISTS (SELECT 1 FROM transfer_files f WHERE f.transfer_id = t.id))`, now.Unix())
	if err != nil {
		return err
	}
	type expired struct {
		num int64
		id  string
	}
	var gone []expired
	for rows.Next() {
		var e expired
		if err := rows.Scan(&e.num, &e.id); err != nil {
			rows.Close()
			return err
		}
		gone = append(gone, e)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, e := range gone {
		if err := s.dropUploads(ctx, e.num); err != nil {
			return err
		}
		// Row first: once it is gone nobody can start a download, and a crash
		// here leaves only a directory for the sweep below.
		if _, err := s.db.W.ExecContext(ctx, "DELETE FROM transfers WHERE num = ?", e.num); err != nil {
			return err
		}
		if err := s.store.RemoveTransfer(e.id); err != nil {
			return err
		}
	}
	if len(gone) > 0 {
		s.log.Info("transfers: deleted expired links", "count", len(gone))
	}

	// Directories without a row: a crash between the two steps above, or in
	// the middle of creating a link. Young ones may be links being created.
	dirs, err := s.store.TransferDirs()
	if err != nil {
		return err
	}
	for id, modified := range dirs {
		if now.Sub(modified) < 24*time.Hour {
			continue
		}
		var n int
		if err := s.db.R.QueryRowContext(ctx, "SELECT count(*) FROM transfers WHERE id = ?", id).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			if err := s.store.RemoveTransfer(id); err != nil {
				return err
			}
		}
	}
	return nil
}

// dropUploads cancels the unfinished uploads of a receive link.
func (s *Service) dropUploads(ctx context.Context, num int64) error {
	rows, err := s.db.R.QueryContext(ctx, "SELECT id FROM uploads WHERE owner_kind = 'receive' AND owner_id = ?", num)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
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
		if err := s.uploads.Remove(ctx, id); err != nil {
			return err
		}
	}
	return nil
}
