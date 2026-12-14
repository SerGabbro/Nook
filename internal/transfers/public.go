package transfers

import (
	"archive/zip"
	"context"
	"crypto/hmac"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"

	"nook/internal/auth"
	"nook/internal/files"
	"nook/internal/httpx"
	"nook/internal/index"
	"nook/internal/names"
	"nook/internal/storage"
	"nook/internal/volumes"
)

// tokenLen is the length of a link token: 32 bytes in unpadded base64url.
const tokenLen = 43

// link finds the working link of the given kind for the token in the URL.
// Unknown, expired, revoked, used up, of the other kind, or owned by a
// disabled account: all the same errGone.
func (s *Service) link(r *http.Request, kind string) (*transfer, error) {
	token := r.PathValue("token")
	if len(token) != tokenLen {
		return nil, errGone
	}
	t, err := scan(s.db.R.QueryRowContext(r.Context(), "SELECT "+columns+` FROM transfers
		WHERE token_hash = ? AND kind = ? AND (SELECT disabled FROM users WHERE id = transfers.user_id) = 0`,
		auth.HashToken(token), kind))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errGone
	}
	if err != nil {
		return nil, err
	}
	if t.status(s.now()) != "active" {
		return nil, errGone
	}
	return &t, nil
}

// unlockedLink is link plus the password check: a protected link answers
// errLocked until the visitor has the cookie that HandleUnlock hands out.
func (s *Service) unlockedLink(r *http.Request, kind string) (*transfer, error) {
	t, err := s.link(r, kind)
	if err != nil {
		return nil, err
	}
	if t.PasswordHash.Valid && !s.hasUnlockCookie(r, t) {
		return nil, errLocked
	}
	return t, nil
}

func cookieName(t *transfer) string { return "nook_t_" + t.ID[:8] }

// unlockMAC binds the cookie to one transfer, one expiry and the current
// password: it opens nothing else, and changing any of them voids it.
func (s *Service) unlockMAC(t *transfer, expires string) string {
	return s.mac("unlock", t.ID, expires, t.PasswordHash.String)
}

func (s *Service) hasUnlockCookie(r *http.Request, t *transfer) bool {
	return s.hasSignedCookie(r, cookieName(t), func(expires string) string { return s.unlockMAC(t, expires) })
}

// hasSignedCookie reports whether r carries the cookie name with a value
// "expiry.MAC" that has not expired and whose MAC is the one macFor gives.
func (s *Service) hasSignedCookie(r *http.Request, name string, macFor func(expires string) string) bool {
	c, err := r.Cookie(name)
	if err != nil {
		return false
	}
	expires, mac, ok := strings.Cut(c.Value, ".")
	if !ok {
		return false
	}
	if until, err := strconv.ParseInt(expires, 10, 64); err != nil || until <= s.now().Unix() {
		return false
	}
	return hmac.Equal([]byte(mac), []byte(macFor(expires)))
}

// HandleUnlock is POST /api/public/{t|r}/{token}/unlock {password}.
func (s *Service) HandleUnlock(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		t, err := s.link(r, kind)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		var in struct {
			Password string `json:"password"`
		}
		if !httpx.DecodeJSON(w, r, &in) {
			return
		}
		if !t.PasswordHash.Valid {
			w.WriteHeader(http.StatusNoContent) // nothing to unlock
			return
		}
		key := t.ID + "|" + s.proxies.ClientIP(r)
		if wait := s.unlockFails.RetryAfter(key); wait > 0 {
			httpx.TooMany(w, wait)
			return
		}
		if !s.unlockPerLink.Allow(t.ID) {
			httpx.TooMany(w, 0)
			return
		}
		if ok, _ := auth.VerifyPassword(in.Password, t.PasswordHash.String); !ok {
			s.unlockFails.Fail(key)
			httpx.Error(w, http.StatusForbidden, "wrong_password", "That password is not right.")
			return
		}
		s.unlockFails.Reset(key)
		expires := strconv.FormatInt(s.now().Add(unlockCookieTTL).Unix(), 10)
		http.SetCookie(w, &http.Cookie{
			Name: cookieName(t), Value: expires + "." + s.unlockMAC(t, expires),
			Path: "/", MaxAge: int(unlockCookieTTL.Seconds()),
			HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: s.proxies.IsHTTPS(r),
		})
		w.WriteHeader(http.StatusNoContent)
	}
}

// ── Send links ─────────────────────────────────────────────────────────────

