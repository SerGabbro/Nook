package storage

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"nook/internal/names"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	// ErrNotFound: the path does not exist (or is a symlink, which Nook ignores).
	ErrNotFound = errors.New("not found")
	// ErrExists: something is already at the destination.
	ErrExists = errors.New("already exists")
	// ErrNotDir: a directory was expected.
	ErrNotDir = errors.New("not a directory")
	// ErrIsDir: a file was expected.
	ErrIsDir = errors.New("is a directory")
)

// heldDir keeps the data of deleted spaces (and, later, users) for a while
// before it is erased.
const heldDir = "trash-users"

// Store is the data directory: volumes/, transfers/, tmp/ and trash-users/.
type Store struct {
	dir  string
	root *os.Root // the whole data directory; used only for moves between its subtrees

	mu      sync.Mutex
	volumes map[int64]*VolumeFS
	locks   map[int64]*sync.Mutex
	waiters map[int64]chan struct{} // closed when the volume's write lock is next released
}

// Open opens the data directory and creates its fixed subdirectories.
func Open(dataDir string) (*Store, error) {
	for _, d := range []string{"volumes", "transfers", "tmp", heldDir} {
		if err := os.MkdirAll(filepath.Join(dataDir, d), 0o700); err != nil {
			return nil, err
		}
	}
	root, err := os.OpenRoot(dataDir)
	if err != nil {
		return nil, err
	}
	return &Store{dir: dataDir, root: root, volumes: map[int64]*VolumeFS{}, locks: map[int64]*sync.Mutex{}, waiters: map[int64]chan struct{}{}}, nil
}

// Close releases the directory handles.
func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, v := range s.volumes {
		v.files.Close()
		v.trash.Close()
	}
	s.volumes = map[int64]*VolumeFS{}
	return s.root.Close()
}

// Lock serializes writes to one volume: the filesystem change and the index
// update that follows it must not interleave with another writer's.
func (s *Store) Lock(volumeID int64) (unlock func()) {
	s.mu.Lock()
	m := s.locks[volumeID]
	if m == nil {
		m = &sync.Mutex{}
		s.locks[volumeID] = m
	}
	s.mu.Unlock()
	m.Lock()
	return func() {
		m.Unlock()
		// Every change to a volume happens under this lock, so its release
		// is the one place that knows "something may have changed".
		s.mu.Lock()
		if ch := s.waiters[volumeID]; ch != nil {
			close(ch)
			delete(s.waiters, volumeID)
		}
		s.mu.Unlock()
	}
}

// Changed returns a channel that is closed the next time a writer is done
// with the volume. Sync long-polls wait on it. Take the channel first, then
// look at the volume's seq: that order cannot miss a change. Being woken
// does not mean anything changed; look again.
func (s *Store) Changed(volumeID int64) <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	ch := s.waiters[volumeID]
	if ch == nil {
		ch = make(chan struct{})
		s.waiters[volumeID] = ch
	}
	return ch
}

// Volume returns the file system of one volume, creating its directories on
// first use. Callers must have checked permissions (see volumes.Resolve).
func (s *Store) Volume(id int64) (*VolumeFS, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if v := s.volumes[id]; v != nil {
		return v, nil
	}
	base := filepath.Join(s.dir, "volumes", fmt.Sprint(id))
	for _, d := range []string{"files", "trash"} {
		if err := os.MkdirAll(filepath.Join(base, d), 0o700); err != nil {
			return nil, err
		}
	}
	files, err := os.OpenRoot(filepath.Join(base, "files"))
	if err != nil {
		return nil, err
	}
	trash, err := os.OpenRoot(filepath.Join(base, "trash"))
	if err != nil {
		files.Close()
		return nil, err
	}
	v := &VolumeFS{id: id, store: s, files: files, trash: trash}
	s.volumes[id] = v
	return v, nil
}

// HeldName is the directory name under trash-users/ for a volume deleted at
// the given time. The time is part of the name so the purge needs no
// database row: the files outlive every trace of the volume there.
func HeldName(kind string, volumeID int64, deletedAt time.Time) string {
	return fmt.Sprintf("%s-%d-%d", kind, volumeID, deletedAt.Unix())
}

