package server

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type trashList struct {
	Items []struct {
		ID, Name, OriginalPath, DeletedBy string
		IsDir                             bool
		ByDevice                          bool
		Size, DeletedAt, ExpiresAt        int64
	}
	Size int64
	Days int
}

func (c *client) trash(vol string) trashList {
	c.t.Helper()
	var l trashList
	r := c.do("GET", "/api/trash"+q("vol", vol), nil)
	if r.Code != 200 {
		c.t.Fatalf("trash list = %d %s", r.Code, r.Body)
	}
	r.decode(c.t, &l)
	return l
}

func (c *client) del(vol string, paths ...string) {
	c.t.Helper()
	if r := c.do("POST", "/api/files/delete", map[string]any{"vol": vol, "paths": paths}); r.Code != 200 {
		c.t.Fatalf("delete %v = %d %s", paths, r.Code, r.Body)
	}
}

func (c *client) trashID(vol, original string) string {
	c.t.Helper()
	for _, it := range c.trash(vol).Items {
		if it.OriginalPath == original {
			return it.ID
		}
	}
	c.t.Fatalf("%q is not in the trash", original)
	return ""
}

func (c *client) restore(vol string, ids ...string) response {
	return c.do("POST", "/api/trash/restore", map[string]any{"vol": vol, "ids": ids})
}

func trashFiles(t *testing.T, a *App) int {
	t.Helper()
	m, _ := filepath.Glob(filepath.Join(a.cfg.DataDir, "volumes", "*", "trash", "*"))
	return len(m)
}

func TestTrashListAndRestore(t *testing.T) {
	a := newTestApp(t)
	mustCreateUser(t, a, "alice", false, false)
	c := loggedIn(t, a, "alice")
	c.mustUpload("me", "Docs/report.txt", "the report")
	c.mustUpload("me", "Docs/sub/deep.txt", "deep")
	c.mustUpload("me", "photo.jpg", "jpeg")

	c.del("me", "Docs", "photo.jpg")
	l := c.trash("me")
	if len(l.Items) != 2 || l.Days != 30 || l.Size != int64(len("the report")+len("deep")+len("jpeg")) {
		t.Fatalf("trash = %+v", l)
	}
	for _, it := range l.Items {
		if it.DeletedBy != "alice" || it.ExpiresAt != it.DeletedAt+30*86400 {
			t.Errorf("item %+v", it)
		}
		if it.OriginalPath == "Docs" && (!it.IsDir || it.Name != "Docs" || it.Size != 14) {
			t.Errorf("folder item %+v", it)
		}
	}

	// Restore the folder: the whole subtree is back, on disk and in the index.
	var out struct{ Restored []string }
	r := c.restore("me", c.trashID("me", "Docs"))
	r.decode(t, &out)
	if r.Code != 200 || len(out.Restored) != 1 || out.Restored[0] != "Docs" {
		t.Fatalf("restore = %d %s", r.Code, r.Body)
	}
	if got := c.names("me", "Docs"); got != "sub/ report.txt" {
		t.Errorf("restored folder lists %q", got)
	}
	if got := c.download("me", "Docs/sub/deep.txt").Body.String(); got != "deep" {
		t.Errorf("restored content = %q", got)
	}
	// Hashes came back with the files (reused from the tombstones).
	if n := count(t, a, "SELECT count(*) FROM entries WHERE deleted = 0 AND is_dir = 0 AND length(sha256) = 64"); n != 2 {
		t.Errorf("%d restored files have a hash, want 2", n)
	}
	if len(c.trash("me").Items) != 1 {
		t.Error("restored item still listed in the trash")
	}

	// The original name is taken: the item comes back as "name (restored).ext".
	c.mustUpload("me", "photo.jpg", "a newer photo")
	c.restore("me", c.trashID("me", "photo.jpg")).decode(t, &out)
	if out.Restored[0] != "photo (restored).jpg" {
		t.Errorf("restored as %q", out.Restored[0])
	}
	if c.download("me", "photo.jpg").Body.String() != "a newer photo" || c.download("me", "photo (restored).jpg").Body.String() != "jpeg" {
		t.Error("restore overwrote the newer file")
	}
	// And again: (restored 2).
	c.del("me", "photo.jpg")
	c.mustUpload("me", "photo.jpg", "third")
	c.restore("me", c.trashID("me", "photo.jpg")).decode(t, &out)
	if out.Restored[0] != "photo (restored 2).jpg" {
		t.Errorf("second conflict restored as %q", out.Restored[0])
	}
	// A case-only variant counts as taken too.
	c.mustUpload("me", "Notes.txt", "one")
	c.del("me", "Notes.txt")
	c.mustUpload("me", "NOTES.TXT", "two")
	c.restore("me", c.trashID("me", "Notes.txt")).decode(t, &out)
	if out.Restored[0] != "Notes (restored).txt" {
		t.Errorf("case-variant conflict restored as %q", out.Restored[0])
	}

	// Missing parents are recreated.
	c.del("me", "Docs/sub/deep.txt")
	c.del("me", "Docs")
	c.restore("me", c.trashID("me", "Docs/sub/deep.txt")).decode(t, &out)
	if out.Restored[0] != "Docs/sub/deep.txt" || c.names("me", "Docs/sub") != "deep.txt" {
		t.Errorf("restore into a deleted folder: %v, listing %q", out.Restored, c.names("me", "Docs/sub"))
	}
	// A parent that is now a file blocks the restore, and nothing is lost.
	c.mustUpload("me", "Box/item.txt", "item")
	c.del("me", "Box/item.txt")
	c.del("me", "Box")
	c.mustUpload("me", "Box", "now a file")
	id := c.trashID("me", "Box/item.txt")
	if r := c.restore("me", id); r.Code != 409 || r.errorCode() != "cannot_restore" {
		t.Errorf("restore below a file = %d %s", r.Code, r.errorCode())
	}
	if c.trashID("me", "Box/item.txt") != id {
		t.Error("the item that could not be restored left the trash")
	}

	if r := c.restore("me", "AAAAAAAAAAAAAAAAAAAAAA"); r.Code != 404 {
		t.Errorf("restore of an unknown id = %d", r.Code)
	}
	if r := c.restore("me", "../../../etc/passwd"); r.Code != 404 {
		t.Errorf("restore of a path-shaped id = %d", r.Code)
	}
	if r := c.restore("me"); r.Code != 400 {
		t.Errorf("restore of nothing = %d", r.Code)
	}
	if n := count(t, a, "SELECT count(*) - count(DISTINCT seq) FROM entries"); n != 0 {
		t.Errorf("%d entries share a sequence number", n)
	}
}

