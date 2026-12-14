package files

import (
	"database/sql"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"time"

	"nook/internal/auth"
	"nook/internal/httpx"
	"nook/internal/index"
	"nook/internal/names"
	"nook/internal/storage"
	"nook/internal/volumes"
)

type volumeJSON struct {
	ID       string `json:"id"` // "me" or the space ID
	Name     string `json:"name"`
	Kind     string `json:"kind"`
	CanWrite bool   `json:"canWrite"`
	// CanManage: rename, members, delete. Administrators manage every space
	// whether or not they are members; that is the Admin page's business.
	CanManage bool   `json:"canManage"`
	Used      int64  `json:"used"`      // bytes in files
	Trash     int64  `json:"trashUsed"` // bytes in the trash (also counts toward the quota)
	Quota     *int64 `json:"quota"`     // null = unlimited
}

func (s *Service) volumeJSON(r *http.Request, v *volumes.Volume) (volumeJSON, error) {
	files, trash, err := index.Usage(r.Context(), s.db.R, v.ID)
	out := volumeJSON{ID: v.Param, Name: v.Name, Kind: v.Kind, CanWrite: v.CanWrite, CanManage: v.CanManage, Used: files, Trash: trash}
	if v.Quota.Valid {
		out.Quota = &v.Quota.Int64
	}
	return out, err
}

// HandleVolumes is GET /api/volumes: my volume and the spaces I belong to.
func (s *Service) HandleVolumes(w http.ResponseWriter, r *http.Request) {
	vols, err := s.volumes.List(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out := make([]volumeJSON, 0, len(vols))
	for _, v := range vols {
		vj, err := s.volumeJSON(r, v)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		out = append(out, vj)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"volumes": out})
}

// HandleUsage is GET /api/me/usage: how full my personal volume is.
func (s *Service) HandleUsage(w http.ResponseWriter, r *http.Request) {
	v, err := s.volumes.Resolve(r.Context(), "me", false)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	vj, err := s.volumeJSON(r, v)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, vj)
}

