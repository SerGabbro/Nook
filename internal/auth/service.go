package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"nook/internal/audit"
	"nook/internal/db"
	"nook/internal/httpx"
)

// Service holds what the auth handlers and middleware need.
type Service struct {
	db      *db.DB
	log     *slog.Logger
	audit   *audit.Log
	proxies httpx.Proxies
	limiter *httpx.Backoff
	now     func() time.Time
}

// New returns the auth service.
func New(database *db.DB, log *slog.Logger, auditLog *audit.Log, proxies httpx.Proxies) *Service {
	s := &Service{db: database, log: log, audit: auditLog, proxies: proxies, now: time.Now}
	s.limiter = httpx.NewBackoff(func() time.Time { return s.now() })
	return s
}

// SetClock replaces the time source (tests only).
func (s *Service) SetClock(now func() time.Time) { s.now = now }

type identityKey struct{}

// FromContext returns the signed-in identity put there by RequireSession.
// It panics if the route is not behind that middleware: that is a wiring
// bug, and failing loudly beats serving a request without a user.
func FromContext(ctx context.Context) *Identity {
	id, ok := ctx.Value(identityKey{}).(*Identity)
	if !ok {
		panic("auth: handler is not behind RequireSession")
	}
	return id
}

// ClientIP is the TCP peer. Forwarding headers are never trusted on the
// private listener (there is no reverse proxy in front of it).
func ClientIP(r *http.Request) string {
	addr, ok := httpx.PeerAddr(r)
	if !ok {
		return ""
	}
	return addr.String()
}

// RequireSession lets only signed-in users through. A user who still has a
// temporary password is stopped here too: until they pick their own, the
// only things they may do are the routes wrapped in RequireSessionPending.
func (s *Service) RequireSession(next http.Handler) http.Handler {
	return s.session(next, false)
}

// RequireSessionPending is RequireSession without the "must change
// password" gate. Use it only for: who am I, change password, sign out.
func (s *Service) RequireSessionPending(next http.Handler) http.Handler {
	return s.session(next, true)
}

// RequireAdmin lets only signed-in administrators through.
func (s *Service) RequireAdmin(next http.Handler) http.Handler {
	return s.session(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !FromContext(r.Context()).User.IsAdmin {
			httpx.Error(w, http.StatusForbidden, "forbidden", "Administrator access is required.")
			return
		}
		next.ServeHTTP(w, r)
	}), false)
}

func (s *Service) session(next http.Handler, allowPending bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, err := s.identify(r)
		if errors.Is(err, errNoSession) {
			httpx.Error(w, http.StatusUnauthorized, "unauthenticated", "Please sign in.")
			return
		}
		if err != nil {
			s.internal(w, r, err)
			return
		}
		if id.User.MustChangePassword && !allowPending {
			httpx.Error(w, http.StatusForbidden, "password_change_required", "Choose a new password to continue.")
			return
		}
		// Responses to signed-in users are personal; never let a cache keep them.
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), identityKey{}, id)))
	})
}

func (s *Service) internal(w http.ResponseWriter, r *http.Request, err error) {
	s.log.Error("auth: internal error", "id", httpx.RequestID(r.Context()), "err", err)
	httpx.Error(w, http.StatusInternalServerError, "internal", "Internal server error.")
}

type userJSON struct {
	ID                 int64  `json:"id"`
	Username           string `json:"username"`
	IsAdmin            bool   `json:"isAdmin"`
	MustChangePassword bool   `json:"mustChangePassword"`
	Theme              string `json:"theme"`
}

type meResponse struct {
	User userJSON `json:"user"`
	// Notice is a one-time message (e.g. "an administrator reset your
	// password"); it is only present in the login response.
	Notice string `json:"notice,omitempty"`
}

func toJSON(u User) userJSON {
	return userJSON{ID: u.ID, Username: u.Username, IsAdmin: u.IsAdmin, MustChangePassword: u.MustChangePassword, Theme: u.Theme}
}

