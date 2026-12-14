package admin

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"nook/internal/auth"
	"nook/internal/httpx"
	"nook/internal/index"
	"nook/internal/storage"
)

type userJSON struct {
	ID                 int64  `json:"id"`
	Username           string `json:"username"`
	IsAdmin            bool   `json:"isAdmin"`
	Disabled           bool   `json:"disabled"`
	MustChangePassword bool   `json:"mustChangePassword"`
	CreatedAt          int64  `json:"createdAt"`
	Quota              *int64 `json:"quota"` // bytes; null = unlimited
	Used               int64  `json:"used"`
	Trash              int64  `json:"trashUsed"`
	Devices            int    `json:"devices"`
}

// userID reads the {id} path value.
func userID(r *http.Request) (int64, error) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		return 0, errNoAccount
	}
	return id, nil
}

// loadUser returns one account with the size of its personal volume. The
// administrator sees how much a user stores, never what.
func loadUser(ctx context.Context, q index.Querier, id int64) (userJSON, int64, error) {
	var u userJSON
	var volumeID int64
	var quota sql.NullInt64
	err := q.QueryRowContext(ctx, `
		SELECT u.id, u.username, u.is_admin, u.disabled, u.must_change_password, u.created_at, u.volume_id, v.quota_bytes,
		       (SELECT count(*) FROM devices d WHERE d.user_id = u.id AND d.revoked_at IS NULL)
		FROM users u JOIN volumes v ON v.id = u.volume_id WHERE u.id = ?`, id).
		Scan(&u.ID, &u.Username, &u.IsAdmin, &u.Disabled, &u.MustChangePassword, &u.CreatedAt, &volumeID, &quota, &u.Devices)
	if errors.Is(err, sql.ErrNoRows) {
		return u, 0, errNoAccount
	}
	if err != nil {
		return u, 0, err
	}
	if quota.Valid {
		u.Quota = &quota.Int64
	}
	u.Used, u.Trash, err = index.Usage(ctx, q, volumeID)
	return u, volumeID, err
}

// temporaryPassword draws a random password the policy accepts. The policy
// refuses a password containing the username, which a random one can do by
// chance for a short name; draw again rather than fail the request.
func temporaryPassword(username string) string {
	username = strings.ToLower(strings.TrimSpace(username))
	for {
		p := auth.TemporaryPassword()
		if auth.CheckPasswordPolicy(p, username) == nil {
			return p
		}
	}
}

// HandleListUsers is GET /api/admin/users.
func (s *Service) HandleListUsers(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	users, err := auth.ListUsers(ctx, s.db)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out := make([]userJSON, 0, len(users))
	for _, u := range users {
		uj, _, err := loadUser(ctx, s.db.R, u.ID)
		if errors.Is(err, errNoAccount) {
			continue // deleted between the two queries
		}
		if err != nil {
			s.fail(w, r, err)
			return
		}
		out = append(out, uj)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"users": out, "holdDays": HoldDays})
}

// HandleCreateUser is POST /api/admin/users {username, isAdmin, quota}.
// The answer carries a temporary password, shown to the administrator this
// once; the new user must replace it at their first login.
func (s *Service) HandleCreateUser(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Username string `json:"username"`
		IsAdmin  bool   `json:"isAdmin"`
		Quota    *int64 `json:"quota"`
	}
	if !httpx.DecodeJSON(w, r, &in) {
		return
	}
	if err := checkQuota(in.Quota); err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	temp := temporaryPassword(in.Username)
	id, err := auth.CreateUser(ctx, s.db, in.Username, temp, in.IsAdmin, true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if in.Quota != nil {
		if _, err := s.db.W.ExecContext(ctx, "UPDATE volumes SET quota_bytes = ? WHERE id = (SELECT volume_id FROM users WHERE id = ?)", *in.Quota, id); err != nil {
			s.fail(w, r, err)
			return
		}
	}
	u, _, err := loadUser(ctx, s.db.W, id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.record(r, "user_create", map[string]any{"user": u.ID, "username": u.Username, "admin": u.IsAdmin, "quota": u.Quota})
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"user": u, "temporaryPassword": temp})
}

