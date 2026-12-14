package agent

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"nook/internal/names"
)

// Safety brake: a cycle that would delete more than half of a
// folder's files from the server, and more than brakeMinFiles of them, is
// not carried out. An unmounted drive looks exactly like that.
const brakeMinFiles = 20

// tmpDir holds downloads until they are complete and verified. It is inside
// the device root, so moving a finished file into place is a rename.
const tmpDir = ".nook/tmp"

// errStop ends the cycle of one folder without it being a failure: the
// server paused or removed the mapping while we were at it.
var errStop = errors.New("folder stopped by the server")

// folderSync is one sync cycle of one folder.
type folderSync struct {
	a   *Agent
	cf  ConfigFolder
	dir *os.Root // the synced folder on this device

	base   map[string]item // what both sides had when they last agreed
	remote map[string]item // the server, as of the cursor
	local  *scanResult     // the disk, now
	ig     *ignore

	again    bool     // something moved under us: run another pass
	pending  int      // things that still need doing after this cycle
	problems []string // what went wrong, in words for the Sync page
	skipped  []string // names that cannot be synced
}

func (f *folderSync) problem(format string, args ...any) {
	f.pending++
	f.problems = append(f.problems, fmt.Sprintf(format, args...))
}

func (f *folderSync) setBase(ctx context.Context, p string, it item) error {
	f.base[p] = it
	return putItem(ctx, f.a.st.db, "base", f.cf.ID, p, it)
}

func (f *folderSync) dropBase(ctx context.Context, p string) error {
	delete(f.base, p)
	return dropItem(ctx, f.a.st.db, "base", f.cf.ID, p)
}

func (f *folderSync) setRemote(ctx context.Context, p string, it item) error {
	f.remote[p] = it
	return putItem(ctx, f.a.st.db, "remote", f.cf.ID, p, it)
}

func (f *folderSync) dropRemote(ctx context.Context, p string) error {
	delete(f.remote, p)
	return dropItem(ctx, f.a.st.db, "remote", f.cf.ID, p)
}

// validLocalDir checks the folder name the server sent. It must be one
// plain name: anything else ("../x", "a/b", "C:") is refused here, before
// it is used for anything, whatever the server intended.
func validLocalDir(name string) error {
	clean, err := names.ValidateName(name)
	if err != nil || clean != name || names.Fold(name) == ".nook" {
		return errors.New("the server sent a folder name this device will not use")
	}
	return nil
}

