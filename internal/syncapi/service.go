package syncapi

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"nook/internal/audit"
	"nook/internal/auth"
	"nook/internal/config"
	"nook/internal/db"
	"nook/internal/files"
	"nook/internal/httpx"
	"nook/internal/index"
	"nook/internal/names"
	"nook/internal/storage"
	"nook/internal/volumes"
)

const (
	// TombstoneDays is how long deletions are remembered for sync clients.
	TombstoneDays = 90

	enrollTTL        = 10 * time.Minute
	maxPendingEnroll = 200
	maxFoldersPerDev = 50
	maxNameRunes     = 64
	changesMaxLimit  = 1000
	// onlineWindow: a device seen this recently is shown as connected. The
	// daemon reports at least every 30 seconds.
	onlineWindow = 2 * time.Minute
)

// Service holds what the sync handlers need.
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
	now     func() time.Time
	// maxWait is how long a long-poll is held open.
	maxWait time.Duration

	enrollStart *httpx.Limiter // enrollments started, per address
	enrollPoll  *httpx.Limiter // enrollment polls, per address
	codeGuesses *httpx.Backoff // wrong approval codes, per user

	// configWake is closed, and replaced, whenever the configuration of any
	// device may have changed; config long-polls then look again.
	mu         sync.Mutex
	configWake chan struct{}
}

// New returns the sync service.
func New(cfg *config.Config, database *db.DB, log *slog.Logger, store *storage.Store, uploads *storage.Uploads,
	fileSvc *files.Service, resolver *volumes.Resolver, auditLog *audit.Log) *Service {
	s := &Service{
		db: database, log: log, store: store, uploads: uploads, files: fileSvc, volumes: resolver, audit: auditLog,
		proxies: httpx.Proxies{Trusted: cfg.TrustedProxies}, cfg: cfg,
		maxWait: 60 * time.Second, configWake: make(chan struct{}),
	}
	s.SetClock(time.Now)
	return s
}

// SetClock replaces the time source (tests only). It also forgets the rate limits.
func (s *Service) SetClock(now func() time.Time) {
	s.now = now
	s.enrollStart = httpx.NewLimiter(10, 10*time.Minute, now)
	s.enrollPoll = httpx.NewLimiter(600, 10*time.Minute, now) // one poll every 2 s is 300
	s.codeGuesses = httpx.NewBackoff(now)
}

// SetMaxWait shortens the long-polls (tests only).
func (s *Service) SetMaxWait(d time.Duration) { s.maxWait = d }

// WakeConfig makes every waiting config long-poll look at its device again.
// Call it after anything that changes devices or their folders.
func (s *Service) WakeConfig() {
	s.mu.Lock()
	close(s.configWake)
	s.configWake = make(chan struct{})
	s.mu.Unlock()
}

func (s *Service) configChanged() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.configWake
}

// newToken returns 32 random bytes in base64url and their SHA-256. Only the
// hash is stored: a leaked database yields no usable device token.
func newToken() (token, hash string) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err) // the system's random source is broken; nothing is safe to do
	}
	token = base64.RawURLEncoding.EncodeToString(b)
	return token, auth.HashToken(token)
}

// Device is the daemon making the current request, and the user it syncs for.
type Device struct {
	ID   int64
	Name string
	User auth.User
}

type deviceKey struct{}

// deviceFrom returns the device put in the context by RequireDevice.
func deviceFrom(ctx context.Context) *Device {
	d, ok := ctx.Value(deviceKey{}).(*Device)
	if !ok {
		panic("syncapi: handler is not behind RequireDevice")
	}
	return d
}

// RequireDevice lets only enrolled, unrevoked devices through, identified by
// "Authorization: Bearer <device token>". Cookies are not looked at: a
// browser session is never a device, and a device is never a session.
func (s *Service) RequireDevice(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dev, err := s.identify(r)
		if errors.Is(err, errNoDevice) {
			httpx.Error(w, http.StatusUnauthorized, "invalid_token", "This device is not connected. Run nook-sync up again.")
			return
		}
		if errors.Is(err, errDisabled) {
			// Not invalid_token: that makes the daemon stop for good, and an
			// account can be enabled again. It keeps asking instead.
			httpx.Error(w, http.StatusForbidden, "account_disabled", "This account is disabled. Syncing resumes when an administrator enables it.")
			return
		}
		if err != nil {
			s.fail(w, r, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), deviceKey{}, dev)))
	})
}