// HandleList is GET /api/files?vol=&path=: the contents of one folder,
// folders first, then by name.
func (s *Service) HandleList(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	vol, err := s.volumes.Resolve(ctx, r.URL.Query().Get("vol"), false)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	dir, err := names.CleanPath(r.URL.Query().Get("path"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if dir != "" {
		e, found, err := index.Lookup(ctx, s.db.R, vol.ID, dir)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if !found || e.Path != dir || !e.IsDir {
			s.fail(w, r, storage.ErrNotFound)
			return
		}
	}
	children, err := index.Children(ctx, s.db.R, vol.ID, dir)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	sort.Slice(children, func(i, j int) bool {
		a, b := children[i], children[j]
		if a.IsDir != b.IsDir {
			return a.IsDir
		}
		return names.Fold(a.Path) < names.Fold(b.Path)
	})
	entries := make([]entryJSON, 0, len(children))
	for _, c := range children {
		entries = append(entries, toJSON(c))
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"path": dir, "canWrite": vol.CanWrite, "entries": entries})
}

// HandleMkdir is POST /api/files/mkdir {vol, path}. Missing parents are
// created too; an existing folder at path is a conflict.
func (s *Service) HandleMkdir(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Vol  string `json:"vol"`
		Path string `json:"path"`
	}
	if !httpx.DecodeJSON(w, r, &in) {
		return
	}
	ctx := r.Context()
	vol, err := s.volumes.Resolve(ctx, in.Vol, true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	p, err := names.CleanPath(in.Path)
	if err != nil || p == "" {
		s.fail(w, r, cmpErr(err, errBadRequest))
		return
	}
	defer s.store.Lock(vol.ID)()

	if _, found, err := index.Lookup(ctx, s.db.R, vol.ID, p); err != nil || found {
		s.fail(w, r, cmpErr(err, storage.ErrExists))
		return
	}
	dirs, err := MissingDirs(ctx, s.db.R, vol.ID, p)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	entries, err := MakeDirs(vol.FS, append(dirs, p))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.inTx(ctx, func(tx *sql.Tx) error { return index.Put(ctx, tx, vol.ID, entries...) }); err != nil {
		s.fail(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, toJSON(entries[len(entries)-1]))
}

// cmpErr returns err if it is set, otherwise fallback.
func cmpErr(err, fallback error) error {
	if err != nil {
		return err
	}
	return fallback
}

// HandleCommit is POST /api/files/commit {uploadId, vol, path, overwrite, mtime}:
// the finished upload becomes the file at path.
func (s *Service) HandleCommit(w http.ResponseWriter, r *http.Request) {
	var in struct {
		UploadID  string `json:"uploadId"`
		Vol       string `json:"vol"`
		Path      string `json:"path"`
		Overwrite bool   `json:"overwrite"`
		Mtime     int64  `json:"mtime"` // optional: the file's own modification time, unix ms
	}
	if !httpx.DecodeJSON(w, r, &in) {
		return
	}
	ctx := r.Context()
	user := auth.FromContext(ctx).User
	vol, err := s.volumes.Resolve(ctx, in.Vol, true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	p, err := names.CleanPath(in.Path)
	if err != nil || p == "" {
		s.fail(w, r, cmpErr(err, errBadRequest))
		return
	}
	up, err := s.uploads.Get(ctx, in.UploadID, "user", user.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	onCollision := Refuse
	if in.Overwrite {
		onCollision = Overwrite
	}
	var mtime time.Time
	if in.Mtime > 0 {
		mtime = time.UnixMilli(in.Mtime)
	}
	file, err := s.Commit(ctx, vol, up, p, CommitOptions{OnCollision: onCollision, Mtime: mtime})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, toJSON(file))
}

// HandleMove is POST /api/files/move {vol, from, to}: rename and/or move
// within one volume. to is the full new path.
func (s *Service) HandleMove(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Vol  string `json:"vol"`
		From string `json:"from"`
		To   string `json:"to"`
	}
	if !httpx.DecodeJSON(w, r, &in) {
		return
	}
	ctx := r.Context()
	vol, err := s.volumes.Resolve(ctx, in.Vol, true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	from, err := names.CleanPath(in.From)
	if err != nil || from == "" {
		s.fail(w, r, cmpErr(err, errBadRequest))
		return
	}
	to, err := names.CleanPath(in.To)
	if err != nil || to == "" {
		s.fail(w, r, cmpErr(err, errBadRequest))
		return
	}
	moved, err := s.Move(ctx, vol, from, to)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, toJSON(moved))
}

// HandleDelete is POST /api/files/delete {vol, paths[]}. Nothing is erased:
// each item moves to the volume's trash.
func (s *Service) HandleDelete(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Vol   string   `json:"vol"`
		Paths []string `json:"paths"`
	}
	if !httpx.DecodeJSON(w, r, &in) {
		return
	}
	ctx := r.Context()
	user := auth.FromContext(ctx).User
	vol, err := s.volumes.Resolve(ctx, in.Vol, true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if len(in.Paths) == 0 || len(in.Paths) > 1000 {
		s.fail(w, r, errBadRequest)
		return
	}
	paths := make([]string, 0, len(in.Paths))
	for _, raw := range in.Paths {
		p, err := names.CleanPath(raw)
		if err != nil || p == "" {
			s.fail(w, r, cmpErr(err, errBadRequest))
			return
		}
		paths = append(paths, p)
	}
	// Parents before children, so a child of an already deleted folder is
	// recognised and skipped instead of failing as "not found".
	sort.Strings(paths)
	defer s.store.Lock(vol.ID)()

	deleted := 0
	var done []string
	for _, p := range paths {
		covered := false
		for _, d := range done {
			if names.Within(p, d) {
				covered = true
				break
			}
		}
		if covered {
			continue
		}
		if err := s.trashLocked(ctx, vol, p, Deleter{UserID: user.ID}, nil); err != nil {
			s.fail(w, r, err)
			return
		}
		done = append(done, p)
		deleted++
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": deleted})
}

// HandleCreateUpload is POST /api/uploads {size, vol, path}: start a
// resumable upload. The quota of the target volume is checked up front so a
// file that cannot fit is refused before any byte is sent. path is optional:
// the intended destination, so that replacing a file only counts the
// difference. The check that matters is repeated at commit.
func (s *Service) HandleCreateUpload(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Size int64  `json:"size"`
		Vol  string `json:"vol"`
		Path string `json:"path"`
	}
	if !httpx.DecodeJSON(w, r, &in) {
		return
	}
	ctx := r.Context()
	vol, err := s.volumes.Resolve(ctx, in.Vol, true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if in.Size < 0 {
		s.fail(w, r, errBadRequest)
		return
	}
	if in.Size > s.uploads.MaxSize() {
		s.fail(w, r, storage.ErrTooLarge)
		return
	}
	var replaced int64
	if in.Path != "" {
		p, err := names.CleanPath(in.Path)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if e, found, err := index.Lookup(ctx, s.db.R, vol.ID, p); err != nil {
			s.fail(w, r, err)
			return
		} else if found && e.Path == p && !e.IsDir {
			replaced = e.Size
		}
	}
	if err := s.checkQuota(ctx, s.db.R, vol, in.Size-replaced); err != nil {
		s.fail(w, r, err)
		return
	}
	up, err := s.uploads.Create(ctx, "user", auth.FromContext(ctx).User.ID, in.Size)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"id": up.ID, "chunkSize": storage.ChunkBytes, "offset": 0})
}

// HandleUploadChunk is PUT /api/uploads/{id} with an Upload-Offset header:
// append the body at that position.
func (s *Service) HandleUploadChunk(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	up, err := s.uploads.Get(ctx, r.PathValue("id"), "user", auth.FromContext(ctx).User.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.AppendChunk(w, r, up); err != nil {
		s.fail(w, r, err)
	}
}

// AppendChunk appends the body of r to up at the position named by its
// Upload-Offset header and, on success, writes the response. It is the PUT
// of the upload protocol, whoever owns the session (a user, a receive link,
// a sync device); the caller has checked that.
func (s *Service) AppendChunk(w http.ResponseWriter, r *http.Request, up storage.Upload) error {
	offset, err := strconv.ParseInt(r.Header.Get("Upload-Offset"), 10, 64)
	if err != nil || offset < 0 {
		return errBadRequest
	}
	// A chunk on a slow link can take a while; give each one its own
	// generous deadline instead of a server-wide timeout.
	http.NewResponseController(w).SetReadDeadline(time.Now().Add(10 * time.Minute))
	body := http.MaxBytesReader(w, r.Body, storage.MaxChunkBytes)
	newOffset, err := s.uploads.Append(r.Context(), up, offset, body)
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		err = storage.ErrTooLarge
	}
	if err != nil {
		return err
	}
	w.Header().Set("Upload-Offset", itoa(newOffset))
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"offset": newOffset})
	return nil
}