// HandleSendInfo is GET /api/public/t/{token}: what the download page shows.
func (s *Service) HandleSendInfo(w http.ResponseWriter, r *http.Request) {
	t, err := s.unlockedLink(r, "send")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	list, err := s.fileList(r.Context(), t.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var total int64
	for i := range list {
		total += list[i].Size
		list[i].CreatedAt = 0 // not the visitor's business
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"title": t.Title, "message": t.Message, "expiresAt": t.ExpiresAt, "files": list, "size": total,
	})
}

// countDownload takes one download from the link's allowance. It is one
// statement, so two visitors cannot both take the last one.
func (s *Service) countDownload(ctx context.Context, t *transfer) error {
	res, err := s.db.W.ExecContext(ctx, `UPDATE transfers SET download_count = download_count + 1
		WHERE num = ? AND revoked_at IS NULL AND (max_downloads IS NULL OR download_count < max_downloads)`, t.Num)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errGone
	}
	return nil
}

// resumeCookieName is per file: a counted download lets its own browser
// resume that file, and only that one.
func resumeCookieName(fileID string) string { return "nook_d_" + fileID }

// resumeMAC binds the resume cookie to one file of one transfer and one expiry.
func (s *Service) resumeMAC(t *transfer, fileID, expires string) string {
	return s.mac("resume", t.ID, fileID, expires)
}

// isFree reports whether r is served without taking a download from the
// link's allowance: a HEAD, or a Range that continues a download this
// browser already had counted (it holds the resume cookie). Any other
// request counts, partial or not, so a Range that skips the first byte is
// not a way around the limit.
func (s *Service) isFree(r *http.Request, t *transfer, fileID string) bool {
	if r.Method == http.MethodHead {
		return true
	}
	rng := r.Header.Get("Range")
	if rng == "" || strings.HasPrefix(rng, "bytes=0-") {
		return false
	}
	return s.hasSignedCookie(r, resumeCookieName(fileID), func(expires string) string { return s.resumeMAC(t, fileID, expires) })
}

// setResumeCookie lets the browser that just had a download counted resume it.
func (s *Service) setResumeCookie(w http.ResponseWriter, r *http.Request, t *transfer, fileID string) {
	expires := strconv.FormatInt(s.now().Add(resumeCookieTTL).Unix(), 10)
	http.SetCookie(w, &http.Cookie{
		Name: resumeCookieName(fileID), Value: expires + "." + s.resumeMAC(t, fileID, expires),
		Path: r.URL.EscapedPath(), MaxAge: int(resumeCookieTTL.Seconds()),
		HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: s.proxies.IsHTTPS(r),
	})
}

// HandleSendFile is GET /api/public/t/{token}/files/{fileId}: one file,
// always as a download. Each one counts toward the download limit.
func (s *Service) HandleSendFile(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	t, err := s.unlockedLink(r, "send")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	fileID := r.PathValue("fileId")
	var name string
	err = s.db.R.QueryRowContext(ctx, "SELECT name FROM transfer_files WHERE transfer_id = ? AND id = ?", t.ID, fileID).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		err = errGone
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	f, info, err := s.store.OpenTransferFile(t.ID, fileID)
	if err != nil {
		s.fail(w, r, cmpGone(err))
		return
	}
	defer f.Close()
	if !s.isFree(r, t, fileID) {
		if err := s.countDownload(ctx, t); err != nil {
			s.fail(w, r, err)
			return
		}
		s.record(r, t.UserID, "transfer_download", map[string]any{"transfer": t.ID, "file": name})
		s.setResumeCookie(w, r, t, fileID)
	}
	_, base := names.Split(name)
	files.SetUserContentHeaders(w, base, false)
	http.ServeContent(w, r, "", info.Mtime, f)
}

