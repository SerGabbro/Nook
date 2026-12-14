package transfers

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"

	"nook/internal/auth"
	"nook/internal/files"
	"nook/internal/httpx"
	"nook/internal/index"
	"nook/internal/names"
	"nook/internal/storage"
	"nook/internal/volumes"
)

type transferJSON struct {
	ID            string `json:"id"`
	Kind          string `json:"kind"`
	Title         string `json:"title"`
	Message       string `json:"message"`
	Status        string `json:"status"` // active | expired | revoked | exhausted
	URL           string `json:"url"`    // "" if the link can no longer be shown
	HasPassword   bool   `json:"hasPassword"`
	CreatedAt     int64  `json:"createdAt"`
	ExpiresAt     int64  `json:"expiresAt"`
	Files         int    `json:"files"` // on offer (send) or received so far (receive)
	Size          int64  `json:"size"`
	MaxDownloads  *int64 `json:"maxDownloads"`
	DownloadCount int64  `json:"downloadCount"`
	// Receive links only.
	Inbox      bool   `json:"inbox"`                // files wait on the Transfers page, not in a folder
	TargetVol  string `json:"targetVol,omitempty"`  // "me" or a space ID; "" if I can no longer write there
	TargetName string `json:"targetName,omitempty"` // the space's name
	TargetDir  string `json:"targetDir"`
	MaxBytes   *int64 `json:"maxBytes"`
	MaxFiles   *int64 `json:"maxFiles"`
}

type fileJSON struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Size      int64  `json:"size"`
	Uploader  string `json:"uploader,omitempty"`
	CreatedAt int64  `json:"createdAt,omitempty"`
}

type noteJSON struct {
	Uploader  string `json:"uploader"`
	Note      string `json:"note"`
	CreatedAt int64  `json:"createdAt"`
}

func nullable(n sql.NullInt64) *int64 {
	if !n.Valid {
		return nil
	}
	return &n.Int64
}