func (s *Service) identify(r *http.Request) (*Device, error) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || len(token) != 43 {
		return nil, errNoDevice
	}
	ctx := r.Context()
	dev := &Device{}
	var userID int64
	var lastSeen sql.NullInt64
	err := s.db.R.QueryRowContext(ctx, "SELECT id, name, user_id, last_seen_at FROM devices WHERE token_hash = ? AND revoked_at IS NULL",
		auth.HashToken(token)).Scan(&dev.ID, &dev.Name, &userID, &lastSeen)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errNoDevice
	}
	if err != nil {
		return nil, err
	}
	dev.User, err = auth.UserByID(ctx, s.db, userID)
	if errors.Is(err, auth.ErrNoSuchUser) {
		return nil, errNoDevice
	}
	if err == nil && dev.User.Disabled {
		return nil, errDisabled
	}
	if err != nil {
		return nil, err
	}
	// At most one write a minute per device, however chatty it is.
	if now := s.now().Unix(); now-lastSeen.Int64 >= 60 {
		if _, err := s.db.W.ExecContext(ctx, "UPDATE devices SET last_seen_at = ? WHERE id = ?", now, dev.ID); err != nil {
			s.log.Warn("sync: could not update last_seen_at", "device", dev.ID, "err", err)
		}
	}
	return dev, nil
}

var (
	errNoDevice      = errors.New("no such device")
	errDisabled      = errors.New("the device's user is disabled")
	errNoFolder      = errors.New("no such synced folder")
	errNoEnrollment  = errors.New("no such enrollment")
	errNoConflict    = errors.New("no such conflict")
	errPaused        = errors.New("folder is paused")
	errAccessRemoved = errors.New("no write access to the volume any more")
	errNotEmpty      = errors.New("folder is not empty")
	errBadRequest    = errors.New("bad request")
)

// invalid is a bad request with a message worth showing to the user.
type invalid struct{ message string }

func (e *invalid) Error() string { return e.message }

// taken is a 409 with a message worth showing to the user.
type taken struct{ message string }

func (e *taken) Error() string { return e.message }

// conflictError is the sync protocol's "what you based this on is not what
// is there now". Current describes what is there (nil if nothing).
type conflictError struct{ Current *entryJSON }

func (e *conflictError) Error() string { return "precondition failed" }