// HandleSendZip is GET /api/public/t/{token}/zip: everything as one
// archive, streamed without compression. It counts as one download.
func (s *Service) HandleSendZip(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	t, err := s.unlockedLink(r, "send")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	list, err := s.fileList(ctx, t.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.writeZip(w, r, t, list, true)
}

// writeZip streams the stored files of t as one archive. count: it is a
// visitor's download, taken from the link's allowance.
func (s *Service) writeZip(w http.ResponseWriter, r *http.Request, t *transfer, list []fileJSON, count bool) {
	ctx := r.Context()
	// Open everything before the first byte: after that an error can no
	// longer become an error response.
	opened := make([]*os.File, 0, len(list))
	defer func() {
		for _, f := range opened {
			f.Close()
		}
	}()
	infos := make([]storage.Info, 0, len(list))
	for _, fj := range list {
		f, info, err := s.store.OpenTransferFile(t.ID, fj.ID)
		if err != nil {
			s.fail(w, r, cmpGone(err))
			return
		}
		opened = append(opened, f)
		infos = append(infos, info)
	}
	name := "files.zip"
	if t.Title != "" {
		name = names.SanitizeName(t.Title) + ".zip"
	}
	files.SetUserContentHeaders(w, name, false)
	w.Header().Set("Content-Type", "application/zip")
	if r.Method == http.MethodHead {
		return
	}
	if count {
		if err := s.countDownload(ctx, t); err != nil {
			s.fail(w, r, err)
			return
		}
		s.record(r, t.UserID, "transfer_download", map[string]any{"transfer": t.ID, "file": "*"})
	}

	zw := zip.NewWriter(w)
	for i, fj := range list {
		out, err := zw.CreateHeader(&zip.FileHeader{Name: fj.Name, Method: zip.Store, Modified: infos[i].Mtime})
		if err == nil {
			_, err = io.Copy(out, opened[i])
		}
		if err != nil {
			// A cut-off download is visibly broken; a tidy end would look complete.
			panic(http.ErrAbortHandler)
		}
	}
	if err := zw.Close(); err != nil {
		panic(http.ErrAbortHandler)
	}
}

// cmpGone hides a missing file behind the generic answer.
func cmpGone(err error) error {
	if errors.Is(err, storage.ErrNotFound) {
		return errGone
	}
	return err
}

// ── Receive links ──────────────────────────────────────────────────────────

// target resolves where a receive link's uploads land, with the rights its
// owner has now. If the owner can no longer write there (removed from the
// space, space deleted), the link is simply gone.
//
// An inbox link has no target: (nil, nil).
func (s *Service) target(ctx context.Context, t *transfer) (*volumes.Volume, error) {
	if t.Inbox {
		return nil, nil
	}
	if !t.TargetVolume.Valid {
		return nil, errGone
	}
	owner, err := auth.UserByID(ctx, s.db, t.UserID)
	if errors.Is(err, auth.ErrNoSuchUser) {
		return nil, errGone
	}
	if err != nil {
		return nil, err
	}
	vol, err := s.volumes.ResolveFor(ctx, owner, volumes.ParamFor(owner, t.TargetVolume.Int64), true)
	if errors.Is(err, volumes.ErrNotFound) || errors.Is(err, volumes.ErrReadOnly) {
		return nil, errGone
	}
	return vol, err
}

// receiveLink is what every receive handler starts with.
func (s *Service) receiveLink(r *http.Request) (*transfer, *volumes.Volume, error) {
	t, err := s.unlockedLink(r, "receive")
	if err != nil {
		return nil, nil, err
	}
	vol, err := s.target(r.Context(), t)
	return t, vol, err
}

// room returns how many more files and bytes the link accepts, counting the
// uploads still in progress.
func (s *Service) room(ctx context.Context, q index.Querier, t *transfer) (files, bytes int64, err error) {
	var received, receivedBytes, open, openBytes int64
	err = q.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM transfer_files WHERE transfer_id = ?1),
		(SELECT received_bytes FROM transfers WHERE num = ?2),
		(SELECT count(*) FROM uploads WHERE owner_kind = 'receive' AND owner_id = ?2 AND expires_at > ?3),
		(SELECT COALESCE(SUM(size), 0) FROM uploads WHERE owner_kind = 'receive' AND owner_id = ?2 AND expires_at > ?3)`,
		t.ID, t.Num, s.now().Unix()).Scan(&received, &receivedBytes, &open, &openBytes)
	return t.MaxFiles.Int64 - received - open, t.MaxBytes.Int64 - receivedBytes - openBytes, err
}

// HandleReceiveInfo is GET /api/public/r/{token}: what the upload page
// shows. Nothing about what others have sent.
func (s *Service) HandleReceiveInfo(w http.ResponseWriter, r *http.Request) {
	t, _, err := s.receiveLink(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	filesLeft, bytesLeft, err := s.room(r.Context(), s.db.R, t)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"title": t.Title, "expiresAt": t.ExpiresAt,
		"filesLeft": max(filesLeft, 0), "bytesLeft": max(bytesLeft, 0), "maxFileBytes": s.uploads.MaxSize(),
	})
}

// HandleReceiveCreateUpload is POST /api/public/r/{token}/uploads {size}:
// the same resumable protocol as the Cloud, owned by the link.
func (s *Service) HandleReceiveCreateUpload(w http.ResponseWriter, r *http.Request) {
	if !s.receivePerAddr.Allow(s.proxies.ClientIP(r)) {
		httpx.TooMany(w, 0)
		return
	}
	t, vol, err := s.receiveLink(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var in struct {
		Size int64 `json:"size"`
	}
	if !httpx.DecodeJSON(w, r, &in) {
		return
	}
	ctx := r.Context()
	if in.Size < 0 {
		s.fail(w, r, errBadRequest)
		return
	}
	// Serialized with the other checks of this kind, so the room is not
	// promised twice.
	s.finish.Lock()
	defer s.finish.Unlock()
	filesLeft, bytesLeft, err := s.room(ctx, s.db.R, t)
	if err == nil && (filesLeft < 1 || in.Size > bytesLeft) {
		err = errFull
	}
	if err == nil && vol != nil {
		err = s.files.CheckQuota(ctx, vol, in.Size)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	up, err := s.uploads.Create(ctx, "receive", t.Num, in.Size)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"id": up.ID, "chunkSize": storage.ChunkBytes, "offset": 0})
}

// receiveUpload finds an upload session that belongs to this very link.
func (s *Service) receiveUpload(r *http.Request) (*transfer, *volumes.Volume, storage.Upload, error) {
	t, vol, err := s.receiveLink(r)
	if err != nil {
		return nil, nil, storage.Upload{}, err
	}
	up, err := s.uploads.Get(r.Context(), r.PathValue("id"), "receive", t.Num)
	return t, vol, up, err
}

// HandleReceiveChunk is PUT /api/public/r/{token}/uploads/{id}.
func (s *Service) HandleReceiveChunk(w http.ResponseWriter, r *http.Request) {
	_, _, up, err := s.receiveUpload(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.files.AppendChunk(w, r, up); err != nil {
		s.fail(w, r, err)
	}
}

// HandleReceiveUploadStatus is HEAD /api/public/r/{token}/uploads/{id}.
func (s *Service) HandleReceiveUploadStatus(w http.ResponseWriter, r *http.Request) {
	_, _, up, err := s.receiveUpload(r)
	if err != nil {
		w.WriteHeader(http.StatusNotFound) // HEAD has no body; the status says it all
		return
	}
	files.WriteUploadStatus(w, up)
}

// HandleReceiveCancelUpload is DELETE /api/public/r/{token}/uploads/{id}.
func (s *Service) HandleReceiveCancelUpload(w http.ResponseWriter, r *http.Request) {
	_, _, up, err := s.receiveUpload(r)
	if err == nil {
		err = s.uploads.Remove(r.Context(), up.ID)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// landingPath turns the name a stranger gave their file into a path inside
// the target folder. Nothing is refused: what cannot be used becomes "_".
// Folders are kept ("Trip/day1.jpg"), but "." and ".." segments are dropped.
func landingPath(dir, name string) (string, error) {
	var parts []string
	for _, seg := range strings.FieldsFunc(name, func(r rune) bool { return r == '/' || r == '\\' }) {
		if seg = strings.TrimSpace(seg); seg != "" && seg != "." && seg != ".." {
			parts = append(parts, names.SanitizeName(seg))
		}
	}
	if len(parts) == 0 {
		parts = []string{"file"}
	}
	if len(parts) > 8 {
		parts = parts[len(parts)-8:]
	}
	return names.CleanPath(names.Join(dir, strings.Join(parts, "/")))
}

// uploaderName cleans the optional "your name": one short line, or nothing.
func uploaderName(name string) string {
	name = strings.Join(strings.Fields(strings.ToValidUTF8(name, "")), " ")
	name = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			return -1
		}
		return r
	}, name)
	if runes := []rune(name); len(runes) > maxUploaderRunes {
		name = string(runes[:maxUploaderRunes])
	}
	return name
}

// HandleReceiveFinish is POST /api/public/r/{token}/files {uploadId, name, uploader}:
// the finished upload lands in the target folder. A name already taken gets
// " (1)", " (2)", …; nothing of the owner's is ever replaced.
func (s *Service) HandleReceiveFinish(w http.ResponseWriter, r *http.Request) {
	var in struct {
		UploadID string `json:"uploadId"`
		Name     string `json:"name"`
		Uploader string `json:"uploader"`
	}
	if !httpx.DecodeJSON(w, r, &in) {
		return
	}
	t, vol, err := s.receiveLink(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	up, err := s.uploads.Get(ctx, in.UploadID, "receive", t.Num)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	p, err := landingPath(t.TargetDir.String, in.Name)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	uploader := uploaderName(in.Uploader)

	// The limits were checked when the upload started, with this upload
	// counted in; they can only have been exceeded if the link was changed
	// under it. Check the stored totals once more, then land the file.
	s.finish.Lock()
	defer s.finish.Unlock()
	var received, receivedBytes int64
	err = s.db.R.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM transfer_files WHERE transfer_id = ?1),
		(SELECT received_bytes FROM transfers WHERE num = ?2)`, t.ID, t.Num).Scan(&received, &receivedBytes)
	if err == nil && (received >= t.MaxFiles.Int64 || receivedBytes+up.Size > t.MaxBytes.Int64) {
		err = errFull
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	now := s.now().Unix()
	if vol == nil {
		if err := s.receiveIntoInbox(ctx, t, up, p, uploader); err != nil {
			s.fail(w, r, err)
			return
		}
		s.record(r, t.UserID, "transfer_received", map[string]any{"transfer": t.ID, "path": p, "bytes": up.Size, "uploader": uploader})
		w.WriteHeader(http.StatusNoContent)
		return
	}
	file, err := s.files.Commit(ctx, vol, up, p, files.CommitOptions{OnCollision: files.Rename, Extra: func(tx *sql.Tx, e index.Entry) error {
		if _, err := tx.ExecContext(ctx, "UPDATE transfers SET received_bytes = received_bytes + ? WHERE num = ?", e.Size, t.Num); err != nil {
			return err
		}
		name := strings.TrimPrefix(e.Path, t.TargetDir.String+"/")
		_, err := tx.ExecContext(ctx, "INSERT INTO transfer_files(id, transfer_id, name, size, sha256, uploader, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)",
			storage.NewID(), t.ID, name, e.Size, e.Sha256, uploader, now)
		return err
	}})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.record(r, t.UserID, "transfer_received", map[string]any{"transfer": t.ID, "path": file.Path, "bytes": file.Size, "uploader": uploader})
	// No name in the answer: how a collision was resolved would tell the
	// sender what is already in the folder.
	w.WriteHeader(http.StatusNoContent)
}

