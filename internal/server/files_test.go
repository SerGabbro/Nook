package server

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// raw sends a request with an arbitrary body and headers.
func (c *client) raw(method, path string, body []byte, hdr map[string]string) response {
	c.t.Helper()
	r := httptest.NewRequest(method, path, bytes.NewReader(body))
	r.RemoteAddr = c.remote
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	for k, v := range c.cookies {
		r.AddCookie(&http.Cookie{Name: k, Value: v})
	}
	w := httptest.NewRecorder()
	c.h.ServeHTTP(w, r)
	return response{w}
}

func q(pairs ...string) string {
	v := url.Values{}
	for i := 0; i < len(pairs); i += 2 {
		v.Add(pairs[i], pairs[i+1])
	}
	return "?" + v.Encode()
}

// upload runs the whole protocol (create, one chunk, commit) and returns the commit response.
func (c *client) upload(vol, path, content string, overwrite bool) response {
	c.t.Helper()
	var created struct{ ID string }
	r := c.do("POST", "/api/uploads", map[string]any{"size": len(content), "vol": vol, "path": path})
	if r.Code != 201 {
		return r
	}
	r.decode(c.t, &created)
	if len(content) > 0 {
		if r := c.raw("PUT", "/api/uploads/"+created.ID, []byte(content), map[string]string{"Upload-Offset": "0"}); r.Code != 200 {
			return r
		}
	}
	return c.do("POST", "/api/files/commit", map[string]any{"uploadId": created.ID, "vol": vol, "path": path, "overwrite": overwrite})
}

func (c *client) mustUpload(vol, path, content string) {
	c.t.Helper()
	if r := c.upload(vol, path, content, false); r.Code != 201 {
		c.t.Fatalf("upload %s = %d %s", path, r.Code, r.Body)
	}
}

type listing struct {
	Path     string
	CanWrite bool
	Entries  []struct {
		Name  string
		Path  string
		IsDir bool
		Size  int64
		Mtime int64
	}
}

func (c *client) list(vol, path string) (listing, int) {
	c.t.Helper()
	var l listing
	r := c.do("GET", "/api/files"+q("vol", vol, "path", path), nil)
	if r.Code == 200 {
		r.decode(c.t, &l)
	}
	return l, r.Code
}

func (c *client) names(vol, path string) string {
	c.t.Helper()
	l, code := c.list(vol, path)
	if code != 200 {
		return fmt.Sprint("status ", code)
	}
	var out []string
	for _, e := range l.Entries {
		n := e.Name
		if e.IsDir {
			n += "/"
		}
		out = append(out, n)
	}
	return strings.Join(out, " ")
}

func (c *client) download(vol, path string) response {
	return c.do("GET", "/api/files/download"+q("vol", vol, "path", path), nil)
}

func loggedIn(t *testing.T, a *App, name string) *client {
	t.Helper()
	c := newClient(t, a)
	if r := c.login(name, goodPassword); r.Code != 200 {
		t.Fatalf("login %s = %d", name, r.Code)
	}
	return c
}

