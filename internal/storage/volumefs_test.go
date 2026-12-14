package storage

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"nook/internal/names"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"nook/internal/db"
)

type fixture struct {
	dir     string
	store   *Store
	vol     *VolumeFS
	uploads *Uploads
	db      *db.DB
}

func newFixture(t testing.TB) *fixture {
	t.Helper()
	dir := t.TempDir()
	store, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	d, err := db.Open(context.Background(), filepath.Join(dir, "nook.db"), "test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	vol, err := store.Volume(1)
	if err != nil {
		t.Fatal(err)
	}
	return &fixture{dir: dir, store: store, vol: vol, uploads: NewUploads(store, d, 1<<30), db: d}
}

// put stores content at p through the real upload path.
func (f *fixture) put(t testing.TB, p, content string) {
	t.Helper()
	ctx := context.Background()
	up, err := f.uploads.Create(ctx, "user", 1, int64(len(content)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.uploads.Append(ctx, up, 0, strings.NewReader(content)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.uploads.Finish(ctx, up); err != nil {
		t.Fatal(err)
	}
	if _, err := f.vol.PlaceUpload(up.ID, p, time.Time{}); err != nil {
		t.Fatalf("place %q: %v", p, err)
	}
}

func (f *fixture) read(t testing.TB, p string) string {
	t.Helper()
	file, _, err := f.vol.Open(p)
	if err != nil {
		t.Fatalf("open %q: %v", p, err)
	}
	defer file.Close()
	b, _ := io.ReadAll(file)
	return string(b)
}

// tree lists every path under the data directory except the database.
func (f *fixture) tree(t testing.TB) []string {
	t.Helper()
	var out []string
	filepath.WalkDir(f.dir, func(p string, d fs.DirEntry, err error) error {
		rel, _ := filepath.Rel(f.dir, p)
		if err == nil && rel != "." && !strings.HasPrefix(rel, "nook.db") {
			out = append(out, rel)
		}
		return nil
	})
	sort.Strings(out)
	return out
}

func TestVolumeFSBasics(t *testing.T) {
	f := newFixture(t)
	v := f.vol

	if err := v.Mkdir("Docs"); err != nil {
		t.Fatal(err)
	}
	if err := v.Mkdir("Docs"); !errors.Is(err, ErrExists) {
		t.Errorf("mkdir twice = %v", err)
	}
	if err := v.Mkdir("missing/child"); !errors.Is(err, ErrNotFound) {
		t.Errorf("mkdir without parent = %v", err)
	}
	f.put(t, "Docs/a.txt", "hello")
	f.put(t, "b.txt", "world!")

	if got := f.read(t, "Docs/a.txt"); got != "hello" {
		t.Errorf("read = %q", got)
	}
	info, err := v.Stat("Docs/a.txt")
	if err != nil || info.IsDir || info.Size != 5 || info.Name != "a.txt" {
		t.Errorf("stat = %+v, %v", info, err)
	}
	list, err := v.ReadDir("")
	if err != nil || len(list) != 2 || list[0].Name != "Docs" || !list[0].IsDir || list[1].Name != "b.txt" || list[1].Size != 6 {
		t.Errorf("readdir = %+v, %v", list, err)
	}
	if _, err := v.ReadDir("b.txt"); !errors.Is(err, ErrNotDir) {
		t.Errorf("readdir of a file = %v", err)
	}
	if _, _, err := v.Open("Docs"); !errors.Is(err, ErrIsDir) {
		t.Errorf("open of a directory = %v", err)
	}
	if _, err := v.Stat("nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("stat missing = %v", err)
	}

	// Files and directories are private on disk.
	for p, want := range map[string]fs.FileMode{"volumes/1/files/Docs": 0o700, "volumes/1/files/Docs/a.txt": 0o600, "volumes/1": 0o700, "tmp": 0o700} {
		if fi, err := os.Stat(filepath.Join(f.dir, p)); err != nil || fi.Mode().Perm() != want {
			t.Errorf("%s mode = %v, %v; want %v", p, fi.Mode().Perm(), err, want)
		}
	}

	// Rename: destination must be free, except for a case-only change.
	if err := v.Rename("b.txt", "Docs/a.txt"); !errors.Is(err, ErrExists) {
		t.Errorf("rename onto existing = %v", err)
	}
	if err := v.Rename("b.txt", "Docs/B.TXT"); err != nil {
		t.Fatal(err)
	}
	if err := v.Rename("Docs/B.TXT", "Docs/b.txt"); err != nil {
		t.Errorf("case-only rename = %v", err)
	}
	if err := v.Rename("Docs", "Archive"); err != nil || f.read(t, "Archive/a.txt") != "hello" {
		t.Errorf("directory rename: %v", err)
	}

	// Overwrite replaces atomically.
	f.put(t, "Archive/a.txt", "second version")
	if got := f.read(t, "Archive/a.txt"); got != "second version" {
		t.Errorf("after overwrite = %q", got)
	}
	if _, err := v.PlaceUpload(NewID(), "Archive", time.Time{}); !errors.Is(err, ErrIsDir) {
		t.Errorf("placing an upload over a directory = %v", err)
	}

	// Trash: gone from the tree, intact in trash/.
	id := NewID()
	if err := v.MoveToTrash("Archive", id); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Stat("Archive"); !errors.Is(err, ErrNotFound) {
		t.Errorf("still visible after trashing: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(f.dir, "volumes/1/trash", id, "a.txt")); err != nil || string(b) != "second version" {
		t.Errorf("trashed content: %q, %v", b, err)
	}
	if err := v.MoveToTrash("x", "../../../../escape-attempt0"); !errors.Is(err, ErrNotFound) {
		t.Errorf("bad trash id = %v", err)
	}
}

func TestVolumeFSWalk(t *testing.T) {
	f := newFixture(t)
	f.vol.Mkdir("P")
	f.vol.Mkdir("P/sub")
	f.vol.Mkdir("P/empty")
	f.put(t, "P/z.txt", "z")
	f.put(t, "P/sub/a.txt", "a")
	var got []string
	err := f.vol.Walk("P", func(rel string, info Info, open func() (*os.File, error)) error {
		got = append(got, rel)
		return nil
	})
	want := "P P/empty P/sub P/sub/a.txt P/z.txt"
	if err != nil || strings.Join(got, " ") != want {
		t.Errorf("walk = %v, %v; want %s", got, err, want)
	}
}

// Path traversal: nothing outside the volume can be read, written, listed,
// renamed or trashed, whatever the path looks like.
func TestVolumeFSTraversal(t *testing.T) {
	f := newFixture(t)
	other, _ := f.store.Volume(2)
	_ = other
	secret := filepath.Join(f.dir, "volumes/2/files/secret.txt")
	os.WriteFile(secret, []byte("other user's data"), 0o600)
	os.WriteFile(filepath.Join(f.dir, "outside.txt"), []byte("outside"), 0o600)
	f.put(t, "mine.txt", "mine")
	before := f.tree(t)

	attacks := []string{"..", "../2/files/secret.txt", "../../2/files/secret.txt", "../../../outside.txt", "a/../../..",
		"/etc/passwd", "/", "//", "./mine.txt", "mine.txt/..", "mine.txt/../../x", `..\..\2\files\secret.txt`,
		"x/../../../outside.txt", "\x00", "mine.txt\x00.jpg", ".", "a//b", "a/./b", strings.Repeat("../", 50) + "etc/passwd"}
	for _, p := range attacks {
		if _, err := f.vol.Stat(p); err == nil {
			t.Errorf("Stat(%q) succeeded", p)
		}
		if _, err := f.vol.ReadDir(p); err == nil {
			t.Errorf("ReadDir(%q) succeeded", p)
		}
		if file, _, err := f.vol.Open(p); err == nil {
			file.Close()
			t.Errorf("Open(%q) succeeded", p)
		}
		if err := f.vol.Mkdir(p); err == nil {
			t.Errorf("Mkdir(%q) succeeded", p)
		}
		if err := f.vol.Rename("mine.txt", p); err == nil {
			t.Errorf("Rename(mine.txt, %q) succeeded", p)
		}
		if err := f.vol.Rename(p, "stolen.txt"); err == nil {
			t.Errorf("Rename(%q, stolen.txt) succeeded", p)
		}
		if err := f.vol.MoveToTrash(p, NewID()); err == nil {
			t.Errorf("MoveToTrash(%q) succeeded", p)
		}
		ctx := context.Background()
		up, _ := f.uploads.Create(ctx, "user", 1, 1)
		f.uploads.Append(ctx, up, 0, strings.NewReader("x"))
		f.uploads.Finish(ctx, up)
		if _, err := f.vol.PlaceUpload(up.ID, p, time.Time{}); err == nil {
			t.Errorf("PlaceUpload(%q) succeeded", p)
		}
		f.uploads.Remove(ctx, up.ID)
	}
	if after := f.tree(t); strings.Join(after, "\n") != strings.Join(before, "\n") {
		t.Errorf("the attacks changed the disk:\nbefore %v\nafter  %v", before, after)
	}
	if b, _ := os.ReadFile(secret); string(b) != "other user's data" {
		t.Error("another volume's file was modified")
	}
	// The upload ID is a file name too.
	for _, id := range []string{"../volumes/2/files/secret.txt", "", "..", strings.Repeat("a", 21) + "/"} {
		if _, err := f.vol.PlaceUpload(id, "x.txt", time.Time{}); err == nil {
			t.Errorf("PlaceUpload with id %q succeeded", id)
		}
	}
}

// Symlinks planted on disk (e.g. by a restored backup) are never followed
// and never listed.
func TestVolumeFSIgnoresSymlinks(t *testing.T) {
	f := newFixture(t)
	files := filepath.Join(f.dir, "volumes/1/files")
	outside := filepath.Join(f.dir, "outside")
	os.Mkdir(outside, 0o700)
	os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("secret"), 0o600)
	f.vol.Mkdir("real")
	f.put(t, "real/inner.txt", "inner")

	os.Symlink(outside, filepath.Join(files, "escape-dir"))
	os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(files, "escape-file"))
	os.Symlink("real", filepath.Join(files, "inside-link"))              // stays inside the volume: still ignored
	os.Symlink("../../2/files", filepath.Join(files, "relative-escape")) // relative escape

	list, err := f.vol.ReadDir("")
	if err != nil || len(list) != 1 || list[0].Name != "real" {
		t.Errorf("listing shows symlinks: %+v, %v", list, err)
	}
	for _, p := range []string{"escape-dir", "escape-dir/secret.txt", "escape-file", "inside-link", "inside-link/inner.txt", "relative-escape"} {
		if _, err := f.vol.Stat(p); !errors.Is(err, ErrNotFound) {
			t.Errorf("Stat(%q) = %v, want not found", p, err)
		}
		if file, _, err := f.vol.Open(p); err == nil {
			file.Close()
			t.Errorf("Open(%q) followed a symlink", p)
		}
		if _, err := f.vol.ReadDir(p); err == nil {
			t.Errorf("ReadDir(%q) followed a symlink", p)
		}
	}
	// Writing "through" a symlinked directory must not create files outside.
	ctx := context.Background()
	up, _ := f.uploads.Create(ctx, "user", 1, 1)
	f.uploads.Append(ctx, up, 0, strings.NewReader("x"))
	f.uploads.Finish(ctx, up)
	if _, err := f.vol.PlaceUpload(up.ID, "escape-dir/planted.txt", time.Time{}); err == nil {
		t.Error("upload placed through a symlinked directory")
	}
	if err := f.vol.Mkdir("escape-dir/newdir"); err == nil {
		t.Error("mkdir through a symlinked directory")
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 1 {
		t.Errorf("files appeared outside the volume: %v", entries)
	}
	// Walk skips them as well.
	var walked []string
	f.vol.Walk("real", func(rel string, _ Info, _ func() (*os.File, error)) error { walked = append(walked, rel); return nil })
	os.Symlink(outside, filepath.Join(files, "real", "link"))
	walked = nil
	f.vol.Walk("real", func(rel string, _ Info, _ func() (*os.File, error)) error { walked = append(walked, rel); return nil })
	if strings.Join(walked, " ") != "real real/inner.txt" {
		t.Errorf("walk = %v", walked)
	}
}

// Whatever path is thrown at the volume, every byte it writes stays inside
// volumes/1/files and nothing else on disk changes.
func FuzzVolumeFS(f *testing.F) {
	for _, s := range []string{"a.txt", "d/e/f.txt", "../x", "../../2/files/secret.txt", "/abs", "a/../../b", `..\x`, "CON", "x/./y", "é/ü.txt", "a\x00b"} {
		f.Add(s)
	}
	fx := newFixture(f)
	os.WriteFile(filepath.Join(fx.dir, "volumes", "sentinel.txt"), []byte("sentinel"), 0o600)
	fx.store.Volume(2)
	os.WriteFile(filepath.Join(fx.dir, "volumes/2/files/secret.txt"), []byte("secret"), 0o600)
	inside := filepath.Join(fx.dir, "volumes/1/files") + string(filepath.Separator)

	f.Fuzz(func(t *testing.T, p string) {
		ctx := context.Background()
		// Create parents the way the server does, then place a file.
		if clean, err := names.CleanPath(p); err == nil && clean != "" {
			parts := strings.Split(clean, "/")
			for i := 1; i < len(parts); i++ {
				fx.vol.Mkdir(strings.Join(parts[:i], "/"))
			}
		}
		up, err := fx.uploads.Create(ctx, "user", 1, 4)
		if err != nil {
			t.Fatal(err)
		}
		fx.uploads.Append(ctx, up, 0, strings.NewReader("fuzz"))
		fx.uploads.Finish(ctx, up)
		_, placeErr := fx.vol.PlaceUpload(up.ID, p, time.Time{})
		fx.uploads.Remove(ctx, up.ID)
		fx.vol.Mkdir(p)
		fx.vol.Stat(p)
		fx.vol.ReadDir(p)
		fx.vol.Rename(p, "renamed-by-fuzz")
		fx.vol.Rename("renamed-by-fuzz", p)

		if placeErr == nil {
			if _, err := names.CleanPath(p); err != nil {
				t.Fatalf("a path that fails validation was written: %q", p)
			}
		}
		// Nothing outside volumes/1/files except the fixed layout.
		filepath.WalkDir(fx.dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			rel, _ := filepath.Rel(fx.dir, path)
			switch {
			case strings.HasPrefix(path, inside), strings.HasPrefix(rel, "nook.db"):
			case rel == "volumes/sentinel.txt", rel == "volumes/2/files/secret.txt":
			default:
				t.Fatalf("path %q made a file appear outside the volume: %s", p, rel)
			}
			return nil
		})
		if b, _ := os.ReadFile(filepath.Join(fx.dir, "volumes/2/files/secret.txt")); string(b) != "secret" {
			t.Fatalf("path %q changed another volume's file", p)
		}
		if b, _ := os.ReadFile(filepath.Join(fx.dir, "volumes", "sentinel.txt")); string(b) != "sentinel" {
			t.Fatalf("path %q changed a file outside the volume", p)
		}
	})
}