func TestTrashDeleteEmptyAndPurge(t *testing.T) {
	a := newTestApp(t)
	mustCreateUser(t, a, "alice", false, false)
	mustCreateUser(t, a, "bob", false, false)
	c, bob := loggedIn(t, a, "alice"), loggedIn(t, a, "bob")
	for _, name := range []string{"a.txt", "b.txt", "c.txt", "d.txt"} {
		c.mustUpload("me", name, "content of "+name)
	}
	bob.mustUpload("me", "bobs.txt", "bob")
	bob.del("me", "bobs.txt")
	c.del("me", "a.txt")
	c.del("me", "b.txt")
	if trashFiles(t, a) != 3 {
		t.Fatalf("%d items on disk in trash, want 3", trashFiles(t, a))
	}

	// One user cannot touch another's trash, even knowing the ID.
	bobID := bob.trashID("me", "bobs.txt")
	if r := c.restore("me", bobID); r.Code != 404 {
		t.Errorf("restoring another user's item = %d", r.Code)
	}
	var out struct{ Deleted int }
	c.do("POST", "/api/trash/delete", map[string]any{"vol": "me", "ids": []string{bobID}}).decode(t, &out)
	if out.Deleted != 0 || len(bob.trash("me").Items) != 1 || trashFiles(t, a) != 3 {
		t.Errorf("deleting another user's item: deleted=%d", out.Deleted)
	}

	// Delete for good: gone from the list, from disk, and from usage.
	c.do("POST", "/api/trash/delete", map[string]any{"vol": "me", "ids": []string{c.trashID("me", "a.txt")}}).decode(t, &out)
	if out.Deleted != 1 || len(c.trash("me").Items) != 1 || trashFiles(t, a) != 2 {
		t.Errorf("after delete: deleted=%d items=%d disk=%d", out.Deleted, len(c.trash("me").Items), trashFiles(t, a))
	}
	var usage struct{ Used, TrashUsed int64 }
	c.do("GET", "/api/me/usage", nil).decode(t, &usage)
	if usage.TrashUsed != int64(len("content of b.txt")) {
		t.Errorf("trash usage = %d", usage.TrashUsed)
	}

	// Purge after 30 days, not before; other items stay.
	now := time.Now()
	a.trash.SetClock(func() time.Time { return now })
	a.db.W.Exec("UPDATE trash SET deleted_at = ? WHERE original_path = 'b.txt'", now.Add(-29*24*time.Hour).Unix())
	if err := a.trash.PurgeExpired(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(c.trash("me").Items) != 1 {
		t.Error("purged an item younger than 30 days")
	}
	now = now.Add(25 * time.Hour)
	if err := a.trash.PurgeExpired(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(c.trash("me").Items) != 0 || len(bob.trash("me").Items) != 1 || trashFiles(t, a) != 1 {
		t.Errorf("after purge: alice=%d bob=%d disk=%d", len(c.trash("me").Items), len(bob.trash("me").Items), trashFiles(t, a))
	}

	// Empty.
	c.del("me", "c.txt")
	c.del("me", "d.txt")
	c.do("POST", "/api/trash/empty", map[string]string{"vol": "me"}).decode(t, &out)
	if out.Deleted != 2 || len(c.trash("me").Items) != 0 || len(bob.trash("me").Items) != 1 {
		t.Errorf("empty: deleted=%d", out.Deleted)
	}
	// Emptying frees quota.
	c.do("GET", "/api/me/usage", nil).decode(t, &usage)
	if usage.Used != 0 || usage.TrashUsed != 0 {
		t.Errorf("usage after empty = %+v", usage)
	}
}

func TestSearch(t *testing.T) {
	a := newTestApp(t)
	mustCreateUser(t, a, "alice", false, false)
	mustCreateUser(t, a, "bob", false, false)
	c, bob := loggedIn(t, a, "alice"), loggedIn(t, a, "bob")
	res, _ := a.db.W.Exec("INSERT INTO volumes(kind, name, created_at) VALUES ('space', 'Family', 0)")
	spaceID, _ := res.LastInsertId()
	space := fmt.Sprint(spaceID)
	a.db.W.Exec("INSERT INTO space_members(volume_id, user_id, can_write) SELECT ?, id, 1 FROM users WHERE username = 'alice'", spaceID)

	c.mustUpload("me", "Reports/Annual Report 2025.pdf", "x")
	c.mustUpload("me", "Reports/notes.txt", "x")
	c.mustUpload("me", "report-draft.txt", "x")
	c.mustUpload("me", "100%_done.txt", "x")
	c.mustUpload("me", "École/été.txt", "x")
	c.mustUpload("me", "gone/report-old.txt", "x")
	c.del("me", "gone")
	c.mustUpload(space, "shared report.txt", "x")
	bob.mustUpload("me", "bobs secret report.txt", "x")

	type result struct{ Vol, VolName, Path, Name string }
	search := func(cl *client, query string) ([]string, bool) {
		var out struct {
			Results   []result
			Truncated bool
		}
		r := cl.do("GET", "/api/search"+q("q", query), nil)
		if r.Code != 200 {
			t.Fatalf("search %q = %d %s", query, r.Code, r.Body)
		}
		r.decode(t, &out)
		var got []string
		for _, x := range out.Results {
			got = append(got, x.Vol+":"+x.Path)
		}
		return got, out.Truncated
	}
	check := func(query, want string) {
		t.Helper()
		got, _ := search(c, query)
		if strings.Join(got, " | ") != want {
			t.Errorf("search %q:\n got %s\nwant %s", query, strings.Join(got, " | "), want)
		}
	}
	// Case-insensitive, by name only (notes.txt is inside "Reports" but does not match),
	// own volume and spaces, never another user's files, never the trash.
	check("REPORT", "me:report-draft.txt | me:Reports | me:Reports/Annual Report 2025.pdf | "+space+":shared report.txt")
	check("notes", "me:Reports/notes.txt")
	check("ÉTÉ", "me:École/été.txt")
	check("e\u0301cole", "me:École") // decomposed input
	// % and _ are ordinary characters, not wildcards.
	check("100%", "me:100%_done.txt")
	check("%", "me:100%_done.txt")
	check("_", "me:100%_done.txt")
	check("nothing-like-this", "")
	if got, _ := search(bob, "report"); len(got) != 1 || got[0] != "me:bobs secret report.txt" {
		t.Errorf("bob's search = %v", got)
	}
	for _, bad := range []string{"", "   ", strings.Repeat("x", 201)} {
		if r := c.do("GET", "/api/search"+q("q", bad), nil); r.Code != 400 {
			t.Errorf("search %q = %d, want 400", bad, r.Code)
		}
	}
	if r := newClient(t, a).do("GET", "/api/search"+q("q", "report"), nil); r.Code != 401 {
		t.Errorf("anonymous search = %d", r.Code)
	}

	// At most 200 matches, and the response says when there were more.
	a.db.W.Exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 250)
		INSERT INTO entries(volume_id, path, path_fold, parent, is_dir, size, mtime, sha256, seq, deleted)
		SELECT (SELECT volume_id FROM users WHERE username = 'alice'), 'bulk-' || i || '.dat', 'bulk-' || i || '.dat', '', 0, 1, 0, '', 100000 + i, 0 FROM n`)
	if got, truncated := search(c, "bulk-"); len(got) != 200 || !truncated {
		t.Errorf("bulk search: %d results, truncated=%v", len(got), truncated)
	}
}

func TestReconcile(t *testing.T) {
	a := newTestApp(t)
	mustCreateUser(t, a, "alice", false, false)
	c := loggedIn(t, a, "alice")
	c.mustUpload("me", "keep.txt", "keep")
	c.mustUpload("me", "change.txt", "before")
	c.mustUpload("me", "vanish.txt", "bye")
	c.mustUpload("me", "Dir/inner.txt", "inner")
	c.mustUpload("me", "swap", "a file that becomes a folder")

	var volID int64
	a.db.R.QueryRow("SELECT volume_id FROM users WHERE username = 'alice'").Scan(&volID)
	root := filepath.Join(a.cfg.DataDir, "volumes", fmt.Sprint(volID), "files")
	var keepSeq int64
	a.db.R.QueryRow("SELECT seq FROM entries WHERE path = 'keep.txt'").Scan(&keepSeq)

	// Out-of-band changes, as a restored backup or a manual copy would make.
	write := func(rel, content string) {
		p := filepath.Join(root, rel)
		os.MkdirAll(filepath.Dir(p), 0o700)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("added.txt", "added by hand")
	write("New/deep/file.txt", "deep")
	write("change.txt", "after, and longer")
	os.Remove(filepath.Join(root, "vanish.txt"))
	os.RemoveAll(filepath.Join(root, "Dir"))
	os.Remove(filepath.Join(root, "swap"))
	write("swap/child.txt", "child")
	write("KEEP.TXT", "case twin of an indexed file")
	write("bad:name.txt", "invalid name")
	os.Symlink("/etc/passwd", filepath.Join(root, "link"))
	before := snapshot(t, a.cfg.DataDir)

	if err := a.Rescan(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := c.names("me", ""); got != "New/ swap/ added.txt change.txt keep.txt" {
		t.Errorf("after rescan the root lists %q", got)
	}
	if got := c.names("me", "New/deep"); got != "file.txt" {
		t.Errorf("New/deep lists %q", got)
	}
	if got := c.names("me", "swap"); got != "child.txt" {
		t.Errorf("swap lists %q", got)
	}
	if _, code := c.list("me", "Dir"); code != 404 {
		t.Errorf("removed folder still listed: %d", code)
	}
	// Changed and added files have the right hash and size.
	for name, content := range map[string]string{"change.txt": "after, and longer", "added.txt": "added by hand"} {
		var sha string
		var size int64
		a.db.R.QueryRow("SELECT sha256, size FROM entries WHERE path = ? AND deleted = 0", name).Scan(&sha, &size)
		if size != int64(len(content)) || sha == "" || sha != shaOf(content) {
			t.Errorf("%s indexed with size %d sha %q", name, size, sha)
		}
	}
	// Removed things are tombstones (sync clients must hear about them), not erased rows.
	if n := count(t, a, "SELECT count(*) FROM entries WHERE deleted = 1 AND path IN ('vanish.txt', 'Dir', 'Dir/inner.txt')"); n != 3 {
		t.Errorf("%d tombstones, want 3", n)
	}
	// Untouched files are left alone: no new sequence number, no needless sync traffic.
	var seq int64
	a.db.R.QueryRow("SELECT seq FROM entries WHERE path = 'keep.txt'").Scan(&seq)
	if seq != keepSeq {
		t.Error("an unchanged file got a new sequence number")
	}
	if n := count(t, a, "SELECT count(*) - count(DISTINCT seq) FROM entries"); n != 0 {
		t.Errorf("%d entries share a sequence number", n)
	}
	// The scan only reads: the disk is exactly as it was.
	if after := snapshot(t, a.cfg.DataDir); after != before {
		t.Error("the reconciliation scan changed files on disk")
	}
	// Search and usage see the repaired index.
	var usage struct{ Used int64 }
	c.do("GET", "/api/me/usage", nil).decode(t, &usage)
	if want := int64(len("keep") + len("after, and longer") + len("added by hand") + len("deep") + len("child")); usage.Used != want {
		t.Errorf("usage = %d, want %d", usage.Used, want)
	}

	// A second scan finds nothing to do.
	var maxSeq, again int64
	a.db.R.QueryRow("SELECT max(seq) FROM entries").Scan(&maxSeq)
	if err := a.Rescan(context.Background()); err != nil {
		t.Fatal(err)
	}
	a.db.R.QueryRow("SELECT max(seq) FROM entries").Scan(&again)
	if again != maxSeq {
		t.Error("a second scan changed the index again")
	}
}
