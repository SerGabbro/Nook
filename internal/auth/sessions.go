package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"time"
)

const (
	// CookieName is the session cookie. No __Host- prefix: that requires
	// HTTPS and the beta runs on plain HTTP inside the tailnet.
	CookieName = "nook_session"

	idleTimeout     = 7 * 24 * time.Hour  // unused sessions die after a week
	absoluteTimeout = 30 * 24 * time.Hour // every session dies after 30 days
	// touchInterval limits last_seen_at updates to one write per session per minute.
	touchInterval = time.Minute
)

// Identity is who is making the current request.
type Identity struct {
	User        User
	sessionHash string
}

// SessionInfo describes one active session in the settings page.
type SessionInfo struct {
	ID         string `json:"id"` // prefix of the token hash; enough to pick one out, useless to an attacker
	CreatedAt  int64  `json:"createdAt"`
	LastSeenAt int64  `json:"lastSeenAt"`
	IP         string `json:"ip"`
	UserAgent  string `json:"userAgent"`
	Current    bool   `json:"current"`
}

const sessionIDLen = 16

// newToken returns a fresh random token (32 bytes, base64url) and its hash.
// Only the hash is ever stored: a leaked database yields no usable session.
func newToken() (token, hash string) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand never fails on supported platforms
	}
	token = base64.RawURLEncoding.EncodeToString(b)
	return token, HashToken(token)
}

// createSession stores a new session and sets the cookie.
func (s *Service) createSession(ctx context.Context, w http.ResponseWriter, r *http.Request, userID int64) (string, error) {
	token, hash := newToken()
	now := s.now()
	ua := r.UserAgent()
	if len(ua) > 300 {
		ua = ua[:300]
	}
	_, err := s.db.W.ExecContext(ctx,
		"INSERT INTO sessions(token_hash, user_id, created_at, last_seen_at, expires_at, ip, user_agent) VALUES (?, ?, ?, ?, ?, ?, ?)",
		hash, userID, now.Unix(), now.Unix(), now.Add(absoluteTimeout).Unix(), ClientIP(r), ua)
	if err != nil {
		return "", err
	}
	http.SetCookie(w, &http.Cookie{
		Name:     CookieName,
		Value:    token,
		Path:     "/",
		MaxAge:   int(absoluteTimeout / time.Second),
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		// Secure only when the browser really is on HTTPS; otherwise it
		// would silently drop the cookie on the plain-HTTP tailnet address.
		Secure: s.proxies.IsHTTPS(r),
	})
	return hash, nil
}

func (s *Service) clearCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name: CookieName, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: s.proxies.IsHTTPS(r),
	})
}

var errNoSession = errors.New("no valid session")

// identify resolves the session cookie of r to a user.
func (s *Service) identify(r *http.Request) (*Identity, error) {
	c, err := r.Cookie(CookieName)
	if err != nil || c.Value == "" {
		return nil, errNoSession
	}
	hash := HashToken(c.Value)
	now := s.now().Unix()

	id := &Identity{sessionHash: hash}
	var lastSeen, expires int64
	u := &id.User
	err = s.db.R.QueryRowContext(r.Context(), `
		SELECT s.last_seen_at, s.expires_at,
		       u.id, u.username, u.is_admin, u.disabled, u.volume_id, u.must_change_password, u.theme, u.created_at
		FROM sessions s JOIN users u ON u.id = s.user_id
		WHERE s.token_hash = ?`, hash).
		Scan(&lastSeen, &expires, &u.ID, &u.Username, &u.IsAdmin, &u.Disabled, &u.VolumeID, &u.MustChangePassword, &u.Theme, &u.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errNoSession
	}
	if err != nil {
		return nil, err
	}
	if u.Disabled || now >= expires || now-lastSeen >= int64(idleTimeout/time.Second) {
		return nil, errNoSession
	}
	if now-lastSeen >= int64(touchInterval/time.Second) {
		if _, err := s.db.W.ExecContext(r.Context(), "UPDATE sessions SET last_seen_at = ?, ip = ? WHERE token_hash = ?", now, ClientIP(r), hash); err != nil {
			s.log.Warn("auth: could not update session last_seen_at", "err", err)
		}
	}
	return id, nil
}

// ListSessions returns the user's live sessions, most recently used first.
func (s *Service) ListSessions(ctx context.Context, id *Identity) ([]SessionInfo, error) {
	now := s.now().Unix()
	rows, err := s.db.R.QueryContext(ctx, `
		SELECT token_hash, created_at, last_seen_at, ip, user_agent FROM sessions
		WHERE user_id = ? AND expires_at > ? AND last_seen_at > ?
		ORDER BY last_seen_at DESC`, id.User.ID, now, now-int64(idleTimeout/time.Second))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SessionInfo{}
	for rows.Next() {
		var hash string
		var si SessionInfo
		if err := rows.Scan(&hash, &si.CreatedAt, &si.LastSeenAt, &si.IP, &si.UserAgent); err != nil {
			return nil, err
		}
		si.ID = hash[:sessionIDLen]
		si.Current = hash == id.sessionHash
		out = append(out, si)
	}
	return out, rows.Err()
}

// PurgeExpiredSessions deletes sessions past their idle or absolute timeout.
func (s *Service) PurgeExpiredSessions(ctx context.Context) error {
	now := s.now().Unix()
	_, err := s.db.W.ExecContext(ctx, "DELETE FROM sessions WHERE expires_at <= ? OR last_seen_at <= ?",
		now, now-int64(idleTimeout/time.Second))
	return err
}

// HashToken is how every bearer secret (session, device token, link token) is
// stored: only its SHA-256, so a copy of the database grants no access.
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}
