package syncapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"nook/internal/auth"
	"nook/internal/files"
	"nook/internal/httpx"
	"nook/internal/index"
	"nook/internal/names"
	"nook/internal/storage"
	"nook/internal/volumes"
)

// folder is one row of device_folders.
type folder struct {
	ID           int64
	DeviceID     int64
	VolumeID     int64
	RemotePath   string
	LocalDir     string
	Paused       bool
	PausedReason sql.NullString
	BrakeAck     int64
	LastSyncAt   sql.NullInt64
	Status       sql.NullString
}

const folderColumns = "f.id, f.device_id, f.volume_id, f.remote_path, f.local_dir, f.paused, f.paused_reason, f.brake_ack, f.last_sync_at, f.status"

func scanFolder(row interface{ Scan(...any) error }) (folder, error) {
	var f folder
	err := row.Scan(&f.ID, &f.DeviceID, &f.VolumeID, &f.RemotePath, &f.LocalDir, &f.Paused, &f.PausedReason, &f.BrakeAck, &f.LastSyncAt, &f.Status)
	return f, err
}

type folderJSON struct {
	ID int64 `json:"id"`
	// Vol is "me" or a space ID; VolName the space's name. Available is false
	// when I can no longer write there (the folder is then paused).
	Vol          string          `json:"vol"`
	VolName      string          `json:"volName"`
	Available    bool            `json:"available"`
	RemotePath   string          `json:"remotePath"`
	LocalDir     string          `json:"localDir"`
	Paused       bool            `json:"paused"`
	PausedReason string          `json:"pausedReason"`
	LastSyncAt   *int64          `json:"lastSyncAt"`
	Status       json.RawMessage `json:"status"` // what the daemon last reported; null if never
}

type deviceJSON struct {
	ID         int64        `json:"id"`
	Name       string       `json:"name"`
	Platform   string       `json:"platform"`
	Version    string       `json:"version"`
	CreatedAt  int64        `json:"createdAt"`
	LastSeenAt *int64       `json:"lastSeenAt"`
	Online     bool         `json:"online"`
	Folders    []folderJSON `json:"folders"`
}

func (s *Service) folderJSON(ctx context.Context, user auth.User, f folder) (folderJSON, error) {
	out := folderJSON{
		ID: f.ID, Vol: volumes.ParamFor(user, f.VolumeID), RemotePath: f.RemotePath, LocalDir: f.LocalDir,
		Paused: f.Paused, PausedReason: f.PausedReason.String, Status: json.RawMessage("null"),
	}
	if f.LastSyncAt.Valid {
		out.LastSyncAt = &f.LastSyncAt.Int64
	}
	if f.Status.Valid && json.Valid([]byte(f.Status.String)) {
		out.Status = json.RawMessage(f.Status.String)
	}
	// The name is shown even when access is gone, so the user knows which
	// space the paused folder belonged to.
	if err := s.db.R.QueryRowContext(ctx, "SELECT name FROM volumes WHERE id = ?", f.VolumeID).Scan(&out.VolName); err != nil {
		return out, err
	}
	_, err := s.volumes.ResolveFor(ctx, user, out.Vol, true)
	switch {
	case err == nil:
		out.Available = true
	case !errors.Is(err, volumes.ErrNotFound) && !errors.Is(err, volumes.ErrReadOnly):
		return out, err
	}
	return out, nil
}

// HandleDevices is GET /api/sync/devices: my devices and what each syncs.
func (s *Service) HandleDevices(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := auth.FromContext(ctx).User
	now := s.now().Unix()
	rows, err := s.db.R.QueryContext(ctx,
		"SELECT id, name, platform, version, created_at, last_seen_at FROM devices WHERE user_id = ? AND revoked_at IS NULL ORDER BY name COLLATE NOCASE, id", user.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	devices := []deviceJSON{}
	for rows.Next() {
		d := deviceJSON{Folders: []folderJSON{}}
		var seen sql.NullInt64
		if err := rows.Scan(&d.ID, &d.Name, &d.Platform, &d.Version, &d.CreatedAt, &seen); err != nil {
			rows.Close()
			s.fail(w, r, err)
			return
		}
		if seen.Valid {
			d.LastSeenAt = &seen.Int64
			d.Online = now-seen.Int64 < int64(onlineWindow.Seconds())
		}
		devices = append(devices, d)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		s.fail(w, r, err)
		return
	}
	for i := range devices {
		folders, err := s.foldersOf(ctx, devices[i].ID)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		for _, f := range folders {
			fj, err := s.folderJSON(ctx, user, f)
			if err != nil {
				s.fail(w, r, err)
				return
			}
			devices[i].Folders = append(devices[i].Folders, fj)
		}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"devices": devices, "serverUrl": s.baseURL(r)})
}

