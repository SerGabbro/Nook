package syncapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"nook/internal/files"
	"nook/internal/httpx"
	"nook/internal/index"
	"nook/internal/names"
	"nook/internal/storage"
	"nook/internal/volumes"
)

// The protocol of the nook-sync daemon. Every handler here is behind
// RequireDevice. Paths in requests and responses are relative to the synced
// folder; the server adds the folder's own path and checks every segment.

// entryJSON is a file or folder as the daemon sees it.
type entryJSON struct {
	Path    string `json:"path"`
	IsDir   bool   `json:"isDir"`
	Size    int64  `json:"size"`
	Mtime   int64  `json:"mtime"` // unix milliseconds
	Sha256  string `json:"sha256"`
	Deleted bool   `json:"deleted,omitempty"`
	Seq     int64  `json:"seq"`
}

// relative turns an index entry into what the daemon sees.
func relative(f *folder, e index.Entry) entryJSON {
	p := e.Path
	if f.RemotePath != "" {
		p = strings.TrimPrefix(p, f.RemotePath+"/")
	}
	return entryJSON{Path: p, IsDir: e.IsDir, Size: e.Size, Mtime: e.Mtime, Sha256: e.Sha256, Deleted: e.Deleted, Seq: e.Seq}
}

// full turns a path sent by the daemon into a path of the volume. "" (the
// synced folder itself) is not something the daemon may name.
func full(f *folder, rel string) (string, error) {
	clean, err := names.CleanPath(rel)
	if err != nil {
		return "", err
	}
	if clean == "" {
		return "", errBadRequest
	}
	return names.Join(f.RemotePath, clean), nil
}

// deviceFolder is how every folder endpoint starts: the mapping must belong
// to this device and not be paused, and the device's user must still be
// allowed to change the volume. Checked on every call, so removing a member
// or pausing a folder takes effect at the daemon's very next request.
func (s *Service) deviceFolder(r *http.Request, allowPaused bool) (*Device, *folder, *volumes.Volume, error) {
	ctx := r.Context()
	dev := deviceFrom(ctx)
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		return nil, nil, nil, errNoFolder
	}
	f, err := scanFolder(s.db.R.QueryRowContext(ctx, "SELECT "+folderColumns+" FROM device_folders f WHERE f.id = ? AND f.device_id = ?", id, dev.ID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, nil, errNoFolder
	}
	if err != nil {
		return nil, nil, nil, err
	}
	vol, err := s.volumes.ResolveFor(ctx, dev.User, volumes.ParamFor(dev.User, f.VolumeID), true)
	if errors.Is(err, volumes.ErrNotFound) || errors.Is(err, volumes.ErrReadOnly) {
		// Normally the admin action that removed the access has already
		// paused the folder; make sure, so the Sync page shows why.
		if !f.Paused || f.PausedReason.String != "access_removed" {
			s.pause(ctx, &f, "access_removed")
		}
		return nil, nil, nil, errAccessRemoved
	}
	if err != nil {
		return nil, nil, nil, err
	}
	if f.Paused && !allowPaused {
		return nil, nil, nil, errPaused
	}
	return dev, &f, vol, nil
}

// pause pauses a folder from the device side of the API.
func (s *Service) pause(ctx context.Context, f *folder, reason string) error {
	err := s.db.InTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE device_folders SET paused = 1, paused_reason = ? WHERE id = ?", reason, f.ID); err != nil {
			return err
		}
		return bump(ctx, tx, f.DeviceID)
	})
	if err != nil {
		s.log.Error("sync: could not pause a folder", "folder", f.ID, "reason", reason, "err", err)
		return err
	}
	s.WakeConfig()
	return nil
}

type configFolder struct {
	ID           int64  `json:"id"`
	LocalDir     string `json:"localDir"`
	Paused       bool   `json:"paused"`
	PausedReason string `json:"pausedReason,omitempty"`
	BrakeAck     int64  `json:"brakeAck"`
}