// HandleUpdateUser is PUT /api/admin/users/{id} {isAdmin, disabled, quota}:
// all three are replaced. Disabling an account, or changing whether it is an
// administrator, signs it out everywhere. Nobody can disable or demote
// themselves, which also means the last administrator cannot disappear.
func (s *Service) HandleUpdateUser(w http.ResponseWriter, r *http.Request) {
	var in struct {
		IsAdmin  bool   `json:"isAdmin"`
		Disabled bool   `json:"disabled"`
		Quota    *int64 `json:"quota"`
	}
	if !httpx.DecodeJSON(w, r, &in) {
		return
	}
	id, err := userID(r)
	if err == nil {
		err = checkQuota(in.Quota)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	me := auth.FromContext(ctx).User.ID
	var u userJSON
	changes := map[string]any{}
	err = s.db.InTx(ctx, func(tx *sql.Tx) error {
		old, volumeID, err := loadUser(ctx, tx, id)
		if err != nil {
			return err
		}
		access := in.IsAdmin != old.IsAdmin || in.Disabled != old.Disabled
		if access && id == me {
			return errSelf
		}
		if in.IsAdmin != old.IsAdmin {
			changes["admin"] = in.IsAdmin
		}
		if in.Disabled != old.Disabled {
			changes["disabled"] = in.Disabled
		}
		if (in.Quota == nil) != (old.Quota == nil) || (in.Quota != nil && *in.Quota != *old.Quota) {
			changes["quota"] = in.Quota
		}
		if _, err := tx.ExecContext(ctx, "UPDATE users SET is_admin = ?, disabled = ? WHERE id = ?", in.IsAdmin, in.Disabled, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE volumes SET quota_bytes = ? WHERE id = ?", in.Quota, volumeID); err != nil {
			return err
		}
		if access {
			if _, err := tx.ExecContext(ctx, "DELETE FROM sessions WHERE user_id = ?", id); err != nil {
				return err
			}
		}
		u, _, err = loadUser(ctx, tx, id)
		return err
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if len(changes) > 0 {
		changes["user"], changes["username"] = u.ID, u.Username
		s.record(r, "user_update", changes)
	}
	httpx.WriteJSON(w, http.StatusOK, u)
}

// HandleResetPassword is POST /api/admin/users/{id}/reset-password. The user
// gets a temporary password (shown to the administrator this once), is
// signed out everywhere and is told about the reset at their next login.
func (s *Service) HandleResetPassword(w http.ResponseWriter, r *http.Request) {
	id, err := userID(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	if id == auth.FromContext(ctx).User.ID {
		s.fail(w, r, errSelf) // their own password is changed in Settings, with the current one
		return
	}
	u, err := auth.UserByID(ctx, s.db, id)
	if errors.Is(err, auth.ErrNoSuchUser) {
		err = errNoAccount
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	temp := temporaryPassword(u.Username)
	if err := auth.SetPassword(ctx, s.db, u.ID, u.Username, temp, true, auth.ResetNotice); err != nil {
		if errors.Is(err, auth.ErrNoSuchUser) {
			err = errNoAccount
		}
		s.fail(w, r, err)
		return
	}
	s.record(r, "password_reset", map[string]any{"user": u.ID, "username": u.Username})
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"temporaryPassword": temp})
}

// ids runs a query that returns one column of text.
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

// HandleDeleteUser is DELETE /api/admin/users/{id} {confirm: "<username>"}.
// The account, its sessions, devices, transfers and memberships go at once.
// The files are not erased: the personal volume moves to trash-users/ and is
// purged after HoldDays, like a deleted space.
func (s *Service) HandleDeleteUser(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Confirm string `json:"confirm"`
	}
	if !httpx.DecodeJSON(w, r, &in) {
		return
	}
	id, err := userID(r)
	if err == nil && id == auth.FromContext(r.Context()).User.ID {
		err = errSelf
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	// As with a space: once the files move, the request runs to its end.
	ctx := context.WithoutCancel(r.Context())
	u, err := auth.UserByID(ctx, s.db, id)
	if errors.Is(err, auth.ErrNoSuchUser) {
		err = errNoAccount
	} else if err == nil && strings.ToLower(strings.TrimSpace(in.Confirm)) != u.Username {
		err = errNotConfirmed
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	defer s.store.Lock(u.VolumeID)()

	// What the rows going away point at on disk: stored copies of send
	// links, and uploads in progress (the user's and their devices').
	sendLinks, err := s.ids(ctx, "SELECT id FROM transfers WHERE user_id = ? AND kind = 'send'", id)
	var pending []string
	if err == nil {
		pending, err = s.ids(ctx, `
			SELECT id FROM uploads WHERE (owner_kind = 'user' AND owner_id = ?1)
			   OR (owner_kind = 'device' AND owner_id IN (SELECT id FROM devices WHERE user_id = ?1))
			   OR (owner_kind = 'receive' AND owner_id IN (SELECT num FROM transfers WHERE user_id = ?1))`, id)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}

	held := storage.HeldName("user", u.VolumeID, s.now())
	if err := s.store.RetireVolume(u.VolumeID, held); err != nil {
		s.fail(w, r, err)
		return
	}
	err = s.db.InTx(ctx, func(tx *sql.Tx) error {
		// Sessions, devices (and their folders), transfers and memberships
		// cascade from the user; index, trash and conflicts from the volume.
		if _, err := tx.ExecContext(ctx, "DELETE FROM users WHERE id = ?", id); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "DELETE FROM volumes WHERE id = ? AND kind = 'user'", u.VolumeID)
		return err
	})
	if err != nil {
		if uerr := s.store.UnretireVolume(u.VolumeID, held); uerr != nil {
			s.log.Error("admin: could not put a user's files back after a failed delete", "user", id, "held", held, "err", uerr)
		}
		s.fail(w, r, err)
		return
	}
	// Best effort from here: the hourly jobs sweep whatever is left behind.
	for _, up := range pending {
		if err := s.uploads.Remove(ctx, up); err != nil {
			s.log.Warn("admin: could not remove an upload of a deleted user", "err", err)
		}
	}
	for _, t := range sendLinks {
		if err := s.store.RemoveTransfer(t); err != nil {
			s.log.Warn("admin: could not remove a transfer of a deleted user", "err", err)
		}
	}
	s.mappingsChanged() // their daemons are waiting on a long-poll: let them find out now
	s.record(r, "user_delete", map[string]any{"user": id, "username": u.Username, "held": held})
	w.WriteHeader(http.StatusNoContent)
}