// RetireVolume moves a whole volume (files and trash) out of volumes/ into
// trash-users/<held>, where PurgeHeld erases it later. The caller holds the
// volume's lock and removes the database rows. A volume that never had a
// file written has no directory, and that is fine.
func (s *Store) RetireVolume(id int64, held string) error {
	s.mu.Lock()
	if v := s.volumes[id]; v != nil {
		v.files.Close()
		v.trash.Close()
		delete(s.volumes, id)
	}
	s.mu.Unlock()
	err := s.root.Rename(fmt.Sprintf("volumes/%d", id), heldDir+"/"+held)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// UnretireVolume undoes RetireVolume when the database change that should
// have followed it failed.
func (s *Store) UnretireVolume(id int64, held string) error {
	err := s.root.Rename(heldDir+"/"+held, fmt.Sprintf("volumes/%d", id))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// PurgeHeld erases retired volumes deleted at or before cutoff and returns
// how many it removed. Names it does not recognise are left alone.
func (s *Store) PurgeHeld(cutoff time.Time) (int, error) {
	dir, err := s.root.Open(heldDir)
	if err != nil {
		return 0, err
	}
	names, err := dir.Readdirnames(-1)
	dir.Close()
	if err != nil {
		return 0, err
	}
	removed := 0
	for _, name := range names {
		i := strings.LastIndexByte(name, '-')
		if i < 0 {
			continue
		}
		deletedAt, err := strconv.ParseInt(name[i+1:], 10, 64)
		if err != nil || deletedAt > cutoff.Unix() {
			continue
		}
		if err := s.root.RemoveAll(heldDir + "/" + name); err != nil {
			return removed, err
		}
		removed++
	}
	return removed, nil
}

// transferPath is transfers/<transferID>[/<fileID>] after checking that both
// are IDs this server generated, never anything a client made up.
func transferPath(transferID, fileID string) (string, error) {
	if !ValidID(transferID) || (fileID != "" && !ValidID(fileID)) {
		return "", ErrNotFound
	}
	if fileID == "" {
		return "transfers/" + transferID, nil
	}
	return "transfers/" + transferID + "/" + fileID, nil
}

func (s *Store) transferDir(transferID string) error {
	dir, err := transferPath(transferID, "")
	if err != nil {
		return err
	}
	if err := s.root.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	return nil
}

// PlaceTransferUpload moves a finished upload (tmp/<uploadID>) into a send
// link's directory. Same filesystem, so it is one rename.
func (s *Store) PlaceTransferUpload(uploadID, transferID, fileID string) error {
	dst, err := transferPath(transferID, fileID)
	if err != nil || !ValidID(uploadID) {
		return ErrNotFound
	}
	if err := s.transferDir(transferID); err != nil {
		return err
	}
	return s.root.Rename("tmp/"+uploadID, dst)
}

// CopyToTransfer stores a copy of src in a send link's directory and returns
// its size and SHA-256. A copy, not a link: the transfer must keep offering
// the file as it was, whatever happens to the original afterwards.
func (s *Store) CopyToTransfer(src io.Reader, transferID, fileID string) (int64, string, error) {
	dst, err := transferPath(transferID, fileID)
	if err != nil {
		return 0, "", err
	}
	if err := s.transferDir(transferID); err != nil {
		return 0, "", err
	}
	f, err := s.root.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return 0, "", err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), src)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		s.root.Remove(dst)
		return 0, "", err
	}
	return n, hex.EncodeToString(h.Sum(nil)), nil
}

// OpenTransferFile opens one file of a send link for reading.
func (s *Store) OpenTransferFile(transferID, fileID string) (*os.File, Info, error) {
	p, err := transferPath(transferID, fileID)
	if err != nil {
		return nil, Info{}, err
	}
	f, err := s.root.Open(p)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, Info{}, ErrNotFound
		}
		return nil, Info{}, err
	}
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		f.Close()
		return nil, Info{}, ErrNotFound
	}
	return f, toInfo(fi), nil
}