// HandleConfig is GET /api/sync/v1/config[?since=<version>]: what this
// device should sync. With since, the answer waits (up to a minute) until
// the configuration is newer than that; without, it comes at once.
func (s *Service) HandleConfig(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	dev := deviceFrom(ctx)
	since := int64(-1)
	if v := r.URL.Query().Get("since"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			s.fail(w, r, errBadRequest)
			return
		}
		since = n
	}
	deadline := time.NewTimer(s.maxWait)
	defer deadline.Stop()
	for {
		wake := s.configChanged() // before reading, so a change in between is not missed
		var version int64
		var name string
		err := s.db.R.QueryRowContext(ctx, "SELECT config_version, name FROM devices WHERE id = ? AND revoked_at IS NULL", dev.ID).Scan(&version, &name)
		if errors.Is(err, sql.ErrNoRows) {
			// Revoked while waiting.
			httpx.Error(w, http.StatusUnauthorized, "invalid_token", "This device is not connected. Run nook-sync up again.")
			return
		}
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if version == since {
			select {
			case <-wake:
				continue
			case <-ctx.Done():
				return
			case <-deadline.C:
				// Nothing new: the current configuration is still the answer.
			}
		}
		folders, err := s.foldersOf(ctx, dev.ID)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		out := make([]configFolder, 0, len(folders))
		for _, f := range folders {
			out = append(out, configFolder{ID: f.ID, LocalDir: f.LocalDir, Paused: f.Paused, PausedReason: f.PausedReason.String, BrakeAck: f.BrakeAck})
		}
		epoch, err := s.db.Epoch(ctx)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"version": version, "deviceName": name, "epoch": epoch, "folders": out})
		return
	}
}

// HandleChanges is GET /api/sync/v1/folders/{id}/changes?since=<seq>&limit=:
// what changed in the folder since the daemon's cursor, deletions included.
func (s *Service) HandleChanges(w http.ResponseWriter, r *http.Request) {
	_, f, vol, err := s.deviceFolder(r, false)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	q := r.URL.Query()
	since, err := strconv.ParseInt(q.Get("since"), 10, 64)
	if err != nil || since < 0 {
		s.fail(w, r, errBadRequest)
		return
	}
	limit := changesMaxLimit
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			s.fail(w, r, errBadRequest)
			return
		}
		limit = min(n, changesMaxLimit)
	}
	entries, latest, more, err := index.Changes(r.Context(), s.db, vol.ID, f.RemotePath, since, limit)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out := make([]entryJSON, 0, len(entries))
	for _, e := range entries {
		out = append(out, relative(f, e))
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"entries": out, "latestSeq": latest, "more": more})
}

// HandleWait is GET /api/sync/v1/folders/{id}/wait?since=<seq>: answers as
// soon as the volume has changed past since, or after a minute. "changed"
// can be a change outside the synced folder; the daemon then asks for the
// changes, finds none, and moves its cursor.
func (s *Service) HandleWait(w http.ResponseWriter, r *http.Request) {
	_, _, vol, err := s.deviceFolder(r, false)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	since, err := strconv.ParseInt(r.URL.Query().Get("since"), 10, 64)
	if err != nil || since < 0 {
		s.fail(w, r, errBadRequest)
		return
	}
	deadline := time.NewTimer(s.maxWait)
	defer deadline.Stop()
	for {
		wake := s.store.Changed(vol.ID) // before reading the seq, so a change in between is not missed
		seq, err := index.Seq(ctx, s.db.R, vol.ID)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if seq != since {
			httpx.WriteJSON(w, http.StatusOK, map[string]any{"changed": true, "latestSeq": seq})
			return
		}
		select {
		case <-wake:
		case <-ctx.Done():
			return
		case <-deadline.C:
			httpx.WriteJSON(w, http.StatusOK, map[string]any{"changed": false, "latestSeq": seq})
			return
		}
	}
}

// HandleFile is GET /api/sync/v1/folders/{id}/file?path=: the content, with
// the hash the index has for it in X-Sha256 so the daemon can verify what
// it received. Range requests work, so an interrupted download resumes.
func (s *Service) HandleFile(w http.ResponseWriter, r *http.Request) {
	_, f, vol, err := s.deviceFolder(r, false)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	p, err := full(f, r.URL.Query().Get("path"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	e, found, err := index.Lookup(r.Context(), s.db.R, vol.ID, p)
	if err != nil || !found || e.Path != p || e.IsDir {
		s.fail(w, r, cmpErr(err != nil, err, storage.ErrNotFound))
		return
	}
	file, info, err := vol.FS.Open(p)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	defer file.Close()
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("X-Sha256", e.Sha256)
	h.Set("X-Mtime", strconv.FormatInt(e.Mtime, 10))
	// The hash doubles as the validator for If-Range: a resumed download of
	// a file that changed meanwhile starts over instead of being stitched.
	h.Set("ETag", `"`+e.Sha256+`"`)
	http.ServeContent(w, r, "", info.Mtime, file)
}

// HandleCreateUpload is POST /api/sync/v1/folders/{id}/uploads {size, path}:
// start the upload of one file (the usual protocol, owned by the device).
func (s *Service) HandleCreateUpload(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Size int64  `json:"size"`
		Path string `json:"path"`
	}
	if !httpx.DecodeJSON(w, r, &in) {
		return
	}
	dev, f, vol, err := s.deviceFolder(r, false)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	if in.Size < 0 {
		s.fail(w, r, errBadRequest)
		return
	}
	// Refuse now what cannot fit, counting only the growth of a replaced file.
	var replaced int64
	if in.Path != "" {
		p, err := full(f, in.Path)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if e, found, err := index.Lookup(ctx, s.db.R, vol.ID, p); err != nil {
			s.fail(w, r, err)
			return
		} else if found && !e.IsDir {
			replaced = e.Size
		}
	}
	if err := s.files.CheckQuota(ctx, vol, in.Size-replaced); err != nil {
		s.fail(w, r, err)
		return
	}
	up, err := s.uploads.Create(ctx, "device", dev.ID, in.Size)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"id": up.ID, "chunkSize": storage.ChunkBytes, "offset": 0})
}