// syncFolder runs one cycle. The error is for what stops the whole agent
// (no connection, disconnected device, shutdown); what concerns only this
// folder ends up in the status.
func (a *Agent) syncFolder(ctx context.Context, cf ConfigFolder) (st FolderStatus, again bool, err error) {
	st = FolderStatus{ID: cf.ID, State: "idle"}
	fail := func(msg string) (FolderStatus, bool, error) {
		st.State, st.LastError = "error", msg
		return st, false, nil
	}
	if err := validLocalDir(cf.LocalDir); err != nil {
		return fail(err.Error())
	}
	fstate, err := a.st.folder(ctx, cf.ID, cf.LocalDir)
	if err != nil {
		return st, false, err
	}
	st.LastSeq = fstate.Cursor
	f := &folderSync{a: a, cf: cf}
	if f.base, err = a.st.load(ctx, "base", cf.ID); err != nil {
		return st, false, err
	}

	f.dir, err = a.root.OpenRoot(cf.LocalDir)
	if errors.Is(err, fs.ErrNotExist) {
		if len(f.base) > 0 && cf.BrakeAck <= fstate.BrakeAck {
			// The whole folder is gone. Deleted on purpose, or a drive that
			// is not mounted? Not for the daemon to guess.
			if err := a.client.Brake(ctx, cf.ID, len(f.base), len(f.base)); err != nil {
				return f.folderError(st, err)
			}
			st.State, st.LastError = "paused", "The folder is missing on this device."
			return st, false, nil
		}
		if err = a.root.Mkdir(cf.LocalDir, 0o777); err == nil || errors.Is(err, fs.ErrExist) {
			f.dir, err = a.root.OpenRoot(cf.LocalDir)
		}
	}
	if err != nil {
		return fail("The folder cannot be opened on this device: " + cleanErr(err))
	}
	defer f.dir.Close()

	// The server's side: everything that changed since the cursor.
	cursor, resynced, hostile := fstate.Cursor, false, 0
	for {
		entries, latest, more, err := a.client.Changes(ctx, cf.ID, cursor)
		if isCode(err, "resync") && !resynced {
			// Away for longer than the server remembers deletions: start the
			// comparison over. The base is kept, so files deleted on the
			// server meanwhile are still recognised as such.
			if err := a.st.resetRemote(ctx, cf.ID); err != nil {
				return st, false, err
			}
			cursor, resynced = 0, true
			continue
		}
		if err != nil {
			return f.folderError(st, err)
		}
		next := latest
		if more && len(entries) > 0 {
			next = entries[len(entries)-1].Seq
		}
		// The server names files; this device decides whether to believe
		// it. A path that is not a plain relative path ("../x", "/etc/x",
		// "a//b") is dropped here and never reaches the disk.
		valid := entries[:0]
		for _, e := range entries {
			if clean, err := names.CleanPath(e.Path); err != nil || clean != e.Path || clean == "" {
				hostile++
				continue
			}
			valid = append(valid, e)
		}
		entries = valid
		if err := a.st.applyChanges(ctx, cf.ID, entries, next); err != nil {
			return st, false, err
		}
		cursor = next
		if !more {
			break
		}
	}
	st.LastSeq = cursor
	if f.remote, err = a.st.load(ctx, "remote", cf.ID); err != nil {
		return st, false, err
	}

	// This device's side.
	f.ig = loadIgnore(f.dir)
	if f.local, err = scan(ctx, f.dir, f.ig, f.base); err != nil {
		if ctx.Err() != nil {
			return st, false, ctx.Err()
		}
		return fail("The folder cannot be read on this device: " + cleanErr(err))
	}
	f.skipped = append(f.skipped, f.local.skipped...)
	if hostile > 0 {
		f.problem("The server sent %d file names this device will not use.", hostile)
	}

	plan := f.plan(ctx)
	if err := ctx.Err(); err != nil {
		return st, false, err
	}

	// New ignore rules from the server come first, alone: what they exclude
	// must not be fetched in the same breath. The next pass plans with them.
	for _, p := range plan.downloads {
		if p == ignoreFile {
			err := f.outcome(p, f.download(ctx, p))
			if errors.Is(err, errStop) {
				st.State = "paused"
				return st, false, nil
			}
			if err != nil {
				return f.folderError(st, err)
			}
			return st, true, nil
		}
	}

	// Safety brake.
	files, deletes := 0, 0
	for _, b := range f.base {
		if !b.IsDir {
			files++
		}
	}
	for _, p := range plan.delRemote {
		if !f.base[p].IsDir {
			deletes++
		}
	}
	if deletes > brakeMinFiles && deletes*2 > files && cf.BrakeAck <= fstate.BrakeAck {
		if err := a.client.Brake(ctx, cf.ID, deletes, files); err != nil {
			return f.folderError(st, err)
		}
		st.State = "paused"
		st.LastError = fmt.Sprintf("%d of %d files are gone from this device. Nothing was deleted on the server.", deletes, files)
		return st, false, nil
	}

	if n := plan.size(); n > 0 {
		a.reportProgress(ctx, cf.ID, n, cursor)
	}
	if err := f.execute(ctx, plan); err != nil {
		if errors.Is(err, errStop) {
			st.State = "paused"
			return st, false, nil
		}
		return f.folderError(st, err)
	}
	if cf.BrakeAck > fstate.BrakeAck {
		// The owner's "go ahead" has been used; the next mass deletion asks again.
		if _, err := a.st.db.ExecContext(ctx, "UPDATE folders SET brake_ack = ? WHERE id = ?", cf.BrakeAck, cf.ID); err != nil {
			return st, false, err
		}
	}

	st.Pending = f.pending
	sort.Strings(f.skipped)
	if len(f.skipped) > 20 {
		f.skipped = f.skipped[:20]
	}
	st.Skipped = f.skipped
	if len(f.problems) > 0 {
		st.State, st.LastError = "error", f.problems[0]
		if len(f.problems) > 1 {
			st.LastError += fmt.Sprintf(" (and %d more)", len(f.problems)-1)
		}
	}
	return st, f.again, nil
}

// folderError sorts an error of a server call: answers that concern this
// folder become its status, everything else stops the agent's cycle.
func (f *folderSync) folderError(st FolderStatus, err error) (FolderStatus, bool, error) {
	var api *APIError
	if !errors.As(err, &api) {
		return st, false, err // no connection, shutdown, disconnected device
	}
	switch api.Code {
	case "paused", "no_folder", "access_removed":
		// The configuration changed under us; the next config says how.
		st.State = "paused"
		return st, false, nil
	}
	st.State, st.LastError = "error", api.Message
	return st, false, nil
}