// baseURL is where links point: the public address if there is one, else
// the private one, else wherever this request came in.
func (s *Service) baseURL(r *http.Request) string {
	switch {
	case s.cfg.PublicURL != "":
		return s.cfg.PublicURL
	case s.cfg.PrivateURL != "":
		return s.cfg.PrivateURL
	}
	scheme := "http"
	if s.proxies.IsHTTPS(r) {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

func (s *Service) toJSON(r *http.Request, t *transfer) (transferJSON, error) {
	ctx := r.Context()
	out := transferJSON{
		ID: t.ID, Kind: t.Kind, Title: t.Title, Message: t.Message, Status: t.status(s.now()),
		HasPassword: t.PasswordHash.Valid, CreatedAt: t.CreatedAt, ExpiresAt: t.ExpiresAt,
		MaxDownloads: nullable(t.MaxDownloads), DownloadCount: t.DownloadCount,
		TargetDir: t.TargetDir.String, MaxBytes: nullable(t.MaxBytes), MaxFiles: nullable(t.MaxFiles),
		Inbox: t.Inbox,
	}
	// If the server key was replaced, old links still work for those who
	// have them but can no longer be re-derived: say so by leaving URL empty.
	if token := s.token(t.ID); auth.HashToken(token) == t.TokenHash {
		prefix := "/t/"
		if t.Kind == "receive" {
			prefix = "/r/"
		}
		out.URL = s.baseURL(r) + prefix + token
	}
	err := s.db.R.QueryRowContext(ctx, "SELECT count(*), COALESCE(SUM(size), 0) FROM transfer_files WHERE transfer_id = ?", t.ID).
		Scan(&out.Files, &out.Size)
	if err != nil {
		return out, err
	}
	if t.Kind == "receive" && t.TargetVolume.Valid {
		user := auth.FromContext(ctx).User
		vol, err := s.volumes.Resolve(ctx, volumes.ParamFor(user, t.TargetVolume.Int64), true)
		switch {
		case err == nil:
			out.TargetVol, out.TargetName = vol.Param, vol.Name
		case !errors.Is(err, volumes.ErrNotFound) && !errors.Is(err, volumes.ErrReadOnly):
			return out, err
		}
	}
	return out, nil
}

// mine loads one of the caller's transfers. Somebody else's is "not found".
func (s *Service) mine(ctx context.Context, id string) (transfer, error) {
	if !storage.ValidID(id) {
		return transfer{}, errNotFound
	}
	t, err := scan(s.db.R.QueryRowContext(ctx, "SELECT "+columns+" FROM transfers WHERE id = ? AND user_id = ?",
		id, auth.FromContext(ctx).User.ID))
	if errors.Is(err, sql.ErrNoRows) {
		err = errNotFound
	}
	return t, err
}

func (s *Service) record(r *http.Request, userID int64, action string, detail map[string]any) {
	s.audit.Record(r.Context(), userID, s.proxies.ClientIP(r), action, detail)
}

// HandleList is GET /api/transfers: my links, newest first.
func (s *Service) HandleList(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	rows, err := s.db.R.QueryContext(ctx, "SELECT "+columns+" FROM transfers WHERE user_id = ? ORDER BY created_at DESC, num DESC",
		auth.FromContext(ctx).User.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var list []transfer
	for rows.Next() {
		t, err := scan(rows)
		if err != nil {
			rows.Close()
			s.fail(w, r, err)
			return
		}
		list = append(list, t)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		s.fail(w, r, err)
		return
	}
	out := make([]transferJSON, 0, len(list))
	for i := range list {
		tj, err := s.toJSON(r, &list[i])
		if err != nil {
			s.fail(w, r, err)
			return
		}
		out = append(out, tj)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"transfers": out, "maxDays": s.cfg.TransferMaxDays})
}

// HandleGet is GET /api/transfers/{id}: one link with its files and, for a
// receive link, the notes people left.
func (s *Service) HandleGet(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	t, err := s.mine(ctx, r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	tj, err := s.toJSON(r, &t)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	fileList, err := s.fileList(ctx, t.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	notes := []noteJSON{}
	rows, err := s.db.R.QueryContext(ctx, "SELECT uploader, note, created_at FROM transfer_notes WHERE transfer_id = ? ORDER BY id DESC", t.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var n noteJSON
		if err := rows.Scan(&n.Uploader, &n.Note, &n.CreatedAt); err != nil {
			s.fail(w, r, err)
			return
		}
		notes = append(notes, n)
	}
	if err := rows.Err(); err != nil {
		s.fail(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"transfer": tj, "files": fileList, "notes": notes})
}

// fileList returns the files of a transfer by name.
func (s *Service) fileList(ctx context.Context, transferID string) ([]fileJSON, error) {
	rows, err := s.db.R.QueryContext(ctx,
		"SELECT id, name, size, uploader, created_at FROM transfer_files WHERE transfer_id = ? ORDER BY name COLLATE NOCASE, id", transferID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []fileJSON{}
	for rows.Next() {
		var f fileJSON
		if err := rows.Scan(&f.ID, &f.Name, &f.Size, &f.Uploader, &f.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// item is one file about to become part of a send link.
type item struct {
	id     string
	name   string
	size   int64
	sha    string
	upload *storage.Upload          // a file uploaded for this transfer, or
	open   func() (*os.File, error) // a file of the cloud, to be copied
}

// uniqueNames renames items whose names collide ignoring case
// ("a.txt", "A.txt" → "a.txt", "A (1).txt"): the download page and the zip
// need every name once.
func uniqueNames(items []item) {
	seen := map[string]bool{}
	for i := range items {
		items[i].name = freeName(items[i].name, seen)
		seen[names.Fold(items[i].name)] = true
	}
}

// freeName returns name, or name with " (1)", " (2)", … before the
// extension: the first whose folded form is not in taken.
func freeName(name string, taken map[string]bool) string {
	candidate := name
	for n := 1; taken[names.Fold(candidate)]; n++ {
		candidate = names.WithSuffix(name, fmt.Sprintf(" (%d)", n))
	}
	return candidate
}

// HandleCreateSend is POST /api/transfers/send
// {title, message, expiresIn, password, maxDownloads, uploads: [{uploadId, name}], cloud: [{vol, path}]}.
// uploads are finished upload sessions (the usual /api/uploads protocol);
// cloud names files or folders of my volumes, which are copied.
func (s *Service) HandleCreateSend(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Title        string `json:"title"`
		Message      string `json:"message"`
		ExpiresIn    int64  `json:"expiresIn"`
		Password     string `json:"password"`
		MaxDownloads *int64 `json:"maxDownloads"`
		Uploads      []struct {
			UploadID string `json:"uploadId"`
			Name     string `json:"name"`
		} `json:"uploads"`
		Cloud []struct {
			Vol  string `json:"vol"`
			Path string `json:"path"`
		} `json:"cloud"`
	}
	if !httpx.DecodeJSON(w, r, &in) {
		return
	}
	ctx := r.Context()
	user := auth.FromContext(ctx).User
	bad := func(err error) { s.fail(w, r, err) }

	title, err := cleanText(in.Title, "title", maxTitleRunes, false)
	if err != nil {
		bad(err)
		return
	}
	message, err := cleanText(in.Message, "message", maxMessageRunes, true)
	if err != nil {
		bad(err)
		return
	}
	expiresAt, err := s.lifetime(in.ExpiresIn)
	if err != nil {
		bad(err)
		return
	}
	if in.MaxDownloads != nil && (*in.MaxDownloads < 1 || *in.MaxDownloads > 1_000_000) {
		bad(&invalid{"The download limit must be at least 1."})
		return
	}
	if len(in.Uploads)+len(in.Cloud) == 0 {
		bad(errNoFiles)
		return
	}
	if len(in.Uploads)+len(in.Cloud) > maxFilesPerSend {
		bad(errTooMany)
		return
	}

	// Collect what will be offered, before touching anything.
	var items []item
	var total int64
	for _, u := range in.Uploads {
		up, err := s.uploads.Get(ctx, u.UploadID, "user", user.ID)
		if err != nil {
			bad(err)
			return
		}
		if up.Received != up.Size {
			bad(storage.ErrIncomplete)
			return
		}
		name, err := names.CleanPath(u.Name)
		if err != nil || name == "" {
			bad(cmp(err, errBadRequest))
			return
		}
		items = append(items, item{id: storage.NewID(), name: name, size: up.Size, upload: &up})
		total += up.Size
	}
	for _, c := range in.Cloud {
		vol, err := s.volumes.Resolve(ctx, c.Vol, false)
		if err != nil {
			bad(err)
			return
		}
		p, err := names.CleanPath(c.Path)
		if err != nil || p == "" {
			bad(cmp(err, errBadRequest))
			return
		}
		err = vol.FS.Walk(p, func(rel string, info storage.Info, open func() (*os.File, error)) error {
			if info.IsDir {
				return nil // folders exist through the files in them
			}
			if len(items) >= maxFilesPerSend {
				return errTooMany
			}
			items = append(items, item{id: storage.NewID(), name: rel, size: info.Size, open: open})
			total += info.Size
			return nil
		})
		if err != nil {
			bad(err)
			return
		}
	}
	if len(items) == 0 {
		bad(errNoFiles) // only empty folders were chosen
		return
	}
	uniqueNames(items)
	if err := s.checkSendQuota(ctx, user, total); err != nil {
		bad(err)
		return
	}
	pwHash, err := passwordHash(in.Password)
	if err != nil {
		bad(err)
		return
	}

	// Store the files. If anything fails, the whole directory goes.
	id := storage.NewID()
	undo := func() {
		if err := s.store.RemoveTransfer(id); err != nil {
			s.log.Error("transfers: could not remove a half-made transfer", "transfer", id, "err", err)
		}
	}
	for i := range items {
		it := &items[i]
		if err := ctx.Err(); err != nil { // the client gave up: stop copying
			undo()
			return
		}
		if it.upload != nil {
			if it.sha, err = s.uploads.Finish(ctx, *it.upload); err == nil {
				err = s.store.PlaceTransferUpload(it.upload.ID, id, it.id)
			}
		} else {
			err = s.copyIn(it, id)
		}
		if err != nil {
			undo()
			bad(err)
			return
		}
	}

	now := s.now().Unix()
	ctx = context.WithoutCancel(ctx) // the files are in place: record them even if the client left
	err = s.db.InTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO transfers(id, user_id, kind, token_hash, title, message, password_hash,
			expires_at, max_downloads, created_at) VALUES (?, ?, 'send', ?, ?, ?, ?, ?, ?, ?)`,
			id, user.ID, auth.HashToken(s.token(id)), title, message, pwHash, expiresAt, in.MaxDownloads, now); err != nil {
			return err
		}
		for _, it := range items {
			if _, err := tx.ExecContext(ctx, "INSERT INTO transfer_files(id, transfer_id, name, size, sha256, created_at) VALUES (?, ?, ?, ?, ?, ?)",
				it.id, id, it.name, it.size, it.sha, now); err != nil {
				return err
			}
			if it.upload != nil {
				if _, err := tx.ExecContext(ctx, "DELETE FROM uploads WHERE id = ?", it.upload.ID); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		undo()
		bad(err)
		return
	}
	for _, it := range items {
		if it.upload != nil {
			s.uploads.Forget(it.upload.ID)
		}
	}
	s.record(r, user.ID, "transfer_create", map[string]any{"transfer": id, "kind": "send", "files": len(items), "bytes": total,
		"password": pwHash != nil})
	s.respond(w, r, id, http.StatusCreated)
}

// copyIn copies one cloud file into the transfer.
func (s *Service) copyIn(it *item, transferID string) error {
	f, err := it.open()
	if err != nil {
		return err
	}
	defer f.Close()
	// The file may have changed since it was listed; what was copied counts.
	it.size, it.sha, err = s.store.CopyToTransfer(io.Reader(f), transferID, it.id)
	return err
}

// checkSendQuota counts the files of my send links toward my own quota:
// they take the same disk, and without this a link would be a way around it.
func (s *Service) checkSendQuota(ctx context.Context, user auth.User, adding int64) error {
	vol, err := s.volumes.Resolve(ctx, "me", false)
	if err != nil || !vol.Quota.Valid {
		return err
	}
	used, trash, err := index.Usage(ctx, s.db.R, vol.ID)
	if err != nil {
		return err
	}
	var offered int64
	err = s.db.R.QueryRowContext(ctx, `SELECT COALESCE(SUM(f.size), 0) FROM transfer_files f JOIN transfers t ON t.id = f.transfer_id
		WHERE t.user_id = ? AND t.kind = 'send' AND t.revoked_at IS NULL`, user.ID).Scan(&offered)
	if err != nil {
		return err
	}
	if used+trash+offered+adding > vol.Quota.Int64 {
		return files.ErrQuota
	}
	return nil
}

// HandleCreateReceive is POST /api/transfers/receive
// {title, expiresIn, password, maxBytes, maxFiles}. What people send waits
// in the link's inbox on the Transfers page, apart from the cloud: the owner
// downloads it, saves it into a folder, or deletes it.
func (s *Service) HandleCreateReceive(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Title     string `json:"title"`
		ExpiresIn int64  `json:"expiresIn"`
		Password  string `json:"password"`
		MaxBytes  *int64 `json:"maxBytes"`
		MaxFiles  *int64 `json:"maxFiles"`
	}
	if !httpx.DecodeJSON(w, r, &in) {
		return
	}
	ctx := r.Context()
	user := auth.FromContext(ctx).User
	bad := func(err error) { s.fail(w, r, err) }

	title, err := cleanText(in.Title, "title", maxTitleRunes, false)
	if err == nil && title == "" {
		err = &invalid{"Give the request a title, so people know what to send."}
	}
	if err != nil {
		bad(err)
		return
	}
	expiresAt, err := s.lifetime(in.ExpiresIn)
	if err != nil {
		bad(err)
		return
	}
	maxBytes, maxFiles := int64(defaultMaxBytes), int64(defaultMaxFiles)
	if in.MaxBytes != nil {
		maxBytes = *in.MaxBytes
	}
	if in.MaxFiles != nil {
		maxFiles = *in.MaxFiles
	}
	if maxBytes < 1 || maxFiles < 1 || maxFiles > maxMaxFiles {
		bad(&invalid{fmt.Sprintf("The limits must be positive, with at most %d files.", maxMaxFiles)})
		return
	}
	pwHash, err := passwordHash(in.Password)
	if err != nil {
		bad(err)
		return
	}
	id := storage.NewID()
	_, err = s.db.W.ExecContext(ctx, `INSERT INTO transfers(id, user_id, kind, token_hash, title, password_hash, expires_at,
		max_bytes, max_files, inbox, created_at) VALUES (?, ?, 'receive', ?, ?, ?, ?, ?, ?, 1, ?)`,
		id, user.ID, auth.HashToken(s.token(id)), title, pwHash, expiresAt, maxBytes, maxFiles, s.now().Unix())
	if err != nil {
		bad(err)
		return
	}
	s.record(r, user.ID, "transfer_create", map[string]any{"transfer": id, "kind": "receive", "inbox": true,
		"password": pwHash != nil})
	s.respond(w, r, id, http.StatusCreated)
}

// respond writes one of my transfers as the response.
func (s *Service) respond(w http.ResponseWriter, r *http.Request, id string, status int) {
	t, err := s.mine(r.Context(), id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	tj, err := s.toJSON(r, &t)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	httpx.WriteJSON(w, status, tj)
}

// HandleRevoke is POST /api/transfers/{id}/revoke: the link stops working
// now. A send link's stored files are erased at once; the row stays in the
// list, marked revoked, until its expiry.
func (s *Service) HandleRevoke(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	t, err := s.mine(ctx, r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !t.RevokedAt.Valid {
		if _, err := s.db.W.ExecContext(ctx, "UPDATE transfers SET revoked_at = ? WHERE num = ?", s.now().Unix(), t.Num); err != nil {
			s.fail(w, r, err)
			return
		}
		// After the row is marked: no new download can start on these files.
		// What an inbox received is the owner's, not the link's: it stays.
		if t.Kind == "send" {
			if err := s.store.RemoveTransfer(t.ID); err != nil {
				s.log.Error("transfers: could not erase the files of a revoked link", "transfer", t.ID, "err", err)
			}
		}
		if err := s.dropUploads(ctx, t.Num); err != nil {
			s.log.Error("transfers: could not cancel the uploads of a revoked link", "transfer", t.ID, "err", err)
		}
		s.record(r, t.UserID, "transfer_revoke", map[string]any{"transfer": t.ID, "kind": t.Kind})
	}
	s.respond(w, r, t.ID, http.StatusOK)
}

// HandleExtend is POST /api/transfers/{id}/extend {expiresIn}: the link now
// expires that long from now (which may also shorten it).
func (s *Service) HandleExtend(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ExpiresIn int64 `json:"expiresIn"`
	}
	if !httpx.DecodeJSON(w, r, &in) {
		return
	}
	ctx := r.Context()
	t, err := s.mine(ctx, r.PathValue("id"))
	if err == nil && t.RevokedAt.Valid {
		err = errRevoked
	}
	var expiresAt int64
	if err == nil {
		expiresAt, err = s.lifetime(in.ExpiresIn)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if _, err := s.db.W.ExecContext(ctx, "UPDATE transfers SET expires_at = ? WHERE num = ? AND revoked_at IS NULL", expiresAt, t.Num); err != nil {
		s.fail(w, r, err)
		return
	}
	s.record(r, t.UserID, "transfer_extend", map[string]any{"transfer": t.ID, "expiresAt": expiresAt})
	s.respond(w, r, t.ID, http.StatusOK)
}

// cmp returns err if it is set, otherwise fallback.
func cmp(err, fallback error) error {
	if err != nil {
		return err
	}
	return fallback
}

// ── The owner's side of stored files ──────────────────────────────────────

// storedFile finds one stored file of one of my transfers: an inbox's
// received file, or a file a send link offers (while it still has them).
func (s *Service) storedFile(r *http.Request) (transfer, fileJSON, error) {
	ctx := r.Context()
	t, err := s.mine(ctx, r.PathValue("id"))
	if err != nil {
		return t, fileJSON{}, err
	}
	if !t.Inbox && t.Kind != "send" {
		return t, fileJSON{}, errNotFound // a classic receive link's files are in the cloud
	}
	var f fileJSON
	err = s.db.R.QueryRowContext(ctx, "SELECT id, name, size, uploader, created_at FROM transfer_files WHERE transfer_id = ? AND id = ?",
		t.ID, r.PathValue("fileId")).Scan(&f.ID, &f.Name, &f.Size, &f.Uploader, &f.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		err = storage.ErrNotFound
	}
	return t, f, err
}

// HandleOwnerFile is GET /api/transfers/{id}/files/{fileId}: download one
// file. Never counted as a download of the link.
func (s *Service) HandleOwnerFile(w http.ResponseWriter, r *http.Request) {
	t, f, err := s.storedFile(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	file, info, err := s.store.OpenTransferFile(t.ID, f.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	defer file.Close()
	_, base := names.Split(f.Name)
	files.SetUserContentHeaders(w, base, false)
	http.ServeContent(w, r, "", info.Mtime, file)
}

// HandleOwnerZip is GET /api/transfers/{id}/zip: every stored file as one
// archive, streamed without compression.
func (s *Service) HandleOwnerZip(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	t, err := s.mine(ctx, r.PathValue("id"))
	if err == nil && !t.Inbox && t.Kind != "send" {
		err = errNotFound
	}
	var list []fileJSON
	if err == nil {
		list, err = s.fileList(ctx, t.ID)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.writeZip(w, r, &t, list, false)
}

// HandleSaveToCloud is POST /api/transfers/{id}/save {vol, dir, files}:
// moves received files out of an inbox into a folder of the cloud (all of
// them when files is empty). A name already taken there gets " (1)", …;
// nothing is replaced. Each file is copied, recorded, and only then
// removed from the inbox, so a failure halfway loses nothing.
func (s *Service) HandleSaveToCloud(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Vol   string   `json:"vol"`
		Dir   string   `json:"dir"`
		Files []string `json:"files"`
	}
	if !httpx.DecodeJSON(w, r, &in) {
		return
	}
	ctx := r.Context()
	user := auth.FromContext(ctx).User
	t, err := s.mine(ctx, r.PathValue("id"))
	if err == nil && !t.Inbox {
		err = errNotFound
	}
	var vol *volumes.Volume
	if err == nil {
		vol, err = s.volumes.Resolve(ctx, in.Vol, true)
	}
	dir := ""
	if err == nil {
		dir, err = names.CleanPath(in.Dir)
	}
	var list []fileJSON
	if err == nil {
		list, err = s.fileList(ctx, t.ID)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if len(in.Files) > 0 {
		want := map[string]bool{}
		for _, id := range in.Files {
			want[id] = true
		}
		list = slices.DeleteFunc(list, func(f fileJSON) bool { return !want[f.ID] })
	}
	if len(list) == 0 {
		s.fail(w, r, errNoFiles)
		return
	}
	var total int64
	for _, f := range list {
		total += f.Size
	}
	if err := s.files.CheckQuota(ctx, vol, total); err != nil {
		s.fail(w, r, err)
		return
	}
	// The files move one by one; finish what was started even if the
	// browser goes away.
	ctx = context.WithoutCancel(ctx)
	saved := 0
	for _, f := range list {
		if err := s.saveOne(ctx, user, &t, vol, dir, f); err != nil {
			if saved > 0 {
				s.record(r, user.ID, "transfer_saved", map[string]any{"transfer": t.ID, "volume": vol.ID, "dir": dir, "files": saved})
			}
			s.fail(w, r, err)
			return
		}
		saved++
	}
	s.record(r, user.ID, "transfer_saved", map[string]any{"transfer": t.ID, "volume": vol.ID, "dir": dir, "files": saved})
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"saved": saved, "vol": vol.Param, "dir": dir})
}

// saveOne copies one inbox file into a fresh upload session, commits that
// into the cloud (removing the file's row in the same transaction), then
// erases the inbox copy.
func (s *Service) saveOne(ctx context.Context, user auth.User, t *transfer, vol *volumes.Volume, dir string, f fileJSON) error {
	src, info, err := s.store.OpenTransferFile(t.ID, f.ID)
	if err != nil {
		return err
	}
	defer src.Close()
	up, err := s.uploads.Create(ctx, "user", user.ID, info.Size)
	if err != nil {
		return err
	}
	if _, err := s.uploads.Append(ctx, up, 0, src); err != nil {
		s.uploads.Remove(ctx, up.ID)
		return err
	}
	up.Received = up.Size
	p, err := names.CleanPath(names.Join(dir, f.Name))
	if err != nil {
		s.uploads.Remove(ctx, up.ID)
		return err
	}
	_, err = s.files.Commit(ctx, vol, up, p, files.CommitOptions{OnCollision: files.Rename, Mtime: info.Mtime,
		Extra: func(tx *sql.Tx, _ index.Entry) error {
			_, err := tx.ExecContext(ctx, "DELETE FROM transfer_files WHERE transfer_id = ? AND id = ?", t.ID, f.ID)
			return err
		}})
	if err != nil {
		s.uploads.Remove(ctx, up.ID)
		return err
	}
	if err := s.store.RemoveTransferFile(t.ID, f.ID); err != nil {
		s.log.Error("transfers: could not erase a saved inbox file", "transfer", t.ID, "file", f.ID, "err", err)
	}
	return nil
}

// HandleDeleteFile is DELETE /api/transfers/{id}/files/{fileId}: erase one
// received file from an inbox.
func (s *Service) HandleDeleteFile(w http.ResponseWriter, r *http.Request) {
	t, f, err := s.storedFile(r)
	if err == nil && !t.Inbox {
		err = errNotFound
	}
	if err == nil {
		_, err = s.db.W.ExecContext(r.Context(), "DELETE FROM transfer_files WHERE transfer_id = ? AND id = ?", t.ID, f.ID)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.store.RemoveTransferFile(t.ID, f.ID); err != nil {
		s.log.Error("transfers: could not erase an inbox file", "transfer", t.ID, "file", f.ID, "err", err)
	}
	s.record(r, t.UserID, "transfer_file_delete", map[string]any{"transfer": t.ID, "file": f.Name})
	w.WriteHeader(http.StatusNoContent)
}

// HandleDelete is DELETE /api/transfers/{id}: the link stops working and
// goes from the list, with every file it holds.
func (s *Service) HandleDelete(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	t, err := s.mine(ctx, r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx = context.WithoutCancel(ctx)
	if err := s.dropUploads(ctx, t.Num); err != nil {
		s.fail(w, r, err)
		return
	}
	// Row first, as in PurgeExpired: a crash in between leaves only a
	// directory, which the expiry job sweeps.
	if _, err := s.db.W.ExecContext(ctx, "DELETE FROM transfers WHERE num = ?", t.Num); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.store.RemoveTransfer(t.ID); err != nil {
		s.log.Error("transfers: could not erase the files of a deleted transfer", "transfer", t.ID, "err", err)
	}
	s.record(r, t.UserID, "transfer_delete", map[string]any{"transfer": t.ID, "kind": t.Kind})
	w.WriteHeader(http.StatusNoContent)
}
