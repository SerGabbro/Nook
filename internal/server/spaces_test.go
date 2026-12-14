package server

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type spaceInfo struct {
	ID        int64
	Name      string
	Quota     *int64
	Used      int64
	TrashUsed int64
	Members   []struct {
		UserID    int64
		Username  string
		CanWrite  bool
		CanManage bool
	}
}

func (s spaceInfo) members() string {
	var out []string
	for _, m := range s.Members {
		role := "view"
		if m.CanManage {
			role = "manage"
		} else if m.CanWrite {
			role = "edit"
		}
		out = append(out, m.Username+":"+role)
	}
	return strings.Join(out, ",")
}

func (c *client) spaces() []spaceInfo {
	c.t.Helper()
	var out struct{ Spaces []spaceInfo }
	r := c.do("GET", "/api/admin/spaces", nil)
	if r.Code != 200 {
		c.t.Fatalf("list spaces = %d %s", r.Code, r.Body)
	}
	r.decode(c.t, &out)
	return out.Spaces
}

func (c *client) volumeIDs() string {
	c.t.Helper()
	var out struct{ Volumes []struct{ ID string } }
	c.do("GET", "/api/volumes", nil).decode(c.t, &out)
	var ids []string
	for _, v := range out.Volumes {
		ids = append(ids, v.ID)
	}
	return strings.Join(ids, ",")
}

