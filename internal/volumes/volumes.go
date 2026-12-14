package volumes

import (
	"context"
	"database/sql"
	"errors"
	"strconv"

	"nook/internal/auth"
	"nook/internal/db"
	"nook/internal/storage"
)

var (
	// ErrNotFound: no such volume, or one the user is not a member of.
	// The two are deliberately indistinguishable.
	ErrNotFound = errors.New("no such volume")
	// ErrReadOnly: the user may read this volume but not change it.
	ErrReadOnly = errors.New("volume is read-only for this user")
)

// Volume is a volume the current user may access.
type Volume struct {
	ID       int64
	Param    string // how the API addresses it: "me" or the space ID
	Kind     string // "user" | "space"
	Name     string
	CanWrite bool
	// CanManage: the user may rename the space, choose its members and
	// delete it. False for a personal volume (there is nothing to manage).
	CanManage bool
	Quota     sql.NullInt64 // bytes; invalid = unlimited
	FS        *storage.VolumeFS
}

// Resolver hands out volumes after checking permissions.
type Resolver struct {
	db    *db.DB
	store *storage.Store
}

// NewResolver returns the resolver.
func NewResolver(database *db.DB, store *storage.Store) *Resolver {
	return &Resolver{db: database, store: store}
}

// Resolve returns the volume named by param for the signed-in user:
// "me" is their personal volume, a number is a shared space they belong to.
// With needWrite the user must also be allowed to change it.
//
// Being an administrator grants nothing here: admins manage accounts and
// spaces but only see files of volumes they are members of. Nor can a
// personal volume be reached by its number, not even by its owner.
func (r *Resolver) Resolve(ctx context.Context, param string, needWrite bool) (*Volume, error) {
	return r.ResolveFor(ctx, auth.FromContext(ctx).User, param, needWrite)
}

// ParamFor is how user addresses the volume with this ID: "me" for their
// own, the number otherwise. It grants nothing; pass the result to ResolveFor.
func ParamFor(user auth.User, volumeID int64) string {
	if volumeID == user.VolumeID {
		return "me"
	}
	return strconv.FormatInt(volumeID, 10)
}

// ResolveFor is Resolve for a user who is not the one making the request:
// the owner of a receive link, when somebody uploads through it. The same
// rules apply, checked now, so a link stops working the moment its owner
// loses access to the space.
func (r *Resolver) ResolveFor(ctx context.Context, user auth.User, param string, needWrite bool) (*Volume, error) {
	v := &Volume{Param: param}
	switch {
	case param == "me" || param == "":
		v.Param = "me"
		err := r.db.R.QueryRowContext(ctx, "SELECT id, kind, name, quota_bytes FROM volumes WHERE id = ? AND kind = 'user'", user.VolumeID).
			Scan(&v.ID, &v.Kind, &v.Name, &v.Quota)
		if err != nil {
			return nil, err // a user without their volume is a broken database, not a 404
		}
		v.CanWrite = true
	default:
		id, err := strconv.ParseInt(param, 10, 64)
		if err != nil || id <= 0 || strconv.FormatInt(id, 10) != param {
			return nil, ErrNotFound
		}
		err = r.db.R.QueryRowContext(ctx, `
			SELECT v.id, v.kind, v.name, v.quota_bytes, m.can_write, m.can_manage
			FROM volumes v JOIN space_members m ON m.volume_id = v.id
			WHERE v.id = ? AND v.kind = 'space' AND m.user_id = ?`, id, user.ID).
			Scan(&v.ID, &v.Kind, &v.Name, &v.Quota, &v.CanWrite, &v.CanManage)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		if err != nil {
			return nil, err
		}
	}
	if needWrite && !v.CanWrite {
		return nil, ErrReadOnly
	}
	fs, err := r.store.Volume(v.ID)
	if err != nil {
		return nil, err
	}
	v.FS = fs
	return v, nil
}

// List returns every volume the signed-in user can open: their own first,
// then their shared spaces by name.
func (r *Resolver) List(ctx context.Context) ([]*Volume, error) {
	me, err := r.Resolve(ctx, "me", false)
	if err != nil {
		return nil, err
	}
	out := []*Volume{me}
	rows, err := r.db.R.QueryContext(ctx, `
		SELECT v.id FROM volumes v JOIN space_members m ON m.volume_id = v.id
		WHERE v.kind = 'space' AND m.user_id = ? ORDER BY v.name COLLATE NOCASE`, auth.FromContext(ctx).User.ID)
	if err != nil {
		return nil, err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, id := range ids {
		v, err := r.Resolve(ctx, strconv.FormatInt(id, 10), false)
		if errors.Is(err, ErrNotFound) {
			continue // membership removed between the two queries
		}
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}