// cleanErr is an error without the temp-file noise, for the Sync page.
func cleanErr(err error) string {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err.Error()
	}
	return err.Error()
}

// plan is what one cycle intends to do.
type plan struct {
	mkdirLocal, mkdirRemote []string
	downloads, uploads      []string
	conflicts               []string
	delLocal, delRemote     []string
}

func (p *plan) size() int {
	return len(p.mkdirLocal) + len(p.mkdirRemote) + len(p.downloads) + len(p.uploads) + len(p.conflicts) + len(p.delLocal) + len(p.delRemote)
}

// under reports whether p, or a folder above it, is in set.
func under(set map[string]bool, p string) bool {
	for {
		if set[p] {
			return true
		}
		i := strings.LastIndexByte(p, '/')
		if i < 0 {
			return false
		}
		p = p[:i]
	}
}

// clash finds a name on the other side that differs from p, or from a
// folder above it, only in letter case. Windows and macOS would treat the
// two as one file, so they cannot both be synced.
func clash(folded map[string]string, p string) (string, bool) {
	for q := p; ; {
		if other, ok := folded[names.Fold(q)]; ok && other != q {
			return other, true
		}
		i := strings.LastIndexByte(q, '/')
		if i < 0 {
			return "", false
		}
		q = q[:i]
	}
}

// plan compares base, local and remote, path by path:
//
//	local      remote      →
//	unchanged  unchanged   nothing
//	changed    unchanged   upload (or delete on the server)
//	unchanged  changed     download (or delete here)
//	changed    changed     same content: nothing; else keep both (conflict)
//	changed    deleted     upload again: a change beats a deletion
//	deleted    changed     download: a change beats a deletion
//
// What can be settled without moving a file (both sides already agree) is
// recorded right here.
func (f *folderSync) plan(ctx context.Context) *plan {
	pl := &plan{}
	L, R, B := f.local.files, f.remote, f.base

	foldL, foldR := map[string]string{}, map[string]string{}
	for p := range L {
		foldL[names.Fold(p)] = p
	}
	for p := range R {
		foldR[names.Fold(p)] = p
	}
	seen := map[string]bool{}
	var paths []string
	for _, m := range []map[string]item{L, R, B} {
		for p := range m {
			if !seen[p] {
				seen[p] = true
				paths = append(paths, p)
			}
		}
	}
	sort.Strings(paths)

	clashed := map[string]bool{}
	toRemote := func(p string) bool { // may p be created on the server?
		if other, ok := clash(foldR, p); ok {
			if !clashed[p] {
				clashed[p] = true
				f.skipped = append(f.skipped, fmt.Sprintf("%s (the server has %s)", p, other))
			}
			return false
		}
		return true
	}
	toLocal := func(p string) bool { // may p be created on this device?
		if other, ok := clash(foldL, p); ok {
			if !clashed[p] {
				clashed[p] = true
				f.skipped = append(f.skipped, fmt.Sprintf("%s (this device has %s)", p, other))
			}
			return false
		}
		return true
	}

	for _, p := range paths {
		l, lok := L[p]
		r, rok := R[p]
		b, bok := B[p]
		// Ignored on one side means ignored on all: otherwise a file the
		// scan does not see would look deleted.
		if f.ig.match(p, (lok && l.IsDir) || (rok && r.IsDir) || (bok && b.IsDir)) {
			continue
		}
		if under(f.local.busy, p) {
			f.pending++ // could not be read this time: try again next cycle
			continue
		}
		localChanged, remoteChanged := !same(l, lok, b, bok), !same(r, rok, b, bok)
		if !localChanged && !remoteChanged {
			if lok && !l.IsDir && l.Mtime != b.Mtime {
				f.setBase(ctx, p, l) // touched, same content: remember the new time
			}
			continue
		}
		if same(l, lok, r, rok) {
			// Both sides ended up the same on their own.
			if lok {
				f.setBase(ctx, p, l)
			} else {
				f.dropBase(ctx, p)
			}
			continue
		}
		if lok && rok && l.IsDir != r.IsDir {
			f.problem("“%s” is a file on one side and a folder on the other. Rename one of them.", p)
			continue
		}
		switch {
		case lok && (!rok || !remoteChanged) && localChanged:
			// New or changed here; the server has nothing newer.
			if !toRemote(p) {
				continue
			}
			if l.IsDir {
				pl.mkdirRemote = append(pl.mkdirRemote, p)
			} else {
				pl.uploads = append(pl.uploads, p)
			}
		case !lok && !remoteChanged:
			pl.delRemote = append(pl.delRemote, p)
		case rok && (!lok || !localChanged):
			// New or changed on the server; nothing newer here.
			if !toLocal(p) {
				continue
			}
			if r.IsDir {
				pl.mkdirLocal = append(pl.mkdirLocal, p)
			} else {
				pl.downloads = append(pl.downloads, p)
			}
		case !rok && !localChanged:
			pl.delLocal = append(pl.delLocal, p)
		default:
			// Both present, both changed, different content.
			pl.conflicts = append(pl.conflicts, p)
		}
	}
	return pl
}

