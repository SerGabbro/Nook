package auth

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"strings"
	"time"

	"nook/internal/db"
)

// User is an account as the rest of the server sees it.
type User struct {
	ID                 int64
	Username           string
	IsAdmin            bool
	Disabled           bool
	VolumeID           int64 // personal volume
	MustChangePassword bool
	Theme              string
	CreatedAt          int64
}

var (
	// ErrUserExists is returned when the username is taken.
	ErrUserExists = errors.New("a user with this name already exists")
	// ErrNoSuchUser is returned when a user lookup finds nothing.
	ErrNoSuchUser = errors.New("no such user")
	// ErrBadUsername is returned for names outside the allowed alphabet.
	ErrBadUsername = errors.New("usernames are 1–32 characters: lowercase letters, digits, dot, dash or underscore, starting with a letter or digit")
)

var usernameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,31}$`)

// NormalizeUsername lower-cases and validates a username.
func NormalizeUsername(s string) (string, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	if !usernameRE.MatchString(s) {
		return "", ErrBadUsername
	}
	return s, nil
}

// CreateUser creates an account together with its personal volume, in one
// transaction. mustChange marks the password as temporary.
func CreateUser(ctx context.Context, d *db.DB, username, password string, isAdmin, mustChange bool) (int64, error) {
	username, err := NormalizeUsername(username)
	if err != nil {
		return 0, err
	}
	if err := CheckPasswordPolicy(password, username); err != nil {
		return 0, err
	}
	hash, err := HashPassword(password)
	if err != nil {
		return 0, err
	}
	now := time.Now().Unix()

	tx, err := d.W.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	var exists int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM users WHERE username = ?", username).Scan(&exists); err != nil {
		return 0, err
	}
	if exists > 0 {
		return 0, ErrUserExists
	}
	res, err := tx.ExecContext(ctx, "INSERT INTO volumes(kind, name, created_at) VALUES ('user', ?, ?)", username, now)
	if err != nil {
		return 0, err
	}
	volumeID, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	res, err = tx.ExecContext(ctx,
		"INSERT INTO users(username, password_hash, is_admin, volume_id, must_change_password, created_at) VALUES (?, ?, ?, ?, ?, ?)",
		username, hash, isAdmin, volumeID, mustChange, now)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

const userColumns = "id, username, is_admin, disabled, volume_id, must_change_password, theme, created_at"

func scanUser(row interface{ Scan(...any) error }) (User, error) {
	var u User
	err := row.Scan(&u.ID, &u.Username, &u.IsAdmin, &u.Disabled, &u.VolumeID, &u.MustChangePassword, &u.Theme, &u.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return u, ErrNoSuchUser
	}
	return u, err
}

// UserByName looks an account up by (case-insensitive) username.
func UserByName(ctx context.Context, d *db.DB, username string) (User, error) {
	return scanUser(d.R.QueryRowContext(ctx, "SELECT "+userColumns+" FROM users WHERE username = ?", strings.TrimSpace(username)))
}

// UserByID looks an account up by its ID.
func UserByID(ctx context.Context, d *db.DB, id int64) (User, error) {
	return scanUser(d.R.QueryRowContext(ctx, "SELECT "+userColumns+" FROM users WHERE id = ?", id))
}

// ListUsers returns every account, ordered by name.
func ListUsers(ctx context.Context, d *db.DB) ([]User, error) {
	rows, err := d.R.QueryContext(ctx, "SELECT "+userColumns+" FROM users ORDER BY username")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// ResetNotice is shown to a user once, at their next login, after someone
// else replaced their password.
const ResetNotice = "Your password was reset by an administrator. If you did not ask for this, tell them."

// SetPassword replaces a user's password and signs them out everywhere:
// whoever knew the old password, or held a session, loses access.
// notice, if not empty, is shown to the user once at their next login.
// Sync devices are not affected; they are revoked separately.
func SetPassword(ctx context.Context, d *db.DB, userID int64, username, password string, mustChange bool, notice string) error {
	if err := CheckPasswordPolicy(password, username); err != nil {
		return err
	}
	hash, err := HashPassword(password)
	if err != nil {
		return err
	}
	tx, err := d.W.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var noticeVal any
	if notice != "" {
		noticeVal = notice
	}
	res, err := tx.ExecContext(ctx,
		"UPDATE users SET password_hash = ?, must_change_password = ?, admin_reset_notice = ? WHERE id = ?",
		hash, mustChange, noticeVal, userID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNoSuchUser
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM sessions WHERE user_id = ?", userID); err != nil {
		return err
	}
	return tx.Commit()
}