// RemoveTransferFile erases one stored file of a transfer. Already gone is fine.
func (s *Store) RemoveTransferFile(transferID, fileID string) error {
	p, err := transferPath(transferID, fileID)
	if err != nil {
		return err
	}
	if err := s.root.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// RemoveTransfer erases the stored files of a transfer.
func (s *Store) RemoveTransfer(transferID string) error {
	dir, err := transferPath(transferID, "")
	if err != nil {
		return err
	}
	return s.root.RemoveAll(dir)
}

// TransferDirs lists the transfer directories on disk with their
// modification times, so the expiry job can remove the ones that no row
// refers to any more (left behind by a crash).
func (s *Store) TransferDirs() (map[string]time.Time, error) {
	d, err := s.root.Open("transfers")
	if err != nil {
		return nil, err
	}
	defer d.Close()
	entries, err := d.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	out := map[string]time.Time{}
	for _, e := range entries {
		if info, err := e.Info(); err == nil && ValidID(e.Name()) {
			out[e.Name()] = info.ModTime()
		}
	}
	return out, nil
}

// VolumeFS is the file system of one volume. Every path is volume-relative
// and is validated here again, whatever the caller did: the os.Root makes
// escaping the volume impossible even for a path that slipped through, and
// the validation keeps odd names out of it.
type VolumeFS struct {
	id    int64
	store *Store
	files *os.Root // volumes/<id>/files
	trash *os.Root // volumes/<id>/trash
}

// Info describes a file or directory.
type Info struct {
	Name  string
	IsDir bool
	Size  int64
	Mtime time.Time
}

// resolve validates p and makes sure no component is a symlink. os.Root
// already refuses links that leave the volume; Nook goes further and never
// follows any, so a link cannot make one file appear at two paths.
// With mustExist the final component has to be a regular file or directory.
func (v *VolumeFS) resolve(p string, mustExist bool) (string, fs.FileInfo, error) {
	clean, err := names.CleanPath(p)
	if err != nil {
		return "", nil, err
	}
	if clean == "" {
		fi, err := v.files.Lstat(".")
		return ".", fi, err
	}
	var fi fs.FileInfo
	parts := strings.Split(clean, "/")
	for i := range parts {
		prefix := strings.Join(parts[:i+1], "/")
		fi, err = v.files.Lstat(prefix)
		last := i == len(parts)-1
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				if last && !mustExist {
					return clean, nil, nil
				}
				return "", nil, ErrNotFound
			}
			return "", nil, err
		}
		if fi.Mode()&fs.ModeSymlink != 0 {
			return "", nil, ErrNotFound
		}
		if !last && !fi.IsDir() {
			return "", nil, ErrNotFound
		}
		if last && !fi.IsDir() && !fi.Mode().IsRegular() {
			return "", nil, ErrNotFound // sockets, devices, pipes: not ours
		}
	}
	return clean, fi, nil
}

func toInfo(fi fs.FileInfo) Info {
	in := Info{Name: fi.Name(), IsDir: fi.IsDir(), Mtime: fi.ModTime()}
	if !in.IsDir {
		in.Size = fi.Size()
	}
	return in
}

// Stat describes the file or directory at p.
func (v *VolumeFS) Stat(p string) (Info, error) {
	_, fi, err := v.resolve(p, true)
	if err != nil {
		return Info{}, err
	}
	return toInfo(fi), nil
}