// execute carries the plan out. Order matters: folders before what goes in
// them, deletions last and deepest first.
func (f *folderSync) execute(ctx context.Context, pl *plan) error {
	steps := []struct {
		paths []string
		do    func(context.Context, string) error
		desc  bool
	}{
		{pl.mkdirLocal, f.mkdirLocal, false},
		{pl.mkdirRemote, f.mkdirRemote, false},
		{pl.conflicts, f.conflict, false},
		{pl.downloads, f.download, false},
		{pl.uploads, func(ctx context.Context, p string) error { return f.upload(ctx, p, "") }, false},
		{pl.delLocal, f.deleteLocal, true},
		{pl.delRemote, f.deleteRemote, true},
	}
	for _, step := range steps {
		if step.desc {
			sort.Sort(sort.Reverse(sort.StringSlice(step.paths)))
		}
		for _, p := range step.paths {
			if err := ctx.Err(); err != nil {
				return err // shutting down: the file in hand is done, stop here
			}
			if err := f.outcome(p, step.do(ctx, p)); err != nil {
				return err
			}
		}
	}
	return nil
}

// outcome decides what an operation's error means for the cycle: nil to go
// on with the next path, an error to stop.
func (f *folderSync) outcome(p string, err error) error {
	if err == nil {
		return nil
	}
	var api *APIError
	if !errors.As(err, &api) {
		var pe *fs.PathError
		if errors.As(err, &pe) {
			// A local file in use, without permission, vanished meanwhile, …
			f.problem("“%s” could not be synced: %s", p, pe.Err)
			return nil
		}
		return err // no connection, shutdown, disconnected device
	}
	switch api.Code {
	case "paused", "no_folder", "access_removed":
		return errStop
	case "conflict", "not_found", "no_upload", "upload_incomplete", "wrong_offset":
		// The server is not where we thought: look again in another pass.
		f.again = true
	case "quota_exceeded":
		f.problem("Not enough storage space on the server for “%s”.", p)
	default:
		f.problem("“%s” could not be synced: %s", p, api.Message)
	}
	return nil
}

func (f *folderSync) mkdirLocal(ctx context.Context, p string) error {
	if err := f.dir.MkdirAll(filepath.FromSlash(p), 0o777); err != nil {
		return err
	}
	return f.setBase(ctx, p, item{IsDir: true})
}

func (f *folderSync) mkdirRemote(ctx context.Context, p string) error {
	if err := f.a.client.Mkdir(ctx, f.cf.ID, p); err != nil {
		return err
	}
	if err := f.setRemote(ctx, p, item{IsDir: true}); err != nil {
		return err
	}
	return f.setBase(ctx, p, item{IsDir: true})
}