func TestCloudBasics(t *testing.T) {
	a := newTestApp(t)
	mustCreateUser(t, a, "alice", false, false)
	c := loggedIn(t, a, "alice")

	if got := c.names("me", ""); got != "" {
		t.Fatalf("new volume lists %q", got)
	}
	// mkdir (with parents), conflict on repeat.
	if r := c.do("POST", "/api/files/mkdir", map[string]string{"vol": "me", "path": "Docs/2026/Taxes"}); r.Code != 201 {
		t.Fatalf("mkdir = %d %s", r.Code, r.Body)
	}
	if r := c.do("POST", "/api/files/mkdir", map[string]string{"vol": "me", "path": "Docs/2026"}); r.Code != 409 || r.errorCode() != "exists" {
		t.Errorf("mkdir existing = %d %s", r.Code, r.errorCode())
	}
	c.mustUpload("me", "Docs/report.txt", "hello world")
	c.mustUpload("me", "zeta.bin", "zzz")
	c.mustUpload("me", "Alpha.txt", "a")
	c.mustUpload("me", "new/deep/folder/file.txt", "deep") // parents are created on commit
	c.mustUpload("me", "empty.txt", "")

	// Folders first, then names ignoring case.
	if got := c.names("me", ""); got != "Docs/ new/ Alpha.txt empty.txt zeta.bin" {
		t.Errorf("root listing = %q", got)
	}
	if got := c.names("me", "Docs"); got != "2026/ report.txt" {
		t.Errorf("Docs listing = %q", got)
	}
	l, _ := c.list("me", "Docs")
	if e := l.Entries[1]; e.Size != 11 || e.Path != "Docs/report.txt" || e.Mtime == 0 || !l.CanWrite {
		t.Errorf("entry = %+v", e)
	}
	if _, code := c.list("me", "nope"); code != 404 {
		t.Errorf("listing a missing folder = %d", code)
	}
	if _, code := c.list("me", "zeta.bin"); code != 404 {
		t.Errorf("listing a file = %d", code)
	}

	// The index knows the content hash.
	var sha string
	a.db.R.QueryRow("SELECT sha256 FROM entries WHERE path = 'Docs/report.txt' AND deleted = 0").Scan(&sha)
	sum := sha256.Sum256([]byte("hello world"))
	if sha != hex.EncodeToString(sum[:]) {
		t.Errorf("indexed sha = %q", sha)
	}

	// Download, with Range.
	r := c.download("me", "Docs/report.txt")
	if r.Code != 200 || r.Body.String() != "hello world" {
		t.Fatalf("download = %d %q", r.Code, r.Body)
	}
	rr := c.raw("GET", "/api/files/download"+q("vol", "me", "path", "Docs/report.txt"), nil, map[string]string{"Range": "bytes=6-10"})
	if rr.Code != 206 || rr.Body.String() != "world" {
		t.Errorf("range download = %d %q", rr.Code, rr.Body)
	}
	if r := c.download("me", "Docs"); r.Code != 409 {
		t.Errorf("download of a folder = %d", r.Code)
	}
	if r := c.download("me", "missing.txt"); r.Code != 404 {
		t.Errorf("download of a missing file = %d", r.Code)
	}

	// Overwrite needs to be asked for.
	if r := c.upload("me", "Docs/report.txt", "v2", false); r.Code != 409 || r.errorCode() != "exists" {
		t.Errorf("upload over existing = %d %s", r.Code, r.errorCode())
	}
	if r := c.upload("me", "Docs/report.txt", "version two", true); r.Code != 201 {
		t.Errorf("overwrite = %d %s", r.Code, r.Body)
	}
	if got := c.download("me", "Docs/report.txt").Body.String(); got != "version two" {
		t.Errorf("after overwrite = %q", got)
	}
	if r := c.upload("me", "Docs", "x", true); r.Code != 409 {
		t.Errorf("upload over a folder = %d", r.Code)
	}
	if r := c.upload("me", "zeta.bin/child.txt", "x", false); r.Code != 409 || r.errorCode() != "not_a_folder" {
		t.Errorf("upload below a file = %d %s", r.Code, r.errorCode())
	}

	// Usage counts live bytes.
	var usage struct{ Used, TrashUsed int64 }
	c.do("GET", "/api/me/usage", nil).decode(t, &usage)
	if usage.Used != int64(len("version two")+3+1+4) || usage.TrashUsed != 0 {
		t.Errorf("usage = %+v", usage)
	}
	var vols struct {
		Volumes []struct {
			ID, Name, Kind string
			CanWrite       bool
		}
	}
	c.do("GET", "/api/volumes", nil).decode(t, &vols)
	if len(vols.Volumes) != 1 || vols.Volumes[0].ID != "me" || vols.Volumes[0].Kind != "user" || !vols.Volumes[0].CanWrite {
		t.Errorf("volumes = %+v", vols)
	}
}

