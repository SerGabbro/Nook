package admin

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"nook/internal/audit"
	"nook/internal/auth"
	"nook/internal/db"
	"nook/internal/httpx"
	"nook/internal/index"
	"nook/internal/storage"
)

// HoldDays is how long the files of a deleted space or user stay on disk.
const HoldDays = 30

// Service holds what the admin handlers need.
type Service struct {
	db      *db.DB
	log     *slog.Logger
	store   *storage.Store
	uploads *storage.Uploads
	audit   *audit.Log
	now     func() time.Time
	sys     System
	started time.Time
	rescan  rescanState
	// mappingsChanged is called after a change that may have paused synced
	// folders, so waiting daemons hear of it now rather than in a minute.
	mappingsChanged func()
}

// New returns the admin service.
func New(database *db.DB, log *slog.Logger, store *storage.Store, uploads *storage.Uploads, auditLog *audit.Log, mappingsChanged func(), sys System) *Service {
	return &Service{
		db: database, log: log, store: store, uploads: uploads, audit: auditLog, now: time.Now,
		mappingsChanged: mappingsChanged, sys: sys, started: time.Now(),
	}
}

// SetClock replaces the time source (tests only).
func (s *Service) SetClock(now func() time.Time) { s.now = now }

var (
	errNoSpace      = errors.New("no such space")
	errNoUser       = errors.New("no such user")
	errNameTaken    = errors.New("a space with this name exists")
	errBadName      = errors.New("bad space name")
	errBadQuota     = errors.New("bad quota")
	errBadRequest   = errors.New("bad request")
	errNotConfirmed = errors.New("confirmation does not match")
	errNoAccount    = errors.New("no such account")
	errSelf         = errors.New("not on your own account")
	errNotManager   = errors.New("not a manager of this space")
	errLastManager  = errors.New("the space would have no manager")
)

func (s *Service) fail(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, errNoSpace):
		httpx.Error(w, http.StatusNotFound, "not_found", "No such shared space.")
	case errors.Is(err, errNoUser):
		httpx.Error(w, http.StatusBadRequest, "unknown_user", "That user does not exist.")
	case errors.Is(err, errNameTaken):
		httpx.Error(w, http.StatusConflict, "exists", "A shared space with that name already exists.")
	case errors.Is(err, errBadName):
		httpx.Error(w, http.StatusBadRequest, "invalid_name", "Space names are 1 to 64 characters, on one line.")
	case errors.Is(err, errBadQuota):
		httpx.Error(w, http.StatusBadRequest, "invalid_quota", "The storage limit must be a positive number of bytes, or empty for no limit.")
	case errors.Is(err, errNotConfirmed):
		httpx.Error(w, http.StatusBadRequest, "not_confirmed", "Type the name exactly to confirm.")
	case errors.Is(err, errNoAccount):
		httpx.Error(w, http.StatusNotFound, "not_found", "No such user.")
	case errors.Is(err, errNotManager):
		httpx.Error(w, http.StatusForbidden, "forbidden", "Only the managers of this space can change it.")
	case errors.Is(err, errLastManager):
		httpx.Error(w, http.StatusConflict, "last_manager", "A space needs at least one manager. Make someone else a manager first, or delete the space.")
	case errors.Is(err, errSelf):
		httpx.Error(w, http.StatusBadRequest, "self", "You cannot do this to your own account. Ask another administrator.")
	case errors.Is(err, auth.ErrUserExists):
		httpx.Error(w, http.StatusConflict, "exists", "A user with that name already exists.")
	case errors.Is(err, auth.ErrBadUsername):
		httpx.Error(w, http.StatusBadRequest, "invalid_username", "Usernames are 1 to 32 characters: lowercase letters, digits, dot, dash or underscore, starting with a letter or digit.")
	case errors.Is(err, errBadRequest):
		httpx.Error(w, http.StatusBadRequest, "bad_request", "Invalid request.")
	default:
		if r.Context().Err() == nil {
			s.log.Error("admin: internal error", "id", httpx.RequestID(r.Context()), "err", err)
		}
		httpx.Error(w, http.StatusInternalServerError, "internal", "Internal server error.")
	}
}