func (s *Service) deviceUpload(r *http.Request) (storage.Upload, error) {
	return s.uploads.Get(r.Context(), r.PathValue("id"), "device", deviceFrom(r.Context()).ID)
}

// HandleUploadChunk is PUT /api/sync/v1/uploads/{id}.
func (s *Service) HandleUploadChunk(w http.ResponseWriter, r *http.Request) {
	up, err := s.deviceUpload(r)
	if err == nil {
		err = s.files.AppendChunk(w, r, up)
	}
	if err != nil {
		s.fail(w, r, err)
	}
}

// HandleUploadStatus is HEAD /api/sync/v1/uploads/{id}.
func (s *Service) HandleUploadStatus(w http.ResponseWriter, r *http.Request) {
	up, err := s.deviceUpload(r)
	if err != nil {
		w.WriteHeader(http.StatusNotFound) // HEAD has no body; the status says it all
		return
	}
	files.WriteUploadStatus(w, up)
}

// HandleCancelUpload is DELETE /api/sync/v1/uploads/{id}.
func (s *Service) HandleCancelUpload(w http.ResponseWriter, r *http.Request) {
	up, err := s.deviceUpload(r)
	if err == nil {
		err = s.uploads.Remove(r.Context(), up.ID)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// current describes what is at a path for a 409 answer.
func current(f *folder, e index.Entry, found bool) *entryJSON {
	if !found {
		return nil
	}
	ej := relative(f, e)
	return &ej
}

// HandleCommit is POST /api/sync/v1/folders/{id}/commit
// {uploadId, path, baseSha256, conflictOf, mtime}: the uploaded file becomes
// path, but only if what is there now is what the daemon last saw:
//
//	baseSha256 = ""   → nothing may be there (a new file);
//	baseSha256 = hash → a file with exactly that content must be there.
//
// Otherwise 409 with what is there, and the daemon decides again. This is
// what makes a lost update impossible. conflictOf names the file this one
// is a conflict copy of; the pair then shows up on the Sync page.
func (s *Service) HandleCommit(w http.ResponseWriter, r *http.Request) {
	var in struct {
		UploadID   string `json:"uploadId"`
		Path       string `json:"path"`
		BaseSha256 string `json:"baseSha256"`
		ConflictOf string `json:"conflictOf"`
		Mtime      int64  `json:"mtime"` // unix milliseconds; 0 = now
	}
	if !httpx.DecodeJSON(w, r, &in) {
		return
	}
	dev, f, vol, err := s.deviceFolder(r, false)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	p, err := full(f, in.Path)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var original string
	if in.ConflictOf != "" {
		if original, err = full(f, in.ConflictOf); err != nil {
			s.fail(w, r, err)
			return
		}
	}
	up, err := s.uploads.Get(ctx, in.UploadID, "device", dev.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	opt := files.CommitOptions{
		OnCollision: files.Overwrite,
		Precondition: func(e index.Entry, found bool) error {
			matches := found && !e.IsDir && e.Path == p && e.Sha256 == in.BaseSha256
			if (in.BaseSha256 == "" && found) || (in.BaseSha256 != "" && !matches) {
				return &conflictError{current(f, e, found)}
			}
			return nil
		},
		Extra: func(tx *sql.Tx, e index.Entry) error {
			if original == "" {
				return nil
			}
			_, err := tx.ExecContext(ctx, "INSERT INTO conflicts(volume_id, path, conflict_path, device_id, created_at) VALUES (?, ?, ?, ?, ?)",
				vol.ID, original, e.Path, dev.ID, s.now().Unix())
			return err
		},
	}
	if in.Mtime > 0 {
		opt.Mtime = time.UnixMilli(in.Mtime)
	}
	e, err := s.files.Commit(ctx, vol, up, p, opt)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, relative(f, e))
}

// HandleDelete is POST /api/sync/v1/folders/{id}/delete {path, baseSha256}:
// the file was deleted on the device. Same precondition as a commit; the
// file goes to the trash, labelled with the device, so a deletion made by a
// device is never the end of a file. A folder (baseSha256 = "") must be
// empty: the daemon deletes what it knows inside first, and anything it did
// not know about stays.
func (s *Service) HandleDelete(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Path       string `json:"path"`
		BaseSha256 string `json:"baseSha256"`
	}
	if !httpx.DecodeJSON(w, r, &in) {
		return
	}
	dev, f, vol, err := s.deviceFolder(r, false)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	p, err := full(f, in.Path)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	err = s.files.Trash(ctx, vol, p, files.Deleter{DeviceID: dev.ID}, func(e index.Entry) error {
		if e.IsDir {
			if in.BaseSha256 != "" {
				return &conflictError{current(f, e, true)}
			}
			children, err := index.Children(ctx, s.db.R, vol.ID, p)
			if err == nil && len(children) > 0 {
				err = errNotEmpty
			}
			return err
		}
		if e.Sha256 != in.BaseSha256 {
			return &conflictError{current(f, e, true)}
		}
		return nil
	})
	// Already gone is what the daemon wanted.
	if err != nil && !errors.Is(err, storage.ErrNotFound) {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// HandleMkdir is POST /api/sync/v1/folders/{id}/mkdir {path}: make the
// folder, with its parents, unless it is there already.
func (s *Service) HandleMkdir(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Path string `json:"path"`
	}
	if !httpx.DecodeJSON(w, r, &in) {
		return
	}
	_, f, vol, err := s.deviceFolder(r, false)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	p, err := full(f, in.Path)
	if err == nil {
		err = s.files.EnsureDir(r.Context(), vol, p)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// HandleBrake is POST /api/sync/v1/folders/{id}/brake {deletes, total}: the
// daemon refuses to carry out a mass deletion (an unmounted drive looks
// exactly like "everything was deleted") and pauses the folder until its
// owner says, on the Sync page, that it is intended.
func (s *Service) HandleBrake(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Deletes int64 `json:"deletes"`
		Total   int64 `json:"total"`
	}
	if !httpx.DecodeJSON(w, r, &in) {
		return
	}
	dev, f, _, err := s.deviceFolder(r, true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !f.Paused {
		if err := s.pause(r.Context(), f, "safety_brake"); err != nil {
			s.fail(w, r, err)
			return
		}
		s.audit.Record(r.Context(), dev.User.ID, s.proxies.ClientIP(r), "folder_pause", map[string]any{
			"device": dev.ID, "folder": f.ID, "localDir": f.LocalDir, "reason": "safety_brake", "deletes": in.Deletes, "total": in.Total,
		})
	}
	w.WriteHeader(http.StatusNoContent)
}

// folderStatus is what a daemon reports about one folder; it is stored
// after validation and shown on the Sync page.
type folderStatus struct {
	ID        int64    `json:"id"`
	State     string   `json:"state"` // idle | syncing | error | paused
	Pending   int64    `json:"pending"`
	LastError string   `json:"lastError"`
	LastSeq   int64    `json:"lastSeq"`
	Skipped   []string `json:"skipped"` // names that cannot be synced (invalid on some system)
}

var states = map[string]bool{"idle": true, "syncing": true, "error": true, "paused": true}

// HandleStatus is POST /api/sync/v1/status {folders: [...]}: sent on every
// change and at least every 30 seconds; it is also the heartbeat.
func (s *Service) HandleStatus(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Folders []folderStatus `json:"folders"`
	}
	if !httpx.DecodeJSON(w, r, &in) {
		return
	}
	ctx := r.Context()
	dev := deviceFrom(ctx)
	if len(in.Folders) > maxFoldersPerDev {
		s.fail(w, r, errBadRequest)
		return
	}
	now := s.now().Unix()
	err := s.db.InTx(ctx, func(tx *sql.Tx) error {
		for _, st := range in.Folders {
			if !states[st.State] || st.Pending < 0 || st.LastSeq < 0 {
				return errBadRequest
			}
			st.LastError = cleanLabel(st.LastError, 300)
			if len(st.Skipped) > 20 {
				st.Skipped = st.Skipped[:20]
			}
			for i, name := range st.Skipped {
				st.Skipped[i] = cleanLabel(name, 255)
			}
			js, err := json.Marshal(st)
			if err != nil {
				return err
			}
			// device_id in the WHERE: a device reports on its own folders only.
			if _, err := tx.ExecContext(ctx, `UPDATE device_folders SET status = ?1, last_seq = ?2,
				last_sync_at = CASE WHEN ?3 = 'idle' THEN ?4 ELSE last_sync_at END WHERE id = ?5 AND device_id = ?6`,
				string(js), st.LastSeq, st.State, now, st.ID, dev.ID); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, "UPDATE devices SET last_seen_at = ? WHERE id = ?", now, dev.ID)
		return err
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