// WriteUploadStatus answers the HEAD of the upload protocol: where to resume.
func WriteUploadStatus(w http.ResponseWriter, up storage.Upload) {
	w.Header().Set("Upload-Offset", itoa(up.Received))
	w.Header().Set("Upload-Length", itoa(up.Size))
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

// ErrBadRequest is the generic "invalid request" of the upload helpers.
var ErrBadRequest = errBadRequest

// HandleUploadStatus is HEAD /api/uploads/{id}: where to resume from.
func (s *Service) HandleUploadStatus(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	up, err := s.uploads.Get(ctx, r.PathValue("id"), "user", auth.FromContext(ctx).User.ID)
	if err != nil {
		// HEAD responses have no body; the status says it all.
		w.WriteHeader(http.StatusNotFound)
		return
	}
	WriteUploadStatus(w, up)
}

// HandleCancelUpload is DELETE /api/uploads/{id}.
func (s *Service) HandleCancelUpload(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	up, err := s.uploads.Get(ctx, r.PathValue("id"), "user", auth.FromContext(ctx).User.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.uploads.Remove(ctx, up.ID); err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// queryPaths reads and validates the repeated "paths" query parameter.
func queryPaths(r *http.Request) ([]string, error) {
	raw := r.URL.Query()["paths"]
	if len(raw) == 0 || len(raw) > 1000 {
		return nil, errBadRequest
	}
	out := make([]string, 0, len(raw))
	for _, p := range raw {
		clean, err := names.CleanPath(p)
		if err != nil {
			return nil, err
		}
		if clean == "" {
			return nil, errBadRequest
		}
		out = append(out, clean)
	}
	return out, nil
}