func TestSpaceLifecycle(t *testing.T) {
	a := newTestApp(t)
	mustCreateUser(t, a, "root", true, false)
	ann := mustCreateUser(t, a, "ann", false, false)
	ben := mustCreateUser(t, a, "ben", false, false)
	root, annC, benC := loggedIn(t, a, "root"), loggedIn(t, a, "ann"), loggedIn(t, a, "ben")

	// The member picker.
	var users struct{ Users []struct{ Username string } }
	root.do("GET", "/api/admin/users", nil).decode(t, &users)
	if len(users.Users) != 3 || users.Users[0].Username != "ann" {
		t.Errorf("admin users = %+v", users.Users)
	}
	if got := root.spaces(); len(got) != 0 {
		t.Errorf("spaces at the start = %+v", got)
	}

	// Create, with members.
	var sp spaceInfo
	r := root.do("POST", "/api/admin/spaces", map[string]any{"name": "  Family  ", "quota": 100, "members": []map[string]any{
		{"userId": ann, "canWrite": true}, {"userId": ben, "canWrite": false},
	}})
	if r.Code != 201 {
		t.Fatalf("create = %d %s", r.Code, r.Body)
	}
	r.decode(t, &sp)
	if sp.Name != "Family" || sp.Quota == nil || *sp.Quota != 100 || sp.members() != "ann:edit,ben:view" {
		t.Errorf("created space = %+v", sp)
	}
	id := fmt.Sprint(sp.ID)
	url := "/api/admin/spaces/" + id

	// Members see it; the administrator who made it does not.
	if got := annC.volumeIDs(); got != "me,"+id {
		t.Errorf("ann's volumes = %q", got)
	}
	if got := root.volumeIDs(); got != "me" {
		t.Errorf("root's volumes = %q", got)
	}
	if _, code := root.list(id, ""); code != 404 {
		t.Errorf("root listing the space = %d, want 404", code)
	}
	annC.mustUpload(id, "notes.txt", "hello")
	if r := benC.upload(id, "ben.txt", "x", false); r.Code != 403 {
		t.Errorf("view-only upload = %d, want 403", r.Code)
	}
	if got := benC.download(id, "notes.txt").Body.String(); got != "hello" {
		t.Errorf("view-only download = %q", got)
	}
	// The space's quota applies, not the uploader's.
	if r := annC.upload(id, "big.bin", strings.Repeat("x", 200), false); r.Code != 413 {
		t.Errorf("upload over the space quota = %d %s, want 413", r.Code, r.Body)
	}
	if got := root.spaces(); len(got) != 1 || got[0].Used != 5 {
		t.Errorf("admin listing = %+v", got)
	}

	// Validation.
	for name, body := range map[string]map[string]any{
		"empty name":     {"name": "   "},
		"long name":      {"name": strings.Repeat("n", 65)},
		"control char":   {"name": "a\nb"},
		"zero quota":     {"name": "Q", "quota": 0},
		"negative quota": {"name": "Q", "quota": -5},
		"unknown member": {"name": "Q", "members": []map[string]any{{"userId": 9999, "canWrite": true}}},
		"unknown field":  {"name": "Q", "admin": true},
	} {
		if r := root.do("POST", "/api/admin/spaces", body); r.Code != 400 {
			t.Errorf("create with %s = %d %s, want 400", name, r.Code, r.Body)
		}
	}
	if r := root.do("POST", "/api/admin/spaces", map[string]any{"name": "FAMILY"}); r.Code != 409 {
		t.Errorf("duplicate name = %d, want 409", r.Code)
	}
	if n := count(t, a, "SELECT count(*) FROM volumes WHERE kind = 'space'"); n != 1 {
		t.Errorf("%d spaces after the rejected creations, want 1", n)
	}

	// Rename and lift the quota. Keeping its own name is not a clash.
	if r := root.do("PUT", url, map[string]any{"name": "family"}); r.Code != 200 {
		t.Errorf("re-capitalising = %d %s", r.Code, r.Body)
	}
	r = root.do("PUT", url, map[string]any{"name": "Household", "quota": nil})
	r.decode(t, &sp)
	if r.Code != 200 || sp.Name != "Household" || sp.Quota != nil {
		t.Errorf("update = %d %+v", r.Code, sp)
	}
	annC.mustUpload(id, "big.bin", strings.Repeat("x", 200))
	if r := root.do("PUT", "/api/admin/spaces/9999", map[string]any{"name": "X"}); r.Code != 404 {
		t.Errorf("updating a missing space = %d", r.Code)
	}
	// A personal volume is not a space, even for the admin API.
	var annVolume int64
	a.db.R.QueryRow("SELECT volume_id FROM users WHERE id = ?", ann).Scan(&annVolume)
	personal := fmt.Sprintf("/api/admin/spaces/%d", annVolume)
	if r := root.do("PUT", personal, map[string]any{"name": "X"}); r.Code != 404 {
		t.Errorf("renaming a personal volume through the admin API = %d", r.Code)
	}
	if r := root.do("PUT", fmt.Sprintf("%s/members/%d", personal, ben), map[string]any{"canWrite": true}); r.Code != 404 {
		t.Errorf("joining a personal volume through the admin API = %d", r.Code)
	}
	if r := root.do("DELETE", personal, map[string]string{"confirm": "ann"}); r.Code != 404 {
		t.Errorf("deleting a personal volume through the admin API = %d", r.Code)
	}

	// Roles: promote ben, then the admin joins as a viewer.
	member := func(user int64) string { return fmt.Sprintf("%s/members/%d", url, user) }
	root.do("PUT", member(ben), map[string]any{"canWrite": true}).decode(t, &sp)
	if sp.members() != "ann:edit,ben:edit" {
		t.Errorf("after promoting ben: %s", sp.members())
	}
	benC.mustUpload(id, "ben.txt", "now I can")
	var rootID int64
	a.db.R.QueryRow("SELECT id FROM users WHERE username = 'root'").Scan(&rootID)
	root.do("PUT", member(rootID), map[string]any{"canWrite": false})
	if got := root.download(id, "notes.txt").Body.String(); got != "hello" {
		t.Errorf("admin, now a member, downloads %q", got)
	}
	if r := root.do("PUT", member(9999), map[string]any{"canWrite": true}); r.Code != 400 {
		t.Errorf("adding an unknown user = %d", r.Code)
	}

	// Removing a member: access stops, twice is harmless.
	for range 2 {
		if r := root.do("DELETE", member(ben), nil); r.Code != 200 {
			t.Errorf("remove member = %d %s", r.Code, r.Body)
		}
	}
	if _, code := benC.list(id, ""); code != 404 {
		t.Errorf("removed member listing = %d, want 404", code)
	}
	if got := benC.volumeIDs(); got != "me" {
		t.Errorf("removed member's volumes = %q", got)
	}

	// Everything was audited, with the administrator as the actor.
	for action, want := range map[string]int{"space_create": 1, "space_update": 2, "space_member_set": 2, "space_member_remove": 1} {
		if n := count(t, a, "SELECT count(*) FROM audit_log WHERE action = ? AND user_id = ?", action, rootID); n != want {
			t.Errorf("%d audit rows for %s, want %d", n, action, want)
		}
	}
}