// ReadDir lists a directory, sorted by name. Symlinks and special files are
// left out, as are names that would not pass validation.
func (v *VolumeFS) ReadDir(p string) ([]Info, error) {
	clean, fi, err := v.resolve(p, true)
	if err != nil {
		return nil, err
	}
	if !fi.IsDir() {
		return nil, ErrNotDir
	}
	d, err := v.files.Open(clean)
	if err != nil {
		return nil, err
	}
	defer d.Close()
	entries, err := d.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	out := make([]Info, 0, len(entries))
	for _, e := range entries {
		if e.Type()&fs.ModeSymlink != 0 || !(e.IsDir() || e.Type().IsRegular()) {
			continue
		}
		if name, err := names.ValidateName(e.Name()); err != nil || name != e.Name() {
			continue
		}
		efi, err := e.Info()
		if err != nil {
			continue // vanished between readdir and stat
		}
		out = append(out, toInfo(efi))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// Open opens a regular file for reading.
func (v *VolumeFS) Open(p string) (*os.File, Info, error) {
	clean, fi, err := v.resolve(p, true)
	if err != nil {
		return nil, Info{}, err
	}
	if fi.IsDir() {
		return nil, Info{}, ErrIsDir
	}
	f, err := v.files.Open(clean)
	if err != nil {
		return nil, Info{}, err
	}
	return f, toInfo(fi), nil
}

// Mkdir creates one directory; its parent must exist.
func (v *VolumeFS) Mkdir(p string) error {
	clean, fi, err := v.resolve(p, false)
	if err != nil {
		return err
	}
	if clean == "." || fi != nil {
		return ErrExists
	}
	return v.files.Mkdir(clean, 0o700)
}

// Rename moves a file or directory inside the volume. The destination must
// not exist; the one exception is renaming something onto itself in a
// different letter case.
func (v *VolumeFS) Rename(from, to string) error {
	src, _, err := v.resolve(from, true)
	if err != nil {
		return err
	}
	dst, dfi, err := v.resolve(to, false)
	if err != nil {
		return err
	}
	if src == "." || dst == "." {
		return ErrExists
	}
	if dfi != nil && names.Fold(src) != names.Fold(dst) {
		return ErrExists
	}
	return v.files.Rename(src, dst)
}

// rel is the path of a volume file relative to the data directory.
func (v *VolumeFS) rel(sub, p string) string {
	return fmt.Sprintf("volumes/%d/%s/%s", v.id, sub, p)
}

// PlaceUpload moves a finished upload (tmp/<uploadID>) to p, replacing a
// file that may be there. tmp/ and the volume share a filesystem, so this
// is one atomic rename: readers see the old file or the new one, never half.
func (v *VolumeFS) PlaceUpload(uploadID, p string, mtime time.Time) (Info, error) {
	if !ValidID(uploadID) {
		return Info{}, ErrNotFound
	}
	clean, fi, err := v.resolve(p, false)
	if err != nil {
		return Info{}, err
	}
	if clean == "." || (fi != nil && fi.IsDir()) {
		return Info{}, ErrIsDir
	}
	tmp := "tmp/" + uploadID
	if !mtime.IsZero() {
		if err := v.store.root.Chtimes(tmp, mtime, mtime); err != nil {
			return Info{}, err
		}
	}
	// The move crosses from tmp/ into the volume, so it goes through the
	// data-directory root. clean has just been validated and walked
	// (no "..", no symlinks), so it cannot land in another volume.
	if err := v.store.root.Rename(tmp, v.rel("files", clean)); err != nil {
		return Info{}, err
	}
	v.syncDir(names.Split(clean))
	return v.Stat(clean)
}

// MoveToTrash moves p out of the visible tree into trash/<trashID>. Same
// filesystem, so it is atomic and instant whatever the size.
func (v *VolumeFS) MoveToTrash(p, trashID string) error {
	if !ValidID(trashID) {
		return ErrNotFound
	}
	clean, _, err := v.resolve(p, true)
	if err != nil {
		return err
	}
	if clean == "." {
		return ErrExists
	}
	return v.store.root.Rename(v.rel("files", clean), v.rel("trash", trashID))
}

// RestoreFromTrash moves trash/<trashID> back into the tree at p, which must
// be free and whose parent must exist.
func (v *VolumeFS) RestoreFromTrash(trashID, p string) error {
	if !ValidID(trashID) {
		return ErrNotFound
	}
	clean, fi, err := v.resolve(p, false)
	if err != nil {
		return err
	}
	if clean == "." || fi != nil {
		return ErrExists
	}
	if err := v.store.root.Rename(v.rel("trash", trashID), v.rel("files", clean)); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return ErrNotFound
		}
		return err
	}
	v.syncDir(names.Split(clean))
	return nil
}

// RemoveTrash erases trash/<trashID> for good. This is the only place in
// the server that deletes user data from disk.
func (v *VolumeFS) RemoveTrash(trashID string) error {
	if !ValidID(trashID) {
		return ErrNotFound
	}
	return v.trash.RemoveAll(trashID)
}

// HashFile returns the SHA-256 of the regular file at p, with its size and
// modification time as they were when it was opened.
func (v *VolumeFS) HashFile(p string) (string, Info, error) {
	f, info, err := v.Open(p)
	if err != nil {
		return "", Info{}, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", Info{}, err
	}
	return hex.EncodeToString(h.Sum(nil)), info, nil
}

// syncDir flushes a directory so a rename into it survives a power cut.
func (v *VolumeFS) syncDir(dir string, _ string) {
	if dir == "" {
		dir = "."
	}
	if d, err := v.files.Open(dir); err == nil {
		d.Sync()
		d.Close()
	}
}

// Walk calls fn for p and, if it is a directory, everything below it, in
// name order, parents before children. rel is relative to p's parent, so
// walking "a/Photos" yields "Photos", "Photos/x.jpg", …
func (v *VolumeFS) Walk(p string, fn func(rel string, info Info, open func() (*os.File, error)) error) error {
	clean, fi, err := v.resolve(p, true)
	if err != nil {
		return err
	}
	if clean == "." {
		return ErrIsDir
	}
	_, name := names.Split(clean)
	return v.walk(clean, name, toInfo(fi), fn)
}

func (v *VolumeFS) walk(p, rel string, info Info, fn func(string, Info, func() (*os.File, error)) error) error {
	open := func() (*os.File, error) {
		f, _, err := v.Open(p)
		return f, err
	}
	if err := fn(rel, info, open); err != nil {
		return err
	}
	if !info.IsDir {
		return nil
	}
	children, err := v.ReadDir(p)
	if err != nil {
		return err
	}
	for _, c := range children {
		if err := v.walk(p+"/"+c.Name, rel+"/"+c.Name, c, fn); err != nil {
			return err
		}
	}
	return nil
}