func TestCaseInsensitiveCollisions(t *testing.T) {
	a := newTestApp(t)
	mustCreateUser(t, a, "alice", false, false)
	c := loggedIn(t, a, "alice")
	c.mustUpload("me", "Photos/Cat.jpg", "meow")

	if r := c.upload("me", "Photos/cat.JPG", "x", true); r.Code != 409 {
		t.Errorf("upload differing only in case = %d", r.Code)
	}
	if r := c.upload("me", "photos/dog.jpg", "x", false); r.Code != 409 {
		t.Errorf("upload into a folder spelled in another case = %d", r.Code)
	}
	if r := c.do("POST", "/api/files/mkdir", map[string]string{"vol": "me", "path": "PHOTOS"}); r.Code != 409 {
		t.Errorf("mkdir differing only in case = %d", r.Code)
	}
	if r := c.upload("me", "École.txt", "x", false); r.Code != 201 {
		t.Fatal("upload École.txt")
	}
	// Decomposed and upper-case spellings of the same name collide.
	if r := c.upload("me", "ÉCOLE.TXT", "x", false); r.Code != 409 {
		t.Errorf("upload of a decomposed, upper-case variant = %d", r.Code)
	}
	// Renaming a file to another capitalization of itself is fine…
	if r := c.do("POST", "/api/files/move", map[string]string{"vol": "me", "from": "Photos/Cat.jpg", "to": "Photos/cat.jpg"}); r.Code != 200 {
		t.Errorf("case-only rename = %d %s", r.Code, r.Body)
	}
	if got := c.names("me", "Photos"); got != "cat.jpg" {
		t.Errorf("after case-only rename: %q", got)
	}
	// …but not onto a different file.
	c.mustUpload("me", "Photos/dog.jpg", "woof")
	if r := c.do("POST", "/api/files/move", map[string]string{"vol": "me", "from": "Photos/dog.jpg", "to": "Photos/CAT.JPG"}); r.Code != 409 {
		t.Errorf("rename onto a case variant of another file = %d", r.Code)
	}
}

func TestMoveAndDelete(t *testing.T) {
	a := newTestApp(t)
	mustCreateUser(t, a, "alice", false, false)
	c := loggedIn(t, a, "alice")
	c.mustUpload("me", "A/one.txt", "1")
	c.mustUpload("me", "A/sub/two.txt", "22")
	c.mustUpload("me", "B/keep.txt", "333")
	move := func(from, to string) response {
		return c.do("POST", "/api/files/move", map[string]string{"vol": "me", "from": from, "to": to})
	}

	if r := move("A", "A/sub/A"); r.Code != 400 {
		t.Errorf("move into itself = %d", r.Code)
	}
	if r := move("A", "B"); r.Code != 409 {
		t.Errorf("move onto existing = %d", r.Code)
	}
	if r := move("A", "missing/A"); r.Code != 404 {
		t.Errorf("move into a missing folder = %d", r.Code)
	}
	if r := move("nope", "x"); r.Code != 404 {
		t.Errorf("move of a missing source = %d", r.Code)
	}
	if r := move("A/one.txt", "B/keep.txt/x"); r.Code != 409 {
		t.Errorf("move below a file = %d", r.Code)
	}
	// Move a whole folder; descendants follow, on disk and in the index.
	if r := move("A", "B/Moved"); r.Code != 200 {
		t.Fatalf("move = %d %s", r.Code, r.Body)
	}
	if got := c.names("me", ""); got != "B/" {
		t.Errorf("root after move = %q", got)
	}
	if got := c.names("me", "B/Moved/sub"); got != "two.txt" {
		t.Errorf("moved subtree = %q", got)
	}
	if got := c.download("me", "B/Moved/sub/two.txt").Body.String(); got != "22" {
		t.Errorf("content after move = %q", got)
	}
	// Sync clients see a rename as tombstones plus new rows, each with its own seq.
	if n := count(t, a, "SELECT count(*) FROM entries WHERE deleted = 1 AND path LIKE 'A%'"); n != 4 {
		t.Errorf("%d tombstones for the old paths, want 4", n)
	}
	if n := count(t, a, "SELECT count(*) - count(DISTINCT seq) FROM entries"); n != 0 {
		t.Errorf("%d entries share a sequence number", n)
	}
	if n := count(t, a, "SELECT (SELECT seq FROM volumes WHERE kind = 'user') - (SELECT max(seq) FROM entries)"); n != 0 {
		t.Errorf("volume seq is %d ahead of/behind the newest entry", n)
	}

	// Delete goes to the trash: nothing is erased from disk.
	del := func(paths ...string) response {
		return c.do("POST", "/api/files/delete", map[string]any{"vol": "me", "paths": paths})
	}
	if r := del("nope"); r.Code != 404 {
		t.Errorf("delete missing = %d", r.Code)
	}
	if r := del(); r.Code != 400 {
		t.Errorf("delete nothing = %d", r.Code)
	}
	// A folder together with its own child: one trash item, no error.
	var out struct{ Deleted int }
	del("B/Moved/sub/two.txt", "B/Moved").decode(t, &out)
	if out.Deleted != 1 {
		t.Errorf("deleted = %d, want 1", out.Deleted)
	}
	if got := c.names("me", "B"); got != "keep.txt" {
		t.Errorf("after delete = %q", got)
	}
	if r := c.download("me", "B/Moved/one.txt"); r.Code != 404 {
		t.Errorf("deleted file still downloads: %d", r.Code)
	}
	var trashID, original string
	var size int64
	var isDir bool
	a.db.R.QueryRow("SELECT id, original_path, size, is_dir FROM trash").Scan(&trashID, &original, &size, &isDir)
	if original != "B/Moved" || size != 3 || !isDir {
		t.Errorf("trash row: %q %d %v", original, size, isDir)
	}
	matches, _ := filepath.Glob(filepath.Join(a.cfg.DataDir, "volumes", "*", "trash", trashID, "sub", "two.txt"))
	if len(matches) != 1 {
		t.Fatalf("trashed file not found on disk under trash/%s", trashID)
	}
	if b, _ := os.ReadFile(matches[0]); string(b) != "22" {
		t.Errorf("trashed content = %q", b)
	}
	// Trash still counts toward usage.
	var usage struct{ Used, TrashUsed int64 }
	c.do("GET", "/api/me/usage", nil).decode(t, &usage)
	if usage.Used != 3 || usage.TrashUsed != 3 {
		t.Errorf("usage = %+v", usage)
	}
	// The name is free again.
	c.mustUpload("me", "B/Moved", "now a file")
}