// Losing write access to a space pauses the sync of that space on the
// user's devices, and tells the daemons to re-read their config.
func TestMemberChangesPauseSyncMappings(t *testing.T) {
	a := newTestApp(t)
	mustCreateUser(t, a, "root", true, false)
	ann := mustCreateUser(t, a, "ann", false, false)
	ben := mustCreateUser(t, a, "ben", false, false)
	root := loggedIn(t, a, "root")

	newSpace := func(name string) int64 {
		var sp spaceInfo
		root.do("POST", "/api/admin/spaces", map[string]any{"name": name, "members": []map[string]any{
			{"userId": ann, "canWrite": true}, {"userId": ben, "canWrite": true},
		}}).decode(t, &sp)
		return sp.ID
	}
	one, two := newSpace("One"), newSpace("Two")

	// Set the devices and mappings up directly, without enrolling daemons.
	device := func(user int64, name string) int64 {
		res, err := a.db.W.Exec("INSERT INTO devices(user_id, name, platform, version, token_hash, created_at) VALUES (?, ?, 'linux', '1', ?, 0)", user, name, name)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		return id
	}
	annLaptop, benLaptop := device(ann, "ann-laptop"), device(ben, "ben-laptop")
	for _, m := range []struct{ device, volume int64 }{{annLaptop, one}, {annLaptop, two}, {benLaptop, one}} {
		if _, err := a.db.W.Exec("INSERT INTO device_folders(device_id, volume_id, remote_path, local_dir) VALUES (?, ?, '', ?)", m.device, m.volume, fmt.Sprint("dir", m.volume)); err != nil {
			t.Fatal(err)
		}
	}
	state := func() string {
		rows, err := a.db.R.Query(`SELECT d.name, f.volume_id, f.paused, COALESCE(f.paused_reason, '-'), d.config_version
			FROM device_folders f JOIN devices d ON d.id = f.device_id ORDER BY d.name, f.volume_id`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var name, reason string
			var volume, version int64
			var paused bool
			rows.Scan(&name, &volume, &paused, &reason, &version)
			space := map[int64]string{one: "one", two: "two"}[volume]
			out = append(out, fmt.Sprintf("%s/%s paused=%v %s v%d", name, space, paused, reason, version))
		}
		return strings.Join(out, "; ")
	}

	// Removing ann from One pauses only her mapping into One.
	root.do("DELETE", fmt.Sprintf("/api/admin/spaces/%d/members/%d", one, ann), nil)
	want := "ann-laptop/one paused=true access_removed v1; ann-laptop/two paused=false - v1; ben-laptop/one paused=false - v0"
	if got := state(); got != want {
		t.Errorf("after removing ann from One:\n got %s\nwant %s", got, want)
	}
	// Making ben view-only does the same for him: view-only spaces are not synced.
	root.do("PUT", fmt.Sprintf("/api/admin/spaces/%d/members/%d", one, ben), map[string]any{"canWrite": false})
	want = "ann-laptop/one paused=true access_removed v1; ann-laptop/two paused=false - v1; ben-laptop/one paused=true access_removed v1"
	if got := state(); got != want {
		t.Errorf("after making ben view-only:\n got %s\nwant %s", got, want)
	}
	// Deleting Two tells ann's laptop, and the mapping goes with the space.
	if r := root.do("DELETE", fmt.Sprintf("/api/admin/spaces/%d", two), map[string]string{"confirm": "Two"}); r.Code != 204 {
		t.Fatalf("delete = %d %s", r.Code, r.Body)
	}
	want = "ann-laptop/one paused=true access_removed v2; ben-laptop/one paused=true access_removed v1"
	if got := state(); got != want {
		t.Errorf("after deleting Two:\n got %s\nwant %s", got, want)
	}
}