// download fetches the server's version of p into the temp directory,
// verifies it, and only then moves it into place: a reader of the folder
// sees the old file or the new one, never half of one. Just before the
// move it checks that the local file is still what the plan was made for.
func (f *folderSync) download(ctx context.Context, p string) error {
	r := f.remote[p]
	l, lok := f.local.files[p]
	var name [12]byte
	rand.Read(name[:])
	tmp := tmpDir + "/" + hex.EncodeToString(name[:])
	tf, err := f.a.root.OpenFile(filepath.FromSlash(tmp), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666)
	if err != nil {
		return err
	}
	discard := func() { f.a.root.Remove(filepath.FromSlash(tmp)) }
	h := sha256.New()
	_, _, err = f.a.client.Download(ctx, f.cf.ID, p, io.MultiWriter(tf, h))
	if err == nil {
		err = tf.Sync() // on disk before it takes the place of the user's file
	}
	if cerr := tf.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		discard()
		return err
	}
	if hex.EncodeToString(h.Sum(nil)) != r.Sha {
		// Not the version we were told about (it changed again meanwhile,
		// or the transfer was damaged): never keep it.
		discard()
		f.again = true
		return nil
	}
	when := time.UnixMilli(r.Mtime)
	if err := f.a.root.Chtimes(filepath.FromSlash(tmp), when, when); err != nil {
		discard()
		return err
	}
	if d := path.Dir(p); d != "." {
		if err := f.dir.MkdirAll(filepath.FromSlash(d), 0o777); err != nil {
			discard()
			return err
		}
	}
	if !unchangedSince(f.dir, p, l, lok) {
		discard() // edited while we were downloading: decide again next pass
		f.again = true
		return nil
	}
	if err := f.a.root.Rename(filepath.FromSlash(tmp), filepath.FromSlash(f.cf.LocalDir+"/"+p)); err != nil {
		discard()
		return err
	}
	now, _ := statItem(f.dir, p)
	return f.setBase(ctx, p, item{Sha: r.Sha, Size: now.Size, Mtime: now.Mtime})
}

// upload sends the local file p and asks the server to make it the file at
// p in place of the version this device last saw there. conflictOf is set
// by conflict(); otherwise a pending one is looked up.
func (f *folderSync) upload(ctx context.Context, p, conflictOf string) error {
	l := f.local.files[p]
	st, id := f.a.st, f.cf.ID
	file, err := f.dir.Open(filepath.FromSlash(p))
	if err != nil {
		return err
	}
	defer file.Close()
	changed := func() bool {
		fi, err := file.Stat()
		return err != nil || fi.Size() != l.Size || fi.ModTime().UnixNano() != l.Mtime
	}
	if changed() {
		f.again = true
		return nil
	}

	// Continue an upload that was cut off, if the server still has it and
	// the file is the same one.
	var uploadID string
	var offset int64
	chunk := int64(8 << 20)
	var pendingSha, pendingID string
	if err := st.db.QueryRowContext(ctx, "SELECT sha256, upload_id FROM pending_uploads WHERE folder_id = ? AND path = ?", id, p).
		Scan(&pendingSha, &pendingID); err == nil && pendingSha == l.Sha {
		off, ok, err := f.a.client.UploadOffset(ctx, pendingID)
		if err != nil {
			return err
		}
		if ok && off <= l.Size {
			uploadID, offset = pendingID, off
		}
	}
	forget := func() { st.db.ExecContext(ctx, "DELETE FROM pending_uploads WHERE folder_id = ? AND path = ?", id, p) }
	if uploadID == "" {
		if uploadID, chunk, err = f.a.client.CreateUpload(ctx, id, l.Size, p); err != nil {
			return err
		}
		if _, err := st.db.ExecContext(ctx, "INSERT OR REPLACE INTO pending_uploads(folder_id, path, sha256, upload_id) VALUES (?, ?, ?, ?)",
			id, p, l.Sha, uploadID); err != nil {
			return err
		}
	}
	for offset < l.Size {
		if _, err := file.Seek(offset, io.SeekStart); err != nil {
			return err
		}
		next, err := f.a.client.PutChunk(ctx, uploadID, offset, file, min(chunk, l.Size-offset))
		if err != nil {
			var api *APIError
			if errors.As(err, &api) {
				forget() // the server and we disagree about this upload: start it over next pass
			}
			return err // cut off: the pending upload stays, and is continued
		}
		offset = next
	}
	if changed() {
		// Written to while it was being sent: what the server has is a mix.
		forget()
		f.a.cancelUpload(uploadID)
		f.again = true
		return nil
	}

	if conflictOf == "" {
		st.db.QueryRowContext(ctx, "SELECT original FROM pending_conflicts WHERE folder_id = ? AND path = ?", id, p).Scan(&conflictOf)
	}
	baseSha := ""
	if r, ok := f.remote[p]; ok && !r.IsDir {
		baseSha = r.Sha
	}
	e, err := f.a.client.Commit(ctx, id, CommitRequest{
		UploadID: uploadID, Path: p, BaseSha256: baseSha, ConflictOf: conflictOf, Mtime: l.Mtime / int64(time.Millisecond),
	})
	if err != nil {
		var api *APIError
		if errors.As(err, &api) {
			forget()
			f.a.cancelUpload(uploadID)
			if api.Code == "conflict" && api.Current != nil && api.Current.Path != p {
				// The same name in other capitals already exists there.
				f.skipped = append(f.skipped, fmt.Sprintf("%s (the server has %s)", p, api.Current.Path))
				f.pending++
				return nil
			}
		}
		return err
	}
	forget()
	if e.Sha256 != l.Sha {
		// The server received something other than what was hashed. Leave
		// the base alone: the next cycle sees two versions and keeps both.
		f.again = true
		return nil
	}
	st.db.ExecContext(ctx, "DELETE FROM pending_conflicts WHERE folder_id = ? AND path = ?", id, p)
	if err := f.setRemote(ctx, p, item{Sha: e.Sha256, Size: e.Size, Mtime: e.Mtime}); err != nil {
		return err
	}
	return f.setBase(ctx, p, l)
}