func TestResumableUploadOverHTTP(t *testing.T) {
	a := newTestApp(t)
	mustCreateUser(t, a, "alice", false, false)
	c := loggedIn(t, a, "alice")
	content := strings.Repeat("0123456789", 10)

	var up struct {
		ID        string
		ChunkSize int
	}
	c.do("POST", "/api/uploads", map[string]any{"size": len(content)}).decode(t, &up)
	if up.ID == "" || up.ChunkSize <= 0 {
		t.Fatalf("create = %+v", up)
	}
	put := func(offset string, body string) response {
		return c.raw("PUT", "/api/uploads/"+up.ID, []byte(body), map[string]string{"Upload-Offset": offset})
	}
	if r := put("0", content[:30]); r.Code != 200 || r.Header().Get("Upload-Offset") != "30" {
		t.Fatalf("first chunk = %d, offset %q", r.Code, r.Header().Get("Upload-Offset"))
	}
	// Wrong offset: 409 and the real position, so the client can resume.
	r := put("10", "xxxx")
	var body struct{ Offset int }
	r.decode(t, &body)
	if r.Code != 409 || r.errorCode() != "wrong_offset" || body.Offset != 30 || r.Header().Get("Upload-Offset") != "30" {
		t.Errorf("wrong offset = %d %s", r.Code, r.Body)
	}
	if r := put("", "x"); r.Code != 400 {
		t.Errorf("missing Upload-Offset = %d", r.Code)
	}
	// HEAD tells where to resume.
	h := c.raw("HEAD", "/api/uploads/"+up.ID, nil, nil)
	if h.Code != 204 || h.Header().Get("Upload-Offset") != "30" || h.Header().Get("Upload-Length") != "100" {
		t.Errorf("HEAD = %d %v", h.Code, h.Header())
	}
	// Committing early is refused.
	commit := map[string]any{"uploadId": up.ID, "vol": "me", "path": "big.txt"}
	if r := c.do("POST", "/api/files/commit", commit); r.Code != 409 || r.errorCode() != "upload_incomplete" {
		t.Errorf("early commit = %d %s", r.Code, r.errorCode())
	}
	if r := put("30", content[30:]+"overflow"); r.Code != 413 {
		t.Errorf("more bytes than announced = %d", r.Code)
	}
	if r := put("30", content[30:]); r.Code != 200 {
		t.Fatalf("last chunk = %d %s", r.Code, r.Body)
	}
	if r := c.do("POST", "/api/files/commit", commit); r.Code != 201 {
		t.Fatalf("commit = %d %s", r.Code, r.Body)
	}
	if got := c.download("me", "big.txt").Body.String(); got != content {
		t.Error("content differs after a chunked upload")
	}
	// The session is consumed: no second commit, nothing left in tmp/.
	if r := c.do("POST", "/api/files/commit", map[string]any{"uploadId": up.ID, "vol": "me", "path": "again.txt"}); r.Code != 404 {
		t.Errorf("second commit = %d", r.Code)
	}
	if left, _ := os.ReadDir(filepath.Join(a.cfg.DataDir, "tmp")); len(left) != 0 {
		t.Errorf("%d files left in tmp/", len(left))
	}

	// Cancel removes the temporary file.
	c.do("POST", "/api/uploads", map[string]any{"size": 5}).decode(t, &up)
	if r := c.do("DELETE", "/api/uploads/"+up.ID, nil); r.Code != 204 {
		t.Errorf("cancel = %d", r.Code)
	}
	if r := c.raw("HEAD", "/api/uploads/"+up.ID, nil, nil); r.Code != 404 {
		t.Errorf("HEAD after cancel = %d", r.Code)
	}

	// Chunks are capped at 16 MiB.
	c.do("POST", "/api/uploads", map[string]any{"size": 17 << 20}).decode(t, &up)
	if r := c.raw("PUT", "/api/uploads/"+up.ID, make([]byte, 16<<20+1), map[string]string{"Upload-Offset": "0"}); r.Code != 413 {
		t.Errorf("17 MiB chunk = %d, want 413", r.Code)
	}
}