func (s *Service) fail(w http.ResponseWriter, r *http.Request, err error) {
	var nameErr *names.NameError
	var offsetErr *storage.OffsetError
	var inv *invalid
	var tk *taken
	var conflict *conflictError
	switch {
	case errors.As(err, &conflict):
		httpx.WriteJSON(w, http.StatusConflict, map[string]any{
			"error":   map[string]string{"code": "conflict", "message": "The file on the server is not the version this change was based on."},
			"current": conflict.Current,
		})
	case errors.Is(err, errNoDevice):
		httpx.Error(w, http.StatusNotFound, "not_found", "No such device.")
	case errors.Is(err, errNoFolder):
		httpx.Error(w, http.StatusNotFound, "no_folder", "This folder is no longer synced with this device.")
	case errors.Is(err, errNoEnrollment):
		httpx.Error(w, http.StatusNotFound, "not_found", "This code is not valid any more. Run nook-sync up again.")
	case errors.Is(err, errNoConflict):
		httpx.Error(w, http.StatusNotFound, "not_found", "No such conflict.")
	case errors.Is(err, errPaused):
		httpx.Error(w, http.StatusConflict, "paused", "Syncing this folder is paused.")
	case errors.Is(err, errAccessRemoved), errors.Is(err, volumes.ErrReadOnly):
		httpx.Error(w, http.StatusForbidden, "access_removed", "You can no longer change this shared space, so it cannot be synced.")
	case errors.Is(err, errNotEmpty):
		httpx.Error(w, http.StatusConflict, "not_empty", "The folder is not empty on the server.")
	case errors.Is(err, index.ErrCursorTooOld):
		httpx.Error(w, http.StatusGone, "resync", "This device has been away too long and must compare the whole folder again.")
	case errors.As(err, &inv):
		httpx.Error(w, http.StatusBadRequest, "invalid", inv.message)
	case errors.As(err, &tk):
		httpx.Error(w, http.StatusConflict, "exists", tk.message)
	case errors.As(err, &nameErr):
		httpx.Error(w, http.StatusBadRequest, "invalid_name", "That name cannot be used: "+nameErr.Reason+".")
	case errors.As(err, &offsetErr):
		w.Header().Set("Upload-Offset", strconv.FormatInt(offsetErr.Current, 10))
		httpx.WriteJSON(w, http.StatusConflict, map[string]any{
			"error":  map[string]string{"code": "wrong_offset", "message": "The upload is at a different position."},
			"offset": offsetErr.Current,
		})
	case errors.Is(err, volumes.ErrNotFound):
		httpx.Error(w, http.StatusNotFound, "not_found", "No such volume.")
	case errors.Is(err, storage.ErrNotFound):
		httpx.Error(w, http.StatusNotFound, "not_found", "No such file or folder.")
	case errors.Is(err, storage.ErrNoUpload):
		httpx.Error(w, http.StatusNotFound, "no_upload", "No such upload. It may have expired.")
	case errors.Is(err, storage.ErrIncomplete):
		httpx.Error(w, http.StatusConflict, "upload_incomplete", "The upload has not finished yet.")
	case errors.Is(err, storage.ErrTooLarge):
		httpx.Error(w, http.StatusRequestEntityTooLarge, "too_large", "The file is larger than allowed.")
	case errors.Is(err, storage.ErrTooManyUploads):
		httpx.Error(w, http.StatusTooManyRequests, "too_many_uploads", "Too many unfinished uploads. Wait for some to finish.")
	case errors.Is(err, files.ErrQuota):
		httpx.Error(w, http.StatusRequestEntityTooLarge, "quota_exceeded", "Not enough storage space left.")
	case errors.Is(err, storage.ErrExists), errors.Is(err, storage.ErrIsDir), errors.Is(err, storage.ErrNotDir),
		errors.Is(err, files.ErrCaseClash), errors.Is(err, files.ErrParentIsFile):
		httpx.Error(w, http.StatusConflict, "exists", "A file or folder with that name is in the way.")
	case errors.Is(err, errBadRequest), errors.Is(err, files.ErrBadRequest):
		httpx.Error(w, http.StatusBadRequest, "bad_request", "Invalid request.")
	default:
		if r.Context().Err() == nil {
			s.log.Error("sync: internal error", "id", httpx.RequestID(r.Context()), "err", err)
		}
		httpx.Error(w, http.StatusInternalServerError, "internal", "Internal server error.")
	}
}

// cleanLabel makes a short one-line label out of what a daemon or a user
// sent for a device name: control characters dropped, length capped.
func cleanLabel(s string, max int) string {
	s = strings.Join(strings.Fields(strings.ToValidUTF8(s, "")), " ")
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
	if runes := []rune(s); len(runes) > max {
		s = string(runes[:max])
	}
	return s
}

// bump raises a device's config_version: its daemon re-reads the config.
func bump(ctx context.Context, q index.Querier, deviceID int64) error {
	_, err := q.ExecContext(ctx, "UPDATE devices SET config_version = config_version + 1 WHERE id = ?", deviceID)
	return err
}

// Purge removes expired enrollments and forgets deletions older than
// TombstoneDays. Run by the scheduler.
func (s *Service) Purge(ctx context.Context) error {
	now := s.now()
	if _, err := s.db.W.ExecContext(ctx, "DELETE FROM device_enrollments WHERE expires_at <= ?", now.Unix()); err != nil {
		return err
	}
	n, err := index.PurgeTombstones(ctx, s.db, now.AddDate(0, 0, -TombstoneDays).Unix())
	if n > 0 {
		s.log.Info("sync: forgot old deletions", "count", n)
	}
	return err
}