type memberJSON struct {
	UserID    int64  `json:"userId"`
	Username  string `json:"username"`
	CanWrite  bool   `json:"canWrite"`
	CanManage bool   `json:"canManage"`
}

type spaceJSON struct {
	ID        int64        `json:"id"`
	Name      string       `json:"name"`
	Quota     *int64       `json:"quota"` // bytes; null = unlimited
	Used      int64        `json:"used"`
	Trash     int64        `json:"trashUsed"`
	CreatedAt int64        `json:"createdAt"`
	Members   []memberJSON `json:"members"`
}

// cleanName validates the display name of a space. It is shown in the UI
// only (never used as a path), so the rules are just "short, one line".
func cleanName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > 64 || !utf8.ValidString(name) {
		return "", errBadName
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return "", errBadName
		}
	}
	return name, nil
}

func checkQuota(q *int64) error {
	if q != nil && *q <= 0 {
		return errBadQuota
	}
	return nil
}

// spaceID reads the {id} path value.
func spaceID(r *http.Request) (int64, error) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		return 0, errNoSpace
	}
	return id, nil
}

// load returns one space with its members and usage.
func (s *Service) load(ctx context.Context, q index.Querier, id int64) (spaceJSON, error) {
	var sp spaceJSON
	var quota sql.NullInt64
	err := q.QueryRowContext(ctx, "SELECT id, name, quota_bytes, created_at FROM volumes WHERE id = ? AND kind = 'space'", id).
		Scan(&sp.ID, &sp.Name, &quota, &sp.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return sp, errNoSpace
	}
	if err != nil {
		return sp, err
	}
	if quota.Valid {
		sp.Quota = &quota.Int64
	}
	if sp.Used, sp.Trash, err = index.Usage(ctx, q, id); err != nil {
		return sp, err
	}
	rows, err := q.QueryContext(ctx, `
		SELECT u.id, u.username, m.can_write, m.can_manage FROM space_members m JOIN users u ON u.id = m.user_id
		WHERE m.volume_id = ? ORDER BY u.username`, id)
	if err != nil {
		return sp, err
	}
	defer rows.Close()
	sp.Members = []memberJSON{}
	for rows.Next() {
		var m memberJSON
		if err := rows.Scan(&m.UserID, &m.Username, &m.CanWrite, &m.CanManage); err != nil {
			return sp, err
		}
		sp.Members = append(sp.Members, m)
	}
	return sp, rows.Err()
}

// HandleListSpaces is GET /api/admin/spaces.
func (s *Service) HandleListSpaces(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	rows, err := s.db.R.QueryContext(ctx, "SELECT id FROM volumes WHERE kind = 'space' ORDER BY name COLLATE NOCASE, id")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			s.fail(w, r, err)
			return
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		s.fail(w, r, err)
		return
	}
	out := make([]spaceJSON, 0, len(ids))
	for _, id := range ids {
		sp, err := s.load(ctx, s.db.R, id)
		if errors.Is(err, errNoSpace) {
			continue // deleted between the two queries
		}
		if err != nil {
			s.fail(w, r, err)
			return
		}
		out = append(out, sp)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"spaces": out, "holdDays": HoldDays})
}

// inTx runs fn in a write transaction.

// nameFree fails if another space already has this name (ignoring case):
// two spaces that look the same in the sidebar are a mistake waiting to happen.
func nameFree(ctx context.Context, tx *sql.Tx, name string, except int64) error {
	var n int
	err := tx.QueryRowContext(ctx, "SELECT count(*) FROM volumes WHERE kind = 'space' AND id != ? AND lower(name) = lower(?)", except, name).Scan(&n)
	if err == nil && n > 0 {
		err = errNameTaken
	}
	return err
}