func TestQuota(t *testing.T) {
	a := newTestApp(t)
	mustCreateUser(t, a, "alice", false, false)
	c := loggedIn(t, a, "alice")
	a.db.W.Exec("UPDATE volumes SET quota_bytes = 100")

	c.mustUpload("me", "sixty.bin", strings.Repeat("a", 60))
	// Refused up front, before any byte is sent.
	if r := c.do("POST", "/api/uploads", map[string]any{"size": 41}); r.Code != 413 || r.errorCode() != "quota_exceeded" {
		t.Errorf("create over quota = %d %s", r.Code, r.errorCode())
	}
	c.mustUpload("me", "forty.bin", strings.Repeat("b", 40)) // exactly full

	// And at finish: two uploads that each fit when started.
	a.db.W.Exec("UPDATE volumes SET quota_bytes = 150")
	var u1, u2 struct{ ID string }
	c.do("POST", "/api/uploads", map[string]any{"size": 40}).decode(t, &u1)
	c.do("POST", "/api/uploads", map[string]any{"size": 40}).decode(t, &u2)
	for _, id := range []string{u1.ID, u2.ID} {
		c.raw("PUT", "/api/uploads/"+id, []byte(strings.Repeat("c", 40)), map[string]string{"Upload-Offset": "0"})
	}
	if r := c.do("POST", "/api/files/commit", map[string]any{"uploadId": u1.ID, "vol": "me", "path": "one.bin"}); r.Code != 201 {
		t.Fatalf("first commit = %d", r.Code)
	}
	if r := c.do("POST", "/api/files/commit", map[string]any{"uploadId": u2.ID, "vol": "me", "path": "two.bin"}); r.Code != 413 {
		t.Errorf("second commit over quota = %d", r.Code)
	}
	// Replacing a file only counts the difference.
	if r := c.upload("me", "sixty.bin", strings.Repeat("d", 70), true); r.Code != 201 {
		t.Errorf("overwrite within quota = %d %s", r.Code, r.Body)
	}
	// Deleting does not free space: the trash counts too.
	c.do("POST", "/api/files/delete", map[string]any{"vol": "me", "paths": []string{"forty.bin"}})
	if r := c.upload("me", "more.bin", strings.Repeat("e", 10), false); r.Code != 413 {
		t.Errorf("upload after delete (trash still counts) = %d", r.Code)
	}
	// The global per-file limit.
	if r := c.do("POST", "/api/uploads", map[string]any{"size": int64(21) << 30}); r.Code != 413 || r.errorCode() != "too_large" {
		t.Errorf("21 GiB upload = %d %s", r.Code, r.errorCode())
	}
}