// conflictName is "<name> (conflict <device> <YYYY-MM-DD HHMM>).<ext>",
// made unique if that already exists on either side.
func (f *folderSync) conflictName(p string) string {
	dir, name := names.Split(p)
	ext := path.Ext(name)
	if ext == name {
		ext = ""
	}
	stem := strings.TrimSuffix(name, ext)
	label := fmt.Sprintf(" (conflict %s %s)", f.a.deviceLabel(), f.a.now().Format("2006-01-02 1504"))
	for n := 1; ; n++ {
		suffix := label
		if n > 1 {
			suffix = fmt.Sprintf("%s %d)", strings.TrimSuffix(label, ")"), n)
		}
		short := stem
		if room := names.MaxSegmentBytes - len(suffix) - len(ext); len(short) > room {
			short = strings.TrimRight(strings.ToValidUTF8(short[:max(room, 0)], ""), " .")
		}
		candidate := names.Join(dir, short+suffix+ext)
		_, onDisk := statItem(f.dir, candidate)
		_, onServer := f.remote[candidate]
		if !onDisk && !onServer {
			return candidate
		}
	}
}

// conflict: both sides changed p, differently. The server's version keeps
// the name; this device's version is renamed and uploaded beside it. Both
// are then on both sides, and the Sync page asks the owner which to keep.
func (f *folderSync) conflict(ctx context.Context, p string) error {
	l := f.local.files[p]
	if !unchangedSince(f.dir, p, l, true) {
		f.again = true
		return nil
	}
	cp := f.conflictName(p)
	// Remembered before the rename: if we are stopped right after it, the
	// copy is still uploaded as what it is.
	if _, err := f.a.st.db.ExecContext(ctx, "INSERT OR REPLACE INTO pending_conflicts(folder_id, path, original) VALUES (?, ?, ?)", f.cf.ID, cp, p); err != nil {
		return err
	}
	if err := f.dir.Rename(filepath.FromSlash(p), filepath.FromSlash(cp)); err != nil {
		return err
	}
	moved, _ := statItem(f.dir, cp)
	moved.Sha = l.Sha
	f.local.files[cp] = moved
	delete(f.local.files, p)
	if err := f.upload(ctx, cp, p); err != nil {
		return err
	}
	return f.download(ctx, p)
}

// deleteLocal removes p here because it was deleted on the server, but only
// if it is still the file both sides agreed on.
func (f *folderSync) deleteLocal(ctx context.Context, p string) error {
	l, lok := f.local.files[p]
	if !lok {
		return f.dropBase(ctx, p)
	}
	if !unchangedSince(f.dir, p, l, true) {
		f.again = true
		return nil
	}
	err := f.dir.Remove(filepath.FromSlash(p))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		if l.IsDir {
			// Not empty: something in it is not synced, or is new. The
			// folder stays and is offered to the server again next cycle.
			f.again = true
			return f.dropBase(ctx, p)
		}
		return err
	}
	return f.dropBase(ctx, p)
}

// deleteRemote tells the server that p was deleted here. The server only
// does it (into its trash) if it still has the version this device knew.
func (f *folderSync) deleteRemote(ctx context.Context, p string) error {
	r, rok := f.remote[p]
	if !rok {
		return f.dropBase(ctx, p)
	}
	err := f.a.client.Delete(ctx, f.cf.ID, p, r.Sha)
	if isCode(err, "not_empty") {
		// The server's folder has files this device did not delete: it
		// comes back here in the next pass.
		f.again = true
		return f.dropBase(ctx, p)
	}
	if err != nil {
		return err
	}
	if err := f.dropRemote(ctx, p); err != nil {
		return err
	}
	return f.dropBase(ctx, p)
}
