package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"sort"

	"nook/internal/names"
)

// scanResult is what is in a synced folder on disk right now.
type scanResult struct {
	files map[string]item // Mtime in nanoseconds
	// skipped are names the daemon will not sync because they are not valid
	// on every system (see names.ValidateName). They are reported, never
	// renamed.
	skipped []string
	// busy are files that could not be read, or changed while being read.
	// They are left out of this cycle entirely and tried again in the next.
	busy map[string]bool
}

// hashFile returns the SHA-256 of a file, and false if the file changed
// while it was being read (or cannot be read at all).
func hashFile(dir *os.Root, name string, size, mtime int64) (string, bool) {
	f, err := dir.Open(name)
	if err != nil {
		return "", false
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", false
	}
	fi, err := f.Stat()
	if err != nil || fi.Size() != size || fi.ModTime().UnixNano() != mtime {
		return "", false
	}
	return hex.EncodeToString(h.Sum(nil)), true
}

// scan walks the folder. Ignored paths and anything that is not a regular
// file or a directory (symlinks, devices, sockets) do not exist as far as
// sync is concerned. A file whose size and time match the base is taken to
// be unchanged and is not read again.
func scan(ctx context.Context, dir *os.Root, ig *ignore, base map[string]item) (*scanResult, error) {
	res := &scanResult{files: map[string]item{}, busy: map[string]bool{}}
	var walk func(rel string) error
	walk = func(rel string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := rel
		if name == "" {
			name = "."
		}
		d, err := dir.Open(name)
		if err != nil {
			return err
		}
		entries, err := d.ReadDir(-1)
		d.Close()
		if err != nil {
			return err
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
		for _, e := range entries {
			p := names.Join(rel, e.Name())
			isDir := e.IsDir()
			if !isDir && !e.Type().IsRegular() {
				continue
			}
			if ig.match(p, isDir) {
				continue
			}
			if clean, err := names.ValidateName(e.Name()); err != nil || clean != e.Name() {
				res.skipped = append(res.skipped, p)
				continue
			}
			if len(p) > names.MaxPathBytes {
				res.skipped = append(res.skipped, p)
				continue
			}
			if isDir {
				res.files[p] = item{IsDir: true}
				if err := walk(p); err != nil {
					// A folder that cannot be listed (permissions, removed
					// meanwhile): leave its whole subtree for the next cycle.
					if ctx.Err() != nil {
						return err
					}
					res.busy[p] = true
				}
				continue
			}
			info, err := e.Info()
			if err != nil {
				if !os.IsNotExist(err) {
					res.busy[p] = true
				}
				continue
			}
			it := item{Size: info.Size(), Mtime: info.ModTime().UnixNano()}
			if b, ok := base[p]; ok && !b.IsDir && b.Size == it.Size && b.Mtime == it.Mtime {
				it.Sha = b.Sha
			} else if sha, ok := hashFile(dir, p, it.Size, it.Mtime); ok {
				it.Sha = sha
			} else {
				res.busy[p] = true
				continue
			}
			res.files[p] = it
		}
		return nil
	}
	if err := walk(""); err != nil {
		return nil, err
	}
	return res, nil
}

// statItem looks at one path now. ok is false if nothing (regular) is there.
func statItem(dir *os.Root, p string) (it item, ok bool) {
	fi, err := dir.Lstat(p)
	if err != nil {
		return item{}, false
	}
	switch {
	case fi.IsDir():
		return item{IsDir: true}, true
	case fi.Mode().IsRegular():
		return item{Size: fi.Size(), Mtime: fi.ModTime().UnixNano()}, true
	}
	return item{}, false
}

// unchangedSince reports whether p is still exactly what the scan saw:
// same kind, size and time, or still absent. Every write to the disk checks
// this first, so a file edited while the daemon was working is never lost.
func unchangedSince(dir *os.Root, p string, seen item, seenOK bool) bool {
	now, ok := statItem(dir, p)
	if ok != seenOK {
		return false
	}
	if !ok {
		// Absent then, and now: but a symlink or the like put there meanwhile
		// is "something in the way", not "absent".
		_, err := dir.Lstat(p)
		return errors.Is(err, fs.ErrNotExist)
	}
	return now.IsDir == seen.IsDir && (now.IsDir || (now.Size == seen.Size && now.Mtime == seen.Mtime))
}