// HandleLogin is POST /api/auth/login {username, password}.
func (s *Service) HandleLogin(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if !httpx.DecodeJSON(w, r, &in) {
		return
	}
	ctx := r.Context()
	ip := ClientIP(r)
	name := strings.ToLower(strings.TrimSpace(in.Username))
	if len(name) > 64 {
		name = name[:64]
	}
	ipKey, userKey := "ip:"+ip, "user:"+name
	if wait := max(s.limiter.RetryAfter(ipKey), s.limiter.RetryAfter(userKey)); wait > 0 {
		httpx.TooMany(w, wait)
		return
	}

	var u User
	var hash string
	var notice sql.NullString
	err := s.db.R.QueryRowContext(ctx,
		"SELECT "+userColumns+", password_hash, admin_reset_notice FROM users WHERE username = ?", name).
		Scan(&u.ID, &u.Username, &u.IsAdmin, &u.Disabled, &u.VolumeID, &u.MustChangePassword, &u.Theme, &u.CreatedAt, &hash, &notice)
	found := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		s.internal(w, r, err)
		return
	}

	var ok, rehash bool
	if found {
		ok, rehash = VerifyPassword(in.Password, hash)
	} else {
		// Spend the same time as for a real user: no hint that the name is unknown.
		VerifyPassword(in.Password, dummyHash())
	}
	if !ok || u.Disabled {
		s.limiter.Fail(ipKey)
		s.limiter.Fail(userKey)
		reason := "bad_credentials"
		if ok && u.Disabled {
			reason = "account_disabled"
		}
		s.audit.Record(ctx, u.ID, ip, "login_failed", map[string]any{"username": name, "reason": reason})
		// One message for unknown user, wrong password and disabled account.
		httpx.Error(w, http.StatusUnauthorized, "invalid_credentials", "Wrong username or password.")
		return
	}
	// Only the per-user counter is reset: resetting the per-IP one would let
	// an attacker with one valid account wipe their own guessing record.
	s.limiter.Reset(userKey)

	if rehash {
		if newHash, err := HashPassword(in.Password); err == nil {
			if _, err := s.db.W.ExecContext(ctx, "UPDATE users SET password_hash = ? WHERE id = ?", newHash, u.ID); err != nil {
				s.log.Warn("auth: could not upgrade password hash", "err", err)
			}
		}
	}

	// Rotate: a session that was already in this browser is not reused.
	if old, err := r.Cookie(CookieName); err == nil && old.Value != "" {
		s.db.W.ExecContext(ctx, "DELETE FROM sessions WHERE token_hash = ?", HashToken(old.Value))
	}
	if _, err := s.createSession(ctx, w, r, u.ID); err != nil {
		s.internal(w, r, err)
		return
	}
	resp := meResponse{User: toJSON(u)}
	if notice.Valid && notice.String != "" {
		resp.Notice = notice.String
		// Shown once: clear it now that it is on its way to the user.
		if _, err := s.db.W.ExecContext(ctx, "UPDATE users SET admin_reset_notice = NULL WHERE id = ?", u.ID); err != nil {
			s.log.Warn("auth: could not clear reset notice", "err", err)
		}
	}
	s.audit.Record(ctx, u.ID, ip, "login", nil)
	httpx.WriteJSON(w, http.StatusOK, resp)
}

// HandleLogout is POST /api/auth/logout.
func (s *Service) HandleLogout(w http.ResponseWriter, r *http.Request) {
	id := FromContext(r.Context())
	if _, err := s.db.W.ExecContext(r.Context(), "DELETE FROM sessions WHERE token_hash = ?", id.sessionHash); err != nil {
		s.internal(w, r, err)
		return
	}
	s.clearCookie(w, r)
	s.audit.Record(r.Context(), id.User.ID, ClientIP(r), "logout", nil)
	w.WriteHeader(http.StatusNoContent)
}

// HandleMe is GET /api/me.
func (s *Service) HandleMe(w http.ResponseWriter, r *http.Request) {
	httpx.WriteJSON(w, http.StatusOK, meResponse{User: toJSON(FromContext(r.Context()).User)})
}