// HandleReceiveNote is POST /api/public/r/{token}/note {uploader, note}:
// a few words for the owner, shown with the link.
func (s *Service) HandleReceiveNote(w http.ResponseWriter, r *http.Request) {
	if !s.receivePerAddr.Allow(s.proxies.ClientIP(r)) {
		httpx.TooMany(w, 0)
		return
	}
	var in struct {
		Uploader string `json:"uploader"`
		Note     string `json:"note"`
	}
	if !httpx.DecodeJSON(w, r, &in) {
		return
	}
	t, _, err := s.receiveLink(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	note, err := cleanText(in.Note, "note", maxMessageRunes, true)
	if err == nil && note == "" {
		err = errBadRequest
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	var n int
	if err := s.db.R.QueryRowContext(ctx, "SELECT count(*) FROM transfer_notes WHERE transfer_id = ?", t.ID).Scan(&n); err != nil {
		s.fail(w, r, err)
		return
	}
	if n >= maxNotesPerLink {
		s.fail(w, r, errFull)
		return
	}
	if _, err := s.db.W.ExecContext(ctx, "INSERT INTO transfer_notes(transfer_id, uploader, note, created_at) VALUES (?, ?, ?, ?)",
		t.ID, uploaderName(in.Uploader), note, s.now().Unix()); err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// receiveIntoInbox keeps a finished upload in the link's own directory.
// name is a relative path; one already used in this inbox (ignoring case)
// gets " (1)", " (2)", … so the list and the zip show every file once.
// The caller holds s.finish, which also serializes the name choice.
func (s *Service) receiveIntoInbox(ctx context.Context, t *transfer, up storage.Upload, name, uploader string) error {
	taken := map[string]bool{}
	rows, err := s.db.R.QueryContext(ctx, "SELECT name FROM transfer_files WHERE transfer_id = ?", t.ID)
	if err != nil {
		return err
	}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			rows.Close()
			return err
		}
		taken[names.Fold(n)] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	name = freeName(name, taken)

	sha, err := s.uploads.Finish(ctx, up)
	if err != nil {
		return err
	}
	fileID := storage.NewID()
	if err := s.store.PlaceTransferUpload(up.ID, t.ID, fileID); err != nil {
		return err
	}
	ctx = context.WithoutCancel(ctx) // the file is in place: record it even if the sender left
	err = s.db.InTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE transfers SET received_bytes = received_bytes + ? WHERE num = ?", up.Size, t.Num); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO transfer_files(id, transfer_id, name, size, sha256, uploader, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)",
			fileID, t.ID, name, up.Size, sha, uploader, s.now().Unix()); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "DELETE FROM uploads WHERE id = ?", up.ID)
		return err
	})
	if err != nil {
		s.store.RemoveTransferFile(t.ID, fileID)
		return err
	}
	s.uploads.Forget(up.ID)
	return nil
}