func TestInvalidPathsAreRejected(t *testing.T) {
	a := newTestApp(t)
	mustCreateUser(t, a, "alice", false, false)
	mustCreateUser(t, a, "bob", false, false)
	c := loggedIn(t, a, "alice")
	loggedIn(t, a, "bob").mustUpload("me", "secret.txt", "bob's secret")
	c.mustUpload("me", "mine.txt", "mine")
	before := snapshot(t, a.cfg.DataDir)

	bad := []string{"..", "../2/files/secret.txt", "../../2/files/secret.txt", "/etc/passwd", "a/../../x", "./mine.txt", "a//b", "a/",
		"/mine.txt", `..\..\x`, "CON", "nul.txt", "bad:name", "trailing.", "trailing ", "a\x00b", "what?.txt", strings.Repeat("x", 256)}
	for _, p := range bad {
		checks := map[string]response{
			"list":      c.do("GET", "/api/files"+q("vol", "me", "path", p), nil),
			"download":  c.download("me", p),
			"zip":       c.do("GET", "/api/files/zip"+q("vol", "me", "paths", p), nil),
			"mkdir":     c.do("POST", "/api/files/mkdir", map[string]string{"vol": "me", "path": p}),
			"upload":    c.upload("me", p, "x", true),
			"move-to":   c.do("POST", "/api/files/move", map[string]string{"vol": "me", "from": "mine.txt", "to": p}),
			"move-from": c.do("POST", "/api/files/move", map[string]string{"vol": "me", "from": p, "to": "stolen.txt"}),
			"delete":    c.do("POST", "/api/files/delete", map[string]any{"vol": "me", "paths": []string{p}}),
		}
		for op, r := range checks {
			if r.Code != 400 || r.errorCode() != "invalid_name" {
				t.Errorf("%s with path %q = %d %s, want 400 invalid_name", op, p, r.Code, r.errorCode())
			}
			if strings.Contains(r.Body.String(), "bob's secret") {
				t.Fatalf("%s with path %q leaked another user's file", op, p)
			}
		}
	}
	// Uploads that failed validation leave only their temp files; nothing else changed.
	after := snapshot(t, a.cfg.DataDir)
	if before != after {
		t.Errorf("invalid paths changed the volumes:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

func shaOf(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// snapshot lists every file under volumes/ with its content.
func snapshot(t *testing.T, dataDir string) string {
	t.Helper()
	var lines []string
	filepath.Walk(filepath.Join(dataDir, "volumes"), func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(dataDir, p)
		if info.IsDir() {
			lines = append(lines, rel+"/")
		} else {
			b, _ := os.ReadFile(p)
			lines = append(lines, rel+" = "+string(b))
		}
		return nil
	})
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

func TestUserContentHeaders(t *testing.T) {
	a := newTestApp(t)
	mustCreateUser(t, a, "alice", false, false)
	c := loggedIn(t, a, "alice")
	evil := `<html><script>alert(document.cookie)</script></html>`
	for _, name := range []string{"page.html", "vector.svg", "photo.png", "doc.pdf", "notes.txt", "clip.mp4", "song.mp3", "data.xml", "app.js", "noext", "SHOUT.PNG", "weird name é.txt"} {
		c.mustUpload("me", name, evil)
	}
	const sandbox = "sandbox; default-src 'none'; img-src 'self'; media-src 'self'; style-src 'unsafe-inline'"
	cases := []struct {
		name, wantType string
		inlineOK       bool
	}{
		{"page.html", "application/octet-stream", false}, // never rendered: stored XSS
		{"vector.svg", "application/octet-stream", false},
		{"data.xml", "application/octet-stream", false},
		{"app.js", "application/octet-stream", false},
		{"noext", "application/octet-stream", false},
		{"photo.png", "image/png", true},
		{"SHOUT.PNG", "image/png", true},
		{"doc.pdf", "application/pdf", true},
		{"notes.txt", "text/plain; charset=utf-8", true},
		{"clip.mp4", "video/mp4", true},
		{"song.mp3", "audio/mpeg", true},
	}
	for _, tc := range cases {
		// Plain download: always an attachment, whatever the type.
		r := c.download("me", tc.name)
		h := r.Header()
		if r.Code != 200 || !strings.HasPrefix(h.Get("Content-Disposition"), "attachment") || h.Get("Content-Type") != "application/octet-stream" {
			t.Errorf("%s download: %d, %q, %q", tc.name, r.Code, h.Get("Content-Disposition"), h.Get("Content-Type"))
		}
		if h.Get("Content-Security-Policy") != sandbox || h.Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s download: CSP %q, nosniff %q", tc.name, h.Get("Content-Security-Policy"), h.Get("X-Content-Type-Options"))
		}
		// "Open": inline only for the allowlist.
		r = c.do("GET", "/api/files/download"+q("vol", "me", "path", tc.name, "inline", "1"), nil)
		h = r.Header()
		inline := strings.HasPrefix(h.Get("Content-Disposition"), "inline")
		if inline != tc.inlineOK || h.Get("Content-Type") != tc.wantType {
			t.Errorf("%s open: disposition %q, type %q; want inline=%v type=%q", tc.name, h.Get("Content-Disposition"), h.Get("Content-Type"), tc.inlineOK, tc.wantType)
		}
		if h.Get("Content-Security-Policy") != sandbox {
			t.Errorf("%s open: CSP %q", tc.name, h.Get("Content-Security-Policy"))
		}
	}
	// Non-ASCII file names survive in the header.
	if cd := c.download("me", "weird name é.txt").Header().Get("Content-Disposition"); !strings.Contains(cd, "filename*=utf-8''weird%20name%20%C3%A9.txt") {
		t.Errorf("Content-Disposition for a UTF-8 name: %q", cd)
	}
}

func TestZip(t *testing.T) {
	a := newTestApp(t)
	mustCreateUser(t, a, "alice", false, false)
	c := loggedIn(t, a, "alice")
	c.mustUpload("me", "Trip/day1/a.jpg", "AAAA")
	c.mustUpload("me", "Trip/day1/b.jpg", "BB")
	c.mustUpload("me", "Trip/notes é.txt", "notes")
	c.do("POST", "/api/files/mkdir", map[string]string{"vol": "me", "path": "Trip/empty"})
	c.mustUpload("me", "loose.txt", "loose")

	r := c.do("GET", "/api/files/zip"+q("vol", "me", "paths", "Trip", "paths", "loose.txt", "paths", "Trip/day1"), nil)
	if r.Code != 200 || r.Header().Get("Content-Type") != "application/zip" || !strings.Contains(r.Header().Get("Content-Disposition"), `attachment; filename=files.zip`) {
		t.Fatalf("zip = %d %v", r.Code, r.Header())
	}
	zr, err := zip.NewReader(bytes.NewReader(r.Body.Bytes()), int64(r.Body.Len()))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, f := range zr.File {
		if f.Method != zip.Store {
			t.Errorf("%s is compressed (method %d), want stored", f.Name, f.Method)
		}
		rc, _ := f.Open()
		b, _ := io.ReadAll(rc)
		rc.Close()
		if _, dup := got[f.Name]; dup {
			t.Errorf("%s appears twice", f.Name)
		}
		got[f.Name] = string(b)
	}
	want := map[string]string{"Trip/": "", "Trip/day1/": "", "Trip/day1/a.jpg": "AAAA", "Trip/day1/b.jpg": "BB", "Trip/empty/": "",
		"Trip/notes é.txt": "notes", "loose.txt": "loose", "day1/": "", "day1/a.jpg": "AAAA", "day1/b.jpg": "BB"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("zip contents:\n got %v\nwant %v", got, want)
	}

	one := c.do("GET", "/api/files/zip"+q("vol", "me", "paths", "Trip"), nil)
	if !strings.Contains(one.Header().Get("Content-Disposition"), "Trip.zip") {
		t.Errorf("single-folder zip name: %q", one.Header().Get("Content-Disposition"))
	}
	if r := c.do("GET", "/api/files/zip"+q("vol", "me", "paths", "Trip", "paths", "missing"), nil); r.Code != 404 {
		t.Errorf("zip with a missing path = %d", r.Code)
	}
	if r := c.do("GET", "/api/files/zip"+q("vol", "me"), nil); r.Code != 400 {
		t.Errorf("zip of nothing = %d", r.Code)
	}
}
