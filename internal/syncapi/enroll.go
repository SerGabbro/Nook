package syncapi

import (
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"errors"
	"net/http"
	"regexp"
	"strings"

	"nook/internal/auth"
	"nook/internal/httpx"
	"nook/internal/storage"
)

// codeAlphabet has no 0/O or 1/I/L: the code is read off a terminal and
// compared by eye with the one in the browser.
const codeAlphabet = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"

// newCode returns 8 characters of codeAlphabet.
func newCode() string {
	b := make([]byte, 8)
	for i := range b {
		for {
			var x [1]byte
			if _, err := rand.Read(x[:]); err != nil {
				panic(err)
			}
			// Rejection sampling: a plain modulo would favour some letters.
			if int(x[0]) < 256-256%len(codeAlphabet) {
				b[i] = codeAlphabet[int(x[0])%len(codeAlphabet)]
				break
			}
		}
	}
	return string(b)
}

// showCode is how a code is displayed: "K7QD-M2XP".
func showCode(code string) string { return code[:4] + "-" + code[4:] }

// readCode undoes showCode and whatever a person may have typed around it.
func readCode(s string) string {
	return strings.ToUpper(strings.NewReplacer("-", "", " ", "").Replace(s))
}

var platformRE = regexp.MustCompile(`^[a-z0-9]{1,16}$`)