// HandleChangePassword is POST /api/me/password {currentPassword, newPassword}.
// It ends every session of the user and starts a fresh one for this browser.
func (s *Service) HandleChangePassword(w http.ResponseWriter, r *http.Request) {
	var in struct {
		CurrentPassword string `json:"currentPassword"`
		NewPassword     string `json:"newPassword"`
	}
	if !httpx.DecodeJSON(w, r, &in) {
		return
	}
	ctx := r.Context()
	id := FromContext(ctx)
	ip := ClientIP(r)

	// A stolen session must not allow unlimited guesses at the password.
	key := fmt.Sprintf("password:%d", id.User.ID)
	if wait := s.limiter.RetryAfter(key); wait > 0 {
		httpx.TooMany(w, wait)
		return
	}
	var hash string
	if err := s.db.R.QueryRowContext(ctx, "SELECT password_hash FROM users WHERE id = ?", id.User.ID).Scan(&hash); err != nil {
		s.internal(w, r, err)
		return
	}
	if ok, _ := VerifyPassword(in.CurrentPassword, hash); !ok {
		s.limiter.Fail(key)
		s.audit.Record(ctx, id.User.ID, ip, "password_change_failed", nil)
		httpx.Error(w, http.StatusForbidden, "wrong_password", "The current password is not correct.")
		return
	}
	s.limiter.Reset(key)
	if in.NewPassword == in.CurrentPassword {
		httpx.Error(w, http.StatusBadRequest, "weak_password", "The new password must be different from the current one.")
		return
	}
	err := SetPassword(ctx, s.db, id.User.ID, id.User.Username, in.NewPassword, false, "")
	var policy *PolicyError
	if errors.As(err, &policy) {
		httpx.Error(w, http.StatusBadRequest, "weak_password", policy.Message)
		return
	}
	if err != nil {
		s.internal(w, r, err)
		return
	}
	// SetPassword signed the user out everywhere; sign this browser back in.
	if _, err := s.createSession(ctx, w, r, id.User.ID); err != nil {
		s.internal(w, r, err)
		return
	}
	s.audit.Record(ctx, id.User.ID, ip, "password_change", nil)
	u := id.User
	u.MustChangePassword = false
	httpx.WriteJSON(w, http.StatusOK, meResponse{User: toJSON(u)})
}

// HandleSetTheme is PUT /api/me/theme {theme}.
func (s *Service) HandleSetTheme(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Theme string `json:"theme"`
	}
	if !httpx.DecodeJSON(w, r, &in) {
		return
	}
	if in.Theme != "system" && in.Theme != "light" && in.Theme != "dark" {
		httpx.Error(w, http.StatusBadRequest, "bad_request", "Theme must be system, light or dark.")
		return
	}
	id := FromContext(r.Context())
	if _, err := s.db.W.ExecContext(r.Context(), "UPDATE users SET theme = ? WHERE id = ?", in.Theme, id.User.ID); err != nil {
		s.internal(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// HandleListSessions is GET /api/me/sessions.
func (s *Service) HandleListSessions(w http.ResponseWriter, r *http.Request) {
	list, err := s.ListSessions(r.Context(), FromContext(r.Context()))
	if err != nil {
		s.internal(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"sessions": list})
}

// HandleRevokeSession is DELETE /api/me/sessions/{id}.
func (s *Service) HandleRevokeSession(w http.ResponseWriter, r *http.Request) {
	id := FromContext(r.Context())
	sid := r.PathValue("id")
	if len(sid) != sessionIDLen || strings.Trim(sid, "0123456789abcdef") != "" {
		httpx.Error(w, http.StatusNotFound, "not_found", "No such session.")
		return
	}
	// The user_id condition is what keeps users from revoking each other's sessions.
	res, err := s.db.W.ExecContext(r.Context(),
		"DELETE FROM sessions WHERE user_id = ? AND substr(token_hash, 1, ?) = ?", id.User.ID, sessionIDLen, sid)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		httpx.Error(w, http.StatusNotFound, "not_found", "No such session.")
		return
	}
	if sid == id.sessionHash[:sessionIDLen] {
		s.clearCookie(w, r)
	}
	s.audit.Record(r.Context(), id.User.ID, ClientIP(r), "session_revoke", map[string]any{"session": sid})
	w.WriteHeader(http.StatusNoContent)
}

// HandleRevokeOtherSessions is POST /api/me/sessions/revoke-others
// ("sign out everywhere else").
func (s *Service) HandleRevokeOtherSessions(w http.ResponseWriter, r *http.Request) {
	id := FromContext(r.Context())
	res, err := s.db.W.ExecContext(r.Context(), "DELETE FROM sessions WHERE user_id = ? AND token_hash <> ?", id.User.ID, id.sessionHash)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	n, _ := res.RowsAffected()
	s.audit.Record(r.Context(), id.User.ID, ClientIP(r), "session_revoke_others", map[string]any{"count": n})
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"revoked": n})
}