func (s *Service) foldersOf(ctx context.Context, deviceID int64) ([]folder, error) {
	rows, err := s.db.R.QueryContext(ctx, "SELECT "+folderColumns+" FROM device_folders f WHERE f.device_id = ? ORDER BY f.local_dir COLLATE NOCASE", deviceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []folder
	for rows.Next() {
		f, err := scanFolder(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// myDevice checks that the device in the URL is one of mine. Somebody
// else's, or a revoked one, is "not found".
func (s *Service) myDevice(r *http.Request) (id int64, name string, err error) {
	id, perr := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if perr != nil {
		return 0, "", errNoDevice
	}
	err = s.db.R.QueryRowContext(r.Context(), "SELECT name FROM devices WHERE id = ? AND user_id = ? AND revoked_at IS NULL",
		id, auth.FromContext(r.Context()).User.ID).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		err = errNoDevice
	}
	return id, name, err
}

// myFolder is myDevice for a mapping.
func (s *Service) myFolder(r *http.Request) (folder, error) {
	id, perr := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if perr != nil {
		return folder{}, errNoFolder
	}
	f, err := scanFolder(s.db.R.QueryRowContext(r.Context(), "SELECT "+folderColumns+` FROM device_folders f JOIN devices d ON d.id = f.device_id
		WHERE f.id = ? AND d.user_id = ? AND d.revoked_at IS NULL`, id, auth.FromContext(r.Context()).User.ID))
	if errors.Is(err, sql.ErrNoRows) {
		err = errNoFolder
	}
	return f, err
}

func (s *Service) record(r *http.Request, action string, detail map[string]any) {
	s.audit.Record(r.Context(), auth.FromContext(r.Context()).User.ID, auth.ClientIP(r), action, detail)
}

// HandleRenameDevice is PUT /api/sync/devices/{id} {name}.
func (s *Service) HandleRenameDevice(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name string `json:"name"`
	}
	if !httpx.DecodeJSON(w, r, &in) {
		return
	}
	id, _, err := s.myDevice(r)
	name := cleanLabel(in.Name, maxNameRunes)
	if err == nil && name == "" {
		err = &invalid{"Give the device a name."}
	}
	if err == nil {
		_, err = s.db.W.ExecContext(r.Context(), "UPDATE devices SET name = ? WHERE id = ?", name, id)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// HandleRevokeDevice is DELETE /api/sync/devices/{id}: the device's token
// stops working and its folders are forgotten. Files already on the device
// stay there; the row stays too, so the trash can still say which device
// deleted something.
func (s *Service) HandleRevokeDevice(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, name, err := s.myDevice(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	err = s.db.InTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE devices SET revoked_at = ?, config_version = config_version + 1 WHERE id = ?", s.now().Unix(), id); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "DELETE FROM device_folders WHERE device_id = ?", id)
		return err
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.WakeConfig()
	if err := s.dropUploads(ctx, id); err != nil {
		s.log.Error("sync: could not cancel the uploads of a revoked device", "device", id, "err", err)
	}
	s.record(r, "device_revoke", map[string]any{"device": id, "name": name})
	w.WriteHeader(http.StatusNoContent)
}

// dropUploads cancels the unfinished uploads of a device.
func (s *Service) dropUploads(ctx context.Context, deviceID int64) error {
	rows, err := s.db.R.QueryContext(ctx, "SELECT id FROM uploads WHERE owner_kind = 'device' AND owner_id = ?", deviceID)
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

// HandleAddFolder is POST /api/sync/devices/{id}/folders {vol, path, localDir}:
// sync the folder path of one of my volumes with <device root>/<localDir>.
//
// localDir is one name, never a path: together with the daemon opening it
// inside its root, that is what keeps a mapping from pointing anywhere else
// on the device.
func (s *Service) HandleAddFolder(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Vol      string `json:"vol"`
		Path     string `json:"path"`
		LocalDir string `json:"localDir"`
	}
	if !httpx.DecodeJSON(w, r, &in) {
		return
	}
	ctx := r.Context()
	deviceID, deviceName, err := s.myDevice(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	vol, err := s.volumes.Resolve(ctx, in.Vol, true) // view-only spaces cannot be synced
	if err != nil {
		s.fail(w, r, err)
		return
	}
	remote, err := names.CleanPath(in.Path)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if remote != "" {
		if e, found, err := index.Lookup(ctx, s.db.R, vol.ID, remote); err != nil || !found || e.Path != remote || !e.IsDir {
			s.fail(w, r, cmpErr(err != nil, err, storage.ErrNotFound))
			return
		}
	}
	local, err := names.ValidateName(in.LocalDir)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if names.Fold(local) == ".nook" {
		s.fail(w, r, &invalid{"“.nook” is used by the sync program itself. Choose another name."})
		return
	}
	existing, err := s.foldersOf(ctx, deviceID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if len(existing) >= maxFoldersPerDev {
		s.fail(w, r, &invalid{"This device already syncs as many folders as it can."})
		return
	}
	for _, f := range existing {
		// Ignoring case: on Windows "Docs" and "docs" are the same folder.
		if names.Fold(f.LocalDir) == names.Fold(local) {
			s.fail(w, r, &taken{"This device already has a synced folder with that name."})
			return
		}
		// One inside the other would sync the same files twice, into two places.
		if f.VolumeID == vol.ID && (names.Within(remote, f.RemotePath) || names.Within(f.RemotePath, remote)) {
			s.fail(w, r, &taken{"This device already syncs that folder, or one that contains it or lies inside it."})
			return
		}
	}
	var id int64
	err = s.db.InTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "INSERT INTO device_folders(device_id, volume_id, remote_path, local_dir) VALUES (?, ?, ?, ?)",
			deviceID, vol.ID, remote, local)
		if err != nil {
			return err
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		return bump(ctx, tx, deviceID)
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.WakeConfig()
	s.record(r, "folder_add", map[string]any{"device": deviceID, "name": deviceName, "volume": vol.ID, "path": remote, "localDir": local})
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"id": id})
}

// setPaused is the shared end of pause and resume.
func (s *Service) setPaused(w http.ResponseWriter, r *http.Request, f folder, query string, action string) {
	ctx := r.Context()
	err := s.db.InTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, query, f.ID); err != nil {
			return err
		}
		return bump(ctx, tx, f.DeviceID)
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.WakeConfig()
	s.record(r, action, map[string]any{"device": f.DeviceID, "folder": f.ID, "localDir": f.LocalDir})
	w.WriteHeader(http.StatusNoContent)
}

// HandlePauseFolder is POST /api/sync/folders/{id}/pause.
func (s *Service) HandlePauseFolder(w http.ResponseWriter, r *http.Request) {
	f, err := s.myFolder(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if f.Paused {
		w.WriteHeader(http.StatusNoContent) // keep the reason it already has
		return
	}
	s.setPaused(w, r, f, "UPDATE device_folders SET paused = 1, paused_reason = 'user' WHERE id = ?", "folder_pause")
}

// HandleResumeFolder is POST /api/sync/folders/{id}/resume. It refuses while
// I cannot write to the volume. Resuming after a safety brake also tells
// the daemon that the deletions it stopped at are wanted (brake_ack).
func (s *Service) HandleResumeFolder(w http.ResponseWriter, r *http.Request) {
	f, err := s.myFolder(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	user := auth.FromContext(r.Context()).User
	if _, err := s.volumes.ResolveFor(r.Context(), user, volumes.ParamFor(user, f.VolumeID), true); err != nil {
		s.fail(w, r, cmpErr(errors.Is(err, volumes.ErrNotFound), errAccessRemoved, err))
		return
	}
	s.setPaused(w, r, f, `UPDATE device_folders SET paused = 0, paused_reason = NULL,
		brake_ack = brake_ack + (CASE WHEN paused_reason = 'safety_brake' THEN 1 ELSE 0 END) WHERE id = ?`, "folder_resume")
}

// HandleRemoveFolder is DELETE /api/sync/folders/{id}: stop syncing it. The
// files stay on both sides.
func (s *Service) HandleRemoveFolder(w http.ResponseWriter, r *http.Request) {
	f, err := s.myFolder(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.setPaused(w, r, f, "DELETE FROM device_folders WHERE id = ?", "folder_remove")
}

// ── Conflicts ──────────────────────────────────────────────────────────────

type conflictJSON struct {
	ID           int64  `json:"id"`
	Vol          string `json:"vol"`
	VolName      string `json:"volName"`
	Path         string `json:"path"`         // the file as the server kept it
	ConflictPath string `json:"conflictPath"` // the device's version, uploaded beside it
	Device       string `json:"device"`
	CreatedAt    int64  `json:"createdAt"`
}

// HandleConflicts is GET /api/sync/conflicts: the open conflicts in the
// volumes I can change. A conflict whose copy somebody has already removed
// or renamed by hand is settled, and is closed here.
func (s *Service) HandleConflicts(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	vols, err := s.volumes.List(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out := []conflictJSON{}
	for _, vol := range vols {
		if !vol.CanWrite {
			continue
		}
		rows, err := s.db.R.QueryContext(ctx, `SELECT c.id, c.path, c.conflict_path, COALESCE(d.name, ''), c.created_at
			FROM conflicts c LEFT JOIN devices d ON d.id = c.device_id
			WHERE c.volume_id = ? AND c.resolved_at IS NULL ORDER BY c.created_at DESC, c.id DESC`, vol.ID)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		var list []conflictJSON
		for rows.Next() {
			c := conflictJSON{Vol: vol.Param, VolName: vol.Name}
			if err := rows.Scan(&c.ID, &c.Path, &c.ConflictPath, &c.Device, &c.CreatedAt); err != nil {
				rows.Close()
				s.fail(w, r, err)
				return
			}
			list = append(list, c)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			s.fail(w, r, err)
			return
		}
		for _, c := range list {
			e, found, err := index.Lookup(ctx, s.db.R, vol.ID, c.ConflictPath)
			if err != nil {
				s.fail(w, r, err)
				return
			}
			if !found || e.Path != c.ConflictPath {
				if err := s.closeConflict(ctx, c.ID); err != nil {
					s.fail(w, r, err)
					return
				}
				continue
			}
			out = append(out, c)
		}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"conflicts": out})
}

func (s *Service) closeConflict(ctx context.Context, id int64) error {
	_, err := s.db.W.ExecContext(ctx, "UPDATE conflicts SET resolved_at = ? WHERE id = ? AND resolved_at IS NULL", s.now().Unix(), id)
	return err
}

// HandleResolveConflict is POST /api/sync/conflicts/{id}/resolve {keep}:
//
//	"server": the device's copy goes to the trash;
//	"device": the server's version goes to the trash and the copy takes its name;
//	"both":   nothing moves, the conflict is just closed.
//
// These are ordinary file operations, so every device learns of them
// through sync, and nothing is erased.
func (s *Service) HandleResolveConflict(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Keep string `json:"keep"`
	}
	if !httpx.DecodeJSON(w, r, &in) {
		return
	}
	ctx := r.Context()
	user := auth.FromContext(ctx).User
	id, perr := strconv.ParseInt(r.PathValue("id"), 10, 64)
	var volumeID int64
	var original, copyPath string
	err := s.db.R.QueryRowContext(ctx, "SELECT volume_id, path, conflict_path FROM conflicts WHERE id = ? AND resolved_at IS NULL", id).
		Scan(&volumeID, &original, &copyPath)
	if perr != nil || errors.Is(err, sql.ErrNoRows) {
		err = errNoConflict
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	vol, err := s.volumes.Resolve(ctx, volumes.ParamFor(user, volumeID), true)
	if err != nil {
		// A conflict in a volume I cannot change does not exist for me.
		s.fail(w, r, cmpErr(errors.Is(err, volumes.ErrNotFound) || errors.Is(err, volumes.ErrReadOnly), errNoConflict, err))
		return
	}
	by := files.Deleter{UserID: user.ID}
	switch in.Keep {
	case "both":
	case "server":
		if err := s.files.Trash(ctx, vol, copyPath, by, nil); err != nil && !errors.Is(err, storage.ErrNotFound) {
			s.fail(w, r, err)
			return
		}
	case "device":
		// Look before touching anything: without the copy there is nothing
		// to keep, and the server's version must not be thrown away for it.
		if e, found, err := index.Lookup(ctx, s.db.R, vol.ID, copyPath); err != nil || !found || e.Path != copyPath {
			s.fail(w, r, cmpErr(err != nil, err, &taken{"The device’s version is no longer there."}))
			return
		}
		if err := s.files.Trash(ctx, vol, original, by, nil); err != nil && !errors.Is(err, storage.ErrNotFound) {
			s.fail(w, r, err)
			return
		}
		if _, err := s.files.Move(ctx, vol, copyPath, original); err != nil {
			s.fail(w, r, err)
			return
		}
	default:
		s.fail(w, r, errBadRequest)
		return
	}
	if err := s.closeConflict(ctx, id); err != nil {
		s.fail(w, r, err)
		return
	}
	s.record(r, "conflict_resolve", map[string]any{"volume": volumeID, "path": original, "keep": in.Keep})
	w.WriteHeader(http.StatusNoContent)
}