// baseURL is the address of the private listener as devices and browsers
// know it: the configured one, else wherever this request came in.
func (s *Service) baseURL(r *http.Request) string {
	if s.cfg.PrivateURL != "" {
		return s.cfg.PrivateURL
	}
	scheme := "http"
	if s.proxies.IsHTTPS(r) {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

// HandleEnroll is POST /api/sync/v1/enroll {name, platform, version}: a
// daemon asks to be connected. Nothing is granted here; somebody signed in
// has to approve the code in a browser.
func (s *Service) HandleEnroll(w http.ResponseWriter, r *http.Request) {
	if !s.enrollStart.Allow(s.proxies.ClientIP(r)) {
		httpx.TooMany(w, 0)
		return
	}
	var in struct {
		Name     string `json:"name"`
		Platform string `json:"platform"`
		Version  string `json:"version"`
	}
	if !httpx.DecodeJSON(w, r, &in) {
		return
	}
	name := cleanLabel(in.Name, maxNameRunes)
	if name == "" {
		name = "Unnamed device"
	}
	version := cleanLabel(in.Version, 32)
	if !platformRE.MatchString(in.Platform) {
		s.fail(w, r, &invalid{"Unknown platform."})
		return
	}
	ctx := r.Context()
	now := s.now()
	var pending int
	if err := s.db.R.QueryRowContext(ctx, "SELECT count(*) FROM device_enrollments WHERE expires_at > ?", now.Unix()).Scan(&pending); err != nil {
		s.fail(w, r, err)
		return
	}
	if pending >= maxPendingEnroll {
		httpx.TooMany(w, 0)
		return
	}
	id, code := storage.NewID(), newCode()
	secret, secretHash := newToken()
	if _, err := s.db.W.ExecContext(ctx,
		"INSERT INTO device_enrollments(id, code, poll_secret_hash, name, platform, version, expires_at) VALUES (?, ?, ?, ?, ?, ?, ?)",
		id, code, secretHash, name, in.Platform, version, now.Add(enrollTTL).Unix()); err != nil {
		s.fail(w, r, err) // includes the one-in-a-trillion code collision: the daemon just tries again
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{
		"enrollId": id, "code": showCode(code), "pollSecret": secret,
		"approveUrl": s.baseURL(r) + "/devices/approve/" + showCode(code),
		"expiresIn":  int(enrollTTL.Seconds()), "interval": 2,
	})
}

// HandleEnrollPoll is POST /api/sync/v1/enroll/{enrollId}/poll {pollSecret}.
// Until someone approves it answers "pending". The first poll after the
// approval creates the device and returns its token, once: the enrollment
// is gone afterwards and the token exists only as a hash.
func (s *Service) HandleEnrollPoll(w http.ResponseWriter, r *http.Request) {
	if !s.enrollPoll.Allow(s.proxies.ClientIP(r)) {
		httpx.TooMany(w, 0)
		return
	}
	var in struct {
		PollSecret string `json:"pollSecret"`
	}
	if !httpx.DecodeJSON(w, r, &in) {
		return
	}
	ctx := r.Context()
	id := r.PathValue("enrollId")
	var secretHash, name, platform, version string
	var approvedBy sql.NullInt64
	var expires int64
	err := s.db.R.QueryRowContext(ctx,
		"SELECT poll_secret_hash, name, platform, version, approved_by, expires_at FROM device_enrollments WHERE id = ?", id).
		Scan(&secretHash, &name, &platform, &version, &approvedBy, &expires)
	// Unknown, expired, cancelled, wrong secret: all the same answer.
	if errors.Is(err, sql.ErrNoRows) || (err == nil && (expires <= s.now().Unix() ||
		subtle.ConstantTimeCompare([]byte(auth.HashToken(in.PollSecret)), []byte(secretHash)) != 1)) {
		err = errNoEnrollment
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !approvedBy.Valid {
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"status": "pending"})
		return
	}
	owner, err := auth.UserByID(ctx, s.db, approvedBy.Int64)
	if err != nil {
		s.fail(w, r, cmpErr(errors.Is(err, auth.ErrNoSuchUser), errNoEnrollment, err))
		return
	}
	token, tokenHash := newToken()
	var deviceID int64
	err = s.db.InTx(ctx, func(tx *sql.Tx) error {
		// Deleting first makes "once" hold even for two polls at the same instant.
		res, err := tx.ExecContext(ctx, "DELETE FROM device_enrollments WHERE id = ?", id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return errNoEnrollment
		}
		res, err = tx.ExecContext(ctx, "INSERT INTO devices(user_id, name, platform, version, token_hash, created_at) VALUES (?, ?, ?, ?, ?, ?)",
			owner.ID, name, platform, version, tokenHash, s.now().Unix())
		if err != nil {
			return err
		}
		deviceID, err = res.LastInsertId()
		return err
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.audit.Record(ctx, owner.ID, s.proxies.ClientIP(r), "device_enroll", map[string]any{"device": deviceID, "name": name, "platform": platform})
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"status": "approved", "token": token, "deviceId": deviceID, "name": name, "user": owner.Username,
	})
}

func cmpErr(cond bool, yes, no error) error {
	if cond {
		return yes
	}
	return no
}

// pendingEnrollment finds the enrollment a signed-in user typed or followed
// the code of. Wrong codes are counted per user: codes are short, and
// approving a stranger's device is exactly what must not happen by guessing.
func (s *Service) pendingEnrollment(w http.ResponseWriter, r *http.Request) (id, name, platform, version string, expires int64, ok bool) {
	ctx := r.Context()
	user := auth.FromContext(ctx).User
	key := "user:" + user.Username
	if s.codeGuesses.RetryAfter(key) > 0 {
		httpx.TooMany(w, 0)
		return
	}
	err := s.db.R.QueryRowContext(ctx,
		"SELECT id, name, platform, version, expires_at FROM device_enrollments WHERE code = ? AND approved_by IS NULL AND expires_at > ?",
		readCode(r.PathValue("code")), s.now().Unix()).Scan(&id, &name, &platform, &version, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		s.codeGuesses.Fail(key)
		err = errNoEnrollment
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	return id, name, platform, version, expires, true
}

// HandleEnrollmentInfo is GET /api/sync/enrollments/{code}: what the
// approval page shows, so the user can compare it with their terminal.
func (s *Service) HandleEnrollmentInfo(w http.ResponseWriter, r *http.Request) {
	_, name, platform, version, expires, ok := s.pendingEnrollment(w, r)
	if !ok {
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"code": showCode(readCode(r.PathValue("code"))), "name": name, "platform": platform, "version": version, "expiresAt": expires,
	})
}

// HandleEnrollmentApprove is POST /api/sync/enrollments/{code}/approve: the
// device will sync for the user who approves.
func (s *Service) HandleEnrollmentApprove(w http.ResponseWriter, r *http.Request) {
	id, name, platform, _, _, ok := s.pendingEnrollment(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	user := auth.FromContext(ctx).User
	res, err := s.db.W.ExecContext(ctx, "UPDATE device_enrollments SET approved_by = ? WHERE id = ? AND approved_by IS NULL AND expires_at > ?",
		user.ID, id, s.now().Unix())
	if err == nil {
		if n, _ := res.RowsAffected(); n == 0 {
			err = errNoEnrollment
		}
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.audit.Record(ctx, user.ID, auth.ClientIP(r), "device_approve", map[string]any{"name": name, "platform": platform})
	w.WriteHeader(http.StatusNoContent)
}

// HandleEnrollmentCancel is DELETE /api/sync/enrollments/{code}: "this is
// not my device". The daemon's next poll finds nothing.
func (s *Service) HandleEnrollmentCancel(w http.ResponseWriter, r *http.Request) {
	id, _, _, _, _, ok := s.pendingEnrollment(w, r)
	if !ok {
		return
	}
	if _, err := s.db.W.ExecContext(r.Context(), "DELETE FROM device_enrollments WHERE id = ? AND approved_by IS NULL", id); err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