// setMember adds a member or changes their role. Managing implies writing.
func setMember(ctx context.Context, tx *sql.Tx, volumeID, userID int64, canWrite, canManage bool) error {
	canWrite = canWrite || canManage
	var n int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM users WHERE id = ?", userID).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return errNoUser
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO space_members(volume_id, user_id, can_write, can_manage) VALUES (?, ?, ?, ?)
		ON CONFLICT(volume_id, user_id) DO UPDATE SET can_write = excluded.can_write, can_manage = excluded.can_manage`,
		volumeID, userID, canWrite, canManage); err != nil {
		return err
	}
	if !canWrite {
		// View-only spaces cannot be synced.
		return pauseMappings(ctx, tx, volumeID, userID)
	}
	return nil
}

// pauseMappings stops the sync of a space on every device of a user who can
// no longer write to it. Local files on the devices are kept. Bumping
// config_version makes each daemon pick the change up on its next poll.
// userID 0 means every user (the space is going away).
//
// The sync API re-checks access on every call anyway; this is what makes the
// reason visible on the Sync page instead of the folder just failing.
func pauseMappings(ctx context.Context, tx *sql.Tx, volumeID, userID int64) error {
	const mine = "volume_id = ?1 AND device_id IN (SELECT id FROM devices WHERE ?2 = 0 OR user_id = ?2)"
	if _, err := tx.ExecContext(ctx,
		"UPDATE devices SET config_version = config_version + 1 WHERE id IN (SELECT device_id FROM device_folders WHERE "+mine+")",
		volumeID, userID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "UPDATE device_folders SET paused = 1, paused_reason = 'access_removed' WHERE "+mine, volumeID, userID)
	return err
}

func (s *Service) record(r *http.Request, action string, detail map[string]any) {
	s.audit.Record(r.Context(), auth.FromContext(r.Context()).User.ID, auth.ClientIP(r), action, detail)
}

// Who is asking. The same handlers serve two route groups: the Admin page
// (/api/admin/spaces, administrators, every space, quotas too) and the
// space's own settings (/api/spaces, any member; changes need a manager).
type caller struct {
	user  auth.User
	admin bool // came through an /api/admin route
}

func (s *Service) caller(r *http.Request, admin bool) caller {
	return caller{user: auth.FromContext(r.Context()).User, admin: admin}
}

// role returns the caller's membership of a space. Not a member (or no such
// space) is errNoSpace for a non-admin route: nothing tells them it exists.
func role(ctx context.Context, q index.Querier, c caller, space int64) (member, manager bool, err error) {
	var canManage bool
	err = q.QueryRowContext(ctx, `SELECT m.can_manage FROM space_members m JOIN volumes v ON v.id = m.volume_id
		WHERE m.volume_id = ? AND m.user_id = ? AND v.kind = 'space'`, space, c.user.ID).Scan(&canManage)
	if errors.Is(err, sql.ErrNoRows) {
		if c.admin {
			return false, false, nil
		}
		return false, false, errNoSpace
	}
	return err == nil, canManage, err
}

// mayManage fails unless the caller may change the space.
func mayManage(ctx context.Context, q index.Querier, c caller, space int64) error {
	if c.admin {
		return nil
	}
	_, manager, err := role(ctx, q, c, space)
	if err == nil && !manager {
		err = errNotManager
	}
	return err
}

// keepsAManager fails if the space has members but none of them manages it.
// Only enforced for members: an administrator can always step in, and a
// space made on the Admin page may have no manager on purpose.
func keepsAManager(ctx context.Context, tx *sql.Tx, c caller, space int64) error {
	if c.admin {
		return nil
	}
	var members, managers int
	err := tx.QueryRowContext(ctx, "SELECT count(*), COALESCE(SUM(can_manage), 0) FROM space_members WHERE volume_id = ?", space).
		Scan(&members, &managers)
	if err == nil && members > 0 && managers == 0 {
		err = errLastManager
	}
	return err
}

// HandleGetSpace is GET /api/spaces/{id}: one space with its members, for
// anyone who belongs to it.
func (s *Service) HandleGetSpace(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, err := spaceID(r)
	if err == nil {
		_, _, err = role(ctx, s.db.R, s.caller(r, false), id)
	}
	var sp spaceJSON
	if err == nil {
		sp, err = s.load(ctx, s.db.R, id)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, sp)
}

// HandleDirectory is GET /api/users: who can be added to a space. Names
// only, enabled accounts only.
func (s *Service) HandleDirectory(w http.ResponseWriter, r *http.Request) {
	rows, err := s.db.R.QueryContext(r.Context(), "SELECT id, username FROM users WHERE disabled = 0 ORDER BY username")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	defer rows.Close()
	type entry struct {
		ID       int64  `json:"id"`
		Username string `json:"username"`
	}
	out := []entry{}
	for rows.Next() {
		var e entry
		if err := rows.Scan(&e.ID, &e.Username); err != nil {
			s.fail(w, r, err)
			return
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		s.fail(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"users": out})
}

// HandleCreateSpace is POST /api/admin/spaces or /api/spaces {name, quota,
// members}. On the Admin page the administrator is not made a member unless
// they list themselves. Anyone else who makes a space manages it, and
// cannot give it a quota.
func (s *Service) HandleCreateSpace(admin bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { s.createSpace(w, r, s.caller(r, admin)) }
}

func (s *Service) createSpace(w http.ResponseWriter, r *http.Request, c caller) {
	var in struct {
		Name    string `json:"name"`
		Quota   *int64 `json:"quota"`
		Members []struct {
			UserID    int64 `json:"userId"`
			CanWrite  bool  `json:"canWrite"`
			CanManage bool  `json:"canManage"`
		} `json:"members"`
	}
	if !httpx.DecodeJSON(w, r, &in) {
		return
	}
	if !c.admin {
		in.Quota = nil
	}
	name, err := cleanName(in.Name)
	if err == nil {
		err = checkQuota(in.Quota)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	var sp spaceJSON
	err = s.db.InTx(ctx, func(tx *sql.Tx) error {
		if err := nameFree(ctx, tx, name, 0); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, "INSERT INTO volumes(kind, name, quota_bytes, created_at) VALUES ('space', ?, ?, ?)", name, in.Quota, s.now().Unix())
		if err != nil {
			return err
		}
		id, err := res.LastInsertId()
		if err != nil {
			return err
		}
		for _, m := range in.Members {
			if err := setMember(ctx, tx, id, m.UserID, m.CanWrite, m.CanManage); err != nil {
				return err
			}
		}
		if !c.admin {
			if err := setMember(ctx, tx, id, c.user.ID, true, true); err != nil {
				return err
			}
		}
		sp, err = s.load(ctx, tx, id)
		return err
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.record(r, "space_create", map[string]any{"space": sp.ID, "name": sp.Name, "members": len(sp.Members)})
	httpx.WriteJSON(w, http.StatusCreated, sp)
}

// HandleUpdateSpace is PUT /api/admin/spaces/{id} {name, quota}: both are
// replaced. A quota below what is already stored is allowed; it only stops
// new uploads. Through /api/spaces/{id} a manager renames it; the quota is
// left alone.
func (s *Service) HandleUpdateSpace(admin bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { s.updateSpace(w, r, s.caller(r, admin)) }
}

func (s *Service) updateSpace(w http.ResponseWriter, r *http.Request, c caller) {
	var in struct {
		Name  string `json:"name"`
		Quota *int64 `json:"quota"`
	}
	if !httpx.DecodeJSON(w, r, &in) {
		return
	}
	id, err := spaceID(r)
	var name string
	if err == nil {
		name, err = cleanName(in.Name)
	}
	if err == nil {
		err = checkQuota(in.Quota)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	var sp spaceJSON
	err = s.db.InTx(ctx, func(tx *sql.Tx) error {
		if err := mayManage(ctx, tx, c, id); err != nil {
			return err
		}
		if err := nameFree(ctx, tx, name, id); err != nil {
			return err
		}
		query, args := "UPDATE volumes SET name = ?, quota_bytes = ? WHERE id = ? AND kind = 'space'", []any{name, in.Quota, id}
		if !c.admin {
			query, args = "UPDATE volumes SET name = ? WHERE id = ? AND kind = 'space'", []any{name, id}
		}
		res, err := tx.ExecContext(ctx, query, args...)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return errNoSpace
		}
		sp, err = s.load(ctx, tx, id)
		return err
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.record(r, "space_update", map[string]any{"space": id, "name": sp.Name, "quota": sp.Quota})
	httpx.WriteJSON(w, http.StatusOK, sp)
}

// memberTarget reads {id} and {userId} and returns the space name and the
// username, for the audit log.
func (s *Service) memberTarget(ctx context.Context, tx *sql.Tx, r *http.Request) (space, user int64, spaceName, username string, err error) {
	if space, err = spaceID(r); err != nil {
		return
	}
	user, perr := strconv.ParseInt(r.PathValue("userId"), 10, 64)
	if perr != nil || user <= 0 {
		err = errNoUser
		return
	}
	err = tx.QueryRowContext(ctx, "SELECT name FROM volumes WHERE id = ? AND kind = 'space'", space).Scan(&spaceName)
	if errors.Is(err, sql.ErrNoRows) {
		err = errNoSpace
	}
	if err != nil {
		return
	}
	err = tx.QueryRowContext(ctx, "SELECT username FROM users WHERE id = ?", user).Scan(&username)
	if errors.Is(err, sql.ErrNoRows) {
		err = errNoUser
	}
	return
}

// HandleSetMember is PUT /api/{admin/}spaces/{id}/members/{userId}
// {canWrite, canManage}: add a member or change their role.
func (s *Service) HandleSetMember(admin bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { s.setMemberHTTP(w, r, s.caller(r, admin)) }
}

func (s *Service) setMemberHTTP(w http.ResponseWriter, r *http.Request, c caller) {
	var in struct {
		CanWrite  bool `json:"canWrite"`
		CanManage bool `json:"canManage"`
	}
	if !httpx.DecodeJSON(w, r, &in) {
		return
	}
	ctx := r.Context()
	var sp spaceJSON
	var detail map[string]any
	err := s.db.InTx(ctx, func(tx *sql.Tx) error {
		space, user, spaceName, username, err := s.memberTarget(ctx, tx, r)
		if err != nil {
			return err
		}
		if err := mayManage(ctx, tx, c, space); err != nil {
			return err
		}
		if err := setMember(ctx, tx, space, user, in.CanWrite, in.CanManage); err != nil {
			return err
		}
		if err := keepsAManager(ctx, tx, c, space); err != nil {
			return err
		}
		detail = map[string]any{"space": space, "name": spaceName, "user": user, "username": username,
			"canWrite": in.CanWrite || in.CanManage, "canManage": in.CanManage}
		sp, err = s.load(ctx, tx, space)
		return err
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.mappingsChanged()
	s.record(r, "space_member_set", detail)
	httpx.WriteJSON(w, http.StatusOK, sp)
}

// HandleRemoveMember is DELETE /api/{admin/}spaces/{id}/members/{userId}.
// Access stops with this transaction: volumes.Resolve reads membership on
// every request. Removing someone who is not a member changes nothing.
// Any member may remove themselves (leave); others need a manager.
func (s *Service) HandleRemoveMember(admin bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { s.removeMember(w, r, s.caller(r, admin)) }
}

func (s *Service) removeMember(w http.ResponseWriter, r *http.Request, c caller) {
	ctx := r.Context()
	var sp spaceJSON
	var detail map[string]any
	err := s.db.InTx(ctx, func(tx *sql.Tx) error {
		space, user, spaceName, username, err := s.memberTarget(ctx, tx, r)
		if err != nil {
			return err
		}
		if user == c.user.ID && !c.admin {
			_, _, err = role(ctx, tx, c, space) // leaving: being a member is enough
		} else {
			err = mayManage(ctx, tx, c, space)
		}
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, "DELETE FROM space_members WHERE volume_id = ? AND user_id = ?", space, user)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			detail = map[string]any{"space": space, "name": spaceName, "user": user, "username": username}
		}
		if err := keepsAManager(ctx, tx, c, space); err != nil {
			return err
		}
		if err := pauseMappings(ctx, tx, space, user); err != nil {
			return err
		}
		sp, err = s.load(ctx, tx, space)
		return err
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.mappingsChanged()
	if detail != nil {
		s.record(r, "space_member_remove", detail)
	}
	if user := c.user.ID; !c.admin && !slices.ContainsFunc(sp.Members, func(m memberJSON) bool { return m.UserID == user }) {
		// I just left: what the space looks like is no longer mine to see.
		w.WriteHeader(http.StatusNoContent)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, sp)
}

// HandleDeleteSpace is DELETE /api/{admin/}spaces/{id} {confirm: "<name>"}.
// Members lose access at once. The files are not erased: the whole volume
// moves to trash-users/ and is purged after HoldDays, so a mistake can be
// repaired by someone with access to the server.
func (s *Service) HandleDeleteSpace(admin bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { s.deleteSpace(w, r, s.caller(r, admin)) }
}

func (s *Service) deleteSpace(w http.ResponseWriter, r *http.Request, c caller) {
	var in struct {
		Confirm string `json:"confirm"`
	}
	if !httpx.DecodeJSON(w, r, &in) {
		return
	}
	id, err := spaceID(r)
	if err == nil {
		err = mayManage(r.Context(), s.db.R, c, id)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	// From here on the request must run to the end even if the client leaves:
	// stopping between the move and the database change would strand the files.
	ctx := context.WithoutCancel(r.Context())
	defer s.store.Lock(id)()

	var name string
	err = s.db.R.QueryRowContext(ctx, "SELECT name FROM volumes WHERE id = ? AND kind = 'space'", id).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		err = errNoSpace
	} else if err == nil && strings.TrimSpace(in.Confirm) != name {
		err = errNotConfirmed
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}

	held := storage.HeldName("space", id, s.now())
	if err := s.store.RetireVolume(id, held); err != nil {
		s.fail(w, r, err)
		return
	}
	err = s.db.InTx(ctx, func(tx *sql.Tx) error {
		if err := pauseMappings(ctx, tx, id, 0); err != nil { // bumps config_version before the mappings cascade away
			return err
		}
		// Members, index entries, trash rows, mappings and conflicts go with it (ON DELETE CASCADE).
		_, err := tx.ExecContext(ctx, "DELETE FROM volumes WHERE id = ? AND kind = 'space'", id)
		return err
	})
	if err != nil {
		if uerr := s.store.UnretireVolume(id, held); uerr != nil {
			s.log.Error("admin: could not put a space back after a failed delete", "space", id, "held", held, "err", uerr)
		}
		s.fail(w, r, err)
		return
	}
	s.mappingsChanged()
	s.record(r, "space_delete", map[string]any{"space": id, "name": name, "held": held})
	w.WriteHeader(http.StatusNoContent)
}

// PurgeHeld erases the files of spaces and users deleted more than HoldDays ago. It is
// run by the scheduler.
func (s *Service) PurgeHeld(ctx context.Context) error {
	n, err := s.store.PurgeHeld(s.now().AddDate(0, 0, -HoldDays))
	if n > 0 {
		s.log.Info("admin: erased deleted spaces and users past their hold", "count", n)
	}
	return err
}