func TestDeleteSpaceHoldsFilesFor30Days(t *testing.T) {
	a := newTestApp(t)
	mustCreateUser(t, a, "root", true, false)
	ann := mustCreateUser(t, a, "ann", false, false)
	root, annC := loggedIn(t, a, "root"), loggedIn(t, a, "ann")
	now := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	a.admin.SetClock(func() time.Time { return now })

	var sp spaceInfo
	root.do("POST", "/api/admin/spaces", map[string]any{"name": "Trip", "members": []map[string]any{{"userId": ann, "canWrite": true}}}).decode(t, &sp)
	id := fmt.Sprint(sp.ID)
	url := "/api/admin/spaces/" + id
	annC.mustUpload(id, "photos/beach.jpg", "sand")
	annC.mustUpload(id, "old.txt", "binned")
	annC.del(id, "old.txt")
	annC.mustUpload("me", "mine.txt", "ann's own")

	// The name must be typed exactly.
	for _, confirm := range []string{"", "trip", "Trip2", id} {
		if r := root.do("DELETE", url, map[string]string{"confirm": confirm}); r.Code != 400 || r.errorCode() != "not_confirmed" {
			t.Errorf("delete confirmed with %q = %d %s", confirm, r.Code, r.errorCode())
		}
	}
	if r := root.do("DELETE", url, nil); r.Code != 400 {
		t.Errorf("delete without a body = %d", r.Code)
	}
	if got := annC.download(id, "photos/beach.jpg").Body.String(); got != "sand" {
		t.Fatalf("the space was touched by a rejected delete: %q", got)
	}

	if r := root.do("DELETE", url, map[string]string{"confirm": "Trip"}); r.Code != 204 {
		t.Fatalf("delete = %d %s", r.Code, r.Body)
	}
	// Gone for everyone, at once, with every row that belonged to it.
	if _, code := annC.list(id, ""); code != 404 {
		t.Errorf("listing the deleted space = %d", code)
	}
	if r := annC.upload(id, "late.txt", "x", false); r.Code != 404 {
		t.Errorf("uploading into the deleted space = %d", r.Code)
	}
	if got := annC.volumeIDs(); got != "me" {
		t.Errorf("ann's volumes after the delete = %q", got)
	}
	if got := root.spaces(); len(got) != 0 {
		t.Errorf("admin still lists %+v", got)
	}
	for _, table := range []string{"entries", "trash", "space_members"} {
		if n := count(t, a, "SELECT count(*) FROM "+table+" WHERE volume_id = ?", sp.ID); n != 0 {
			t.Errorf("%d rows left in %s", n, table)
		}
	}
	if r := root.do("DELETE", url, map[string]string{"confirm": "Trip"}); r.Code != 404 {
		t.Errorf("deleting twice = %d", r.Code)
	}
	if got := annC.download("me", "mine.txt").Body.String(); got != "ann's own" {
		t.Errorf("ann's own file after the delete: %q", got)
	}

	// The files are held, whole and readable, outside volumes/.
	held := filepath.Join(a.cfg.DataDir, "trash-users", fmt.Sprintf("space-%d-%d", sp.ID, now.Unix()))
	if got, err := os.ReadFile(filepath.Join(held, "files", "photos", "beach.jpg")); err != nil || string(got) != "sand" {
		t.Errorf("held file = %q, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(a.cfg.DataDir, "volumes", id)); !os.IsNotExist(err) {
		t.Errorf("volumes/%s still exists (%v)", id, err)
	}

	// A new space never inherits the number, so it cannot inherit files.
	var next spaceInfo
	root.do("POST", "/api/admin/spaces", map[string]any{"name": "Trip", "members": []map[string]any{{"userId": ann, "canWrite": true}}}).decode(t, &next)
	if next.ID <= sp.ID {
		t.Errorf("new space got ID %d after deleting %d", next.ID, sp.ID)
	}
	if got := annC.names(fmt.Sprint(next.ID), ""); got != "" {
		t.Errorf("a brand-new space contains %q", got)
	}
	// A rescan does not bring the old one back.
	if err := a.Rescan(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := count(t, a, "SELECT count(*) FROM entries WHERE path LIKE '%beach%'"); n != 0 {
		t.Error("the held files were indexed again by a rescan")
	}

	// Held for 30 days, then erased. Unrelated names in the folder are left alone.
	os.Mkdir(filepath.Join(a.cfg.DataDir, "trash-users", "keep-me"), 0o700)
	now = now.Add(29 * 24 * time.Hour)
	if err := a.admin.PurgeHeld(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(held); err != nil {
		t.Errorf("held files erased after 29 days: %v", err)
	}
	now = now.Add(25 * time.Hour)
	if err := a.admin.PurgeHeld(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(held); !os.IsNotExist(err) {
		t.Errorf("held files still there after 30 days (%v)", err)
	}
	if _, err := os.Stat(filepath.Join(a.cfg.DataDir, "trash-users", "keep-me")); err != nil {
		t.Errorf("an unrelated directory was erased: %v", err)
	}
}

// A space that never had a file has no directory; deleting it must still work.
func TestDeleteEmptySpace(t *testing.T) {
	a := newTestApp(t)
	mustCreateUser(t, a, "root", true, false)
	root := loggedIn(t, a, "root")
	var sp spaceInfo
	root.do("POST", "/api/admin/spaces", map[string]any{"name": "Empty"}).decode(t, &sp)
	if r := root.do("DELETE", fmt.Sprintf("/api/admin/spaces/%d", sp.ID), map[string]string{"confirm": "Empty"}); r.Code != 204 {
		t.Fatalf("delete = %d %s", r.Code, r.Body)
	}
}

// Anyone can make a shared space; who made it manages it.
func TestMemberManagedSpaces(t *testing.T) {
	a := newTestApp(t)
	mustCreateUser(t, a, "root", true, false)
	mustCreateUser(t, a, "ann", false, false)
	ben := mustCreateUser(t, a, "ben", false, false)
	cat := mustCreateUser(t, a, "cat", false, false)
	root, annC, benC, catC := loggedIn(t, a, "root"), loggedIn(t, a, "ann"), loggedIn(t, a, "ben"), loggedIn(t, a, "cat")

	var dir struct {
		Users []struct {
			ID       int64
			Username string
		}
	}
	if r := benC.do("GET", "/api/users", nil); r.Code != 200 {
		t.Fatalf("directory = %d", r.Code)
	} else {
		r.decode(t, &dir)
	}
	if len(dir.Users) != 4 {
		t.Errorf("directory = %+v", dir.Users)
	}

	var sp spaceInfo
	r := annC.do("POST", "/api/spaces", map[string]any{"name": "Trip", "quota": 5, "members": []map[string]any{
		{"userId": ben, "canWrite": false},
	}})
	if r.Code != 201 {
		t.Fatalf("member creates a space = %d %s", r.Code, r.Body)
	}
	r.decode(t, &sp)
	if sp.members() != "ann:manage,ben:view" || sp.Quota != nil {
		t.Errorf("created = %s quota %v", sp.members(), sp.Quota)
	}
	base := fmt.Sprintf("/api/spaces/%d", sp.ID)
	if ids := annC.volumeIDs(); ids != fmt.Sprintf("me,%d", sp.ID) {
		t.Errorf("ann's volumes = %s", ids)
	}
	var vols struct {
		Volumes []struct {
			ID        string
			CanManage bool
		}
	}
	annC.do("GET", "/api/volumes", nil).decode(t, &vols)
	if !vols.Volumes[1].CanManage {
		t.Errorf("ann cannot manage her space: %+v", vols.Volumes)
	}

	// Members see it; others do not know it exists; only managers change it.
	if r := benC.do("GET", base, nil); r.Code != 200 {
		t.Errorf("member reads the space = %d", r.Code)
	}
	for name, r := range map[string]response{
		"outsider reads":    catC.do("GET", base, nil),
		"outsider renames":  catC.do("PUT", base, map[string]any{"name": "Mine"}),
		"admin, user route": root.do("GET", base, nil),
	} {
		if r.Code != 404 {
			t.Errorf("%s = %d, want 404", name, r.Code)
		}
	}
	for name, r := range map[string]response{
		"viewer renames":     benC.do("PUT", base, map[string]any{"name": "Mine"}),
		"viewer adds":        benC.do("PUT", fmt.Sprintf("%s/members/%d", base, cat), map[string]any{"canWrite": true}),
		"viewer promotes":    benC.do("PUT", fmt.Sprintf("%s/members/%d", base, ben), map[string]any{"canManage": true}),
		"viewer deletes":     benC.do("DELETE", base, map[string]string{"confirm": "Trip"}),
		"viewer, admin page": benC.do("GET", "/api/admin/spaces", nil),
	} {
		if r.Code != 403 {
			t.Errorf("%s = %d, want 403", name, r.Code)
		}
	}
	// A manager renames (the quota stays), adds and promotes.
	a.db.W.Exec("UPDATE volumes SET quota_bytes = 1000 WHERE id = ?", sp.ID)
	if r := annC.do("PUT", base, map[string]any{"name": "Trip 2026", "quota": nil}); r.Code != 200 {
		t.Errorf("rename = %d %s", r.Code, r.Body)
	} else if r.decode(t, &sp); sp.Name != "Trip 2026" || sp.Quota == nil || *sp.Quota != 1000 {
		t.Errorf("after rename: %s %v", sp.Name, sp.Quota)
	}
	annC.do("PUT", fmt.Sprintf("%s/members/%d", base, cat), map[string]any{"canWrite": true})
	annC.do("PUT", fmt.Sprintf("%s/members/%d", base, ben), map[string]any{"canManage": true}).decode(t, &sp)
	if sp.members() != "ann:manage,ben:manage,cat:edit" {
		t.Errorf("members = %s", sp.members())
	}
	// The last manager cannot leave or step down; with another one they can.
	annC.do("PUT", fmt.Sprintf("%s/members/%d", base, ben), map[string]any{"canWrite": true})
	if r := annC.do("DELETE", fmt.Sprintf("%s/members/%d", base, mustID(t, a, "ann")), nil); r.Code != 409 || r.errorCode() != "last_manager" {
		t.Errorf("last manager leaves = %d %s", r.Code, r.errorCode())
	}
	if r := annC.do("PUT", fmt.Sprintf("%s/members/%d", base, mustID(t, a, "ann")), map[string]any{"canWrite": true}); r.Code != 409 {
		t.Errorf("last manager steps down = %d", r.Code)
	}
	// Anyone can leave.
	if r := catC.do("DELETE", fmt.Sprintf("%s/members/%d", base, cat), nil); r.Code != 204 {
		t.Errorf("cat leaves = %d %s", r.Code, r.Body)
	}
	if ids := catC.volumeIDs(); ids != "me" {
		t.Errorf("cat's volumes after leaving = %s", ids)
	}
	// The administrator can still manage it from the Admin page.
	if r := root.do("PUT", fmt.Sprintf("/api/admin/spaces/%d/members/%d", sp.ID, ben), map[string]any{"canManage": true}); r.Code != 200 {
		t.Errorf("admin promotes = %d", r.Code)
	}
	if r := benC.do("DELETE", base, map[string]string{"confirm": "Trip 2026"}); r.Code != 204 {
		t.Errorf("manager deletes = %d %s", r.Code, r.Body)
	}
	if ids := annC.volumeIDs(); ids != "me" {
		t.Errorf("ann's volumes after delete = %s", ids)
	}
}

func mustID(t *testing.T, a *App, username string) int64 {
	t.Helper()
	var id int64
	if err := a.db.R.QueryRow("SELECT id FROM users WHERE username = ?", username).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}
