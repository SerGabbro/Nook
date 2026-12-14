package server

import (
	"fmt"
	"strings"
	"testing"
)

// The isolation matrix: who can do what to whose files, across every Cloud
// endpoint. It is extended as features (spaces UI, transfers, sync) arrive.
//
// Actors: alice (owner of her volume), bob (another user), viewer (read-only
// member of the space), editor (read/write member), outsider (member of
// nothing), root (administrator, member of nothing), anonymous.
func TestIsolationMatrix(t *testing.T) {
	a := newTestApp(t)
	for _, name := range []string{"alice", "bob", "viewer", "editor", "outsider"} {
		mustCreateUser(t, a, name, false, false)
	}
	mustCreateUser(t, a, "root", true, false)

	// A shared space, created the way an administrator does. Root is not a
	// member of it, and that is the point of several checks below.
	root := loggedIn(t, a, "root")
	userID := func(name string) int64 {
		var id int64
		if err := a.db.R.QueryRow("SELECT id FROM users WHERE username = ?", name).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	var created struct{ ID int64 }
	if r := root.do("POST", "/api/admin/spaces", map[string]any{"name": "Family", "members": []map[string]any{
		{"userId": userID("viewer"), "canWrite": false}, {"userId": userID("editor"), "canWrite": true},
	}}); r.Code != 201 {
		t.Fatalf("create space = %d %s", r.Code, r.Body)
	} else {
		r.decode(t, &created)
	}
	spaceID := created.ID
	space := fmt.Sprint(spaceID)
	var aliceVolume int64
	a.db.R.QueryRow("SELECT volume_id FROM users WHERE username = 'alice'").Scan(&aliceVolume)
	alicePersonal := fmt.Sprint(aliceVolume) // her volume's number: must be useless to everyone

	clients := map[string]*client{"anonymous": newClient(t, a)}
	for _, name := range []string{"alice", "bob", "viewer", "editor", "outsider"} {
		clients[name] = loggedIn(t, a, name)
	}
	clients["root"] = root
	clients["alice"].mustUpload("me", "private/diary.txt", "alice's diary")
	clients["editor"].mustUpload(space, "shared/plan.txt", "family plan")

	// Something in each trash, for others to try to restore or erase.
	clients["alice"].mustUpload("me", "old.txt", "alice's old file")
	clients["alice"].del("me", "old.txt")
	aliceTrashID := clients["alice"].trashID("me", "old.txt")
	clients["editor"].mustUpload(space, "old-plan.txt", "family old plan")
	clients["editor"].del(space, "old-plan.txt")
	spaceTrashID := clients["editor"].trashID(space, "old-plan.txt")

	// An upload session of alice's, for others to try to hijack.
	var aliceUpload struct{ ID string }
	clients["alice"].do("POST", "/api/uploads", map[string]any{"size": 5}).decode(t, &aliceUpload)

	type op struct {
		name string
		run  func(c *client, vol string) response
	}
	read := []op{
		{"list", func(c *client, vol string) response { return c.do("GET", "/api/files"+q("vol", vol, "path", ""), nil) }},
		{"list-sub", func(c *client, vol string) response {
			return c.do("GET", "/api/files"+q("vol", vol, "path", pick(vol, space, "shared", "private")), nil)
		}},
		{"download", func(c *client, vol string) response {
			return c.download(vol, pick(vol, space, "shared/plan.txt", "private/diary.txt"))
		}},
		{"zip", func(c *client, vol string) response {
			return c.do("GET", "/api/files/zip"+q("vol", vol, "paths", pick(vol, space, "shared", "private")), nil)
		}},
		{"trash-list", func(c *client, vol string) response { return c.do("GET", "/api/trash"+q("vol", vol), nil) }},
	}
	write := []op{
		{"mkdir", func(c *client, vol string) response {
			return c.do("POST", "/api/files/mkdir", map[string]string{"vol": vol, "path": "intruder-folder"})
		}},
		{"create-upload", func(c *client, vol string) response {
			return c.do("POST", "/api/uploads", map[string]any{"size": 1, "vol": vol})
		}},
		{"commit", func(c *client, vol string) response {
			var up struct{ ID string }
			c.do("POST", "/api/uploads", map[string]any{"size": 1}).decode(c.t, &up) // into the actor's own volume: allowed
			c.raw("PUT", "/api/uploads/"+up.ID, []byte("x"), map[string]string{"Upload-Offset": "0"})
			return c.do("POST", "/api/files/commit", map[string]any{"uploadId": up.ID, "vol": vol, "path": "planted.txt", "overwrite": true})
		}},
		{"overwrite", func(c *client, vol string) response {
			var up struct{ ID string }
			c.do("POST", "/api/uploads", map[string]any{"size": 1}).decode(c.t, &up)
			c.raw("PUT", "/api/uploads/"+up.ID, []byte("x"), map[string]string{"Upload-Offset": "0"})
			return c.do("POST", "/api/files/commit", map[string]any{"uploadId": up.ID, "vol": vol, "overwrite": true,
				"path": pick(vol, space, "shared/plan.txt", "private/diary.txt")})
		}},
		{"move", func(c *client, vol string) response {
			return c.do("POST", "/api/files/move", map[string]string{"vol": vol,
				"from": pick(vol, space, "shared/plan.txt", "private/diary.txt"), "to": "stolen.txt"})
		}},
		{"trash-restore", func(c *client, vol string) response {
			return c.do("POST", "/api/trash/restore", map[string]any{"vol": vol, "ids": []string{pick(vol, space, spaceTrashID, aliceTrashID)}})
		}},
		{"trash-delete", func(c *client, vol string) response {
			return c.do("POST", "/api/trash/delete", map[string]any{"vol": vol, "ids": []string{pick(vol, space, spaceTrashID, aliceTrashID)}})
		}},
		{"trash-empty", func(c *client, vol string) response {
			return c.do("POST", "/api/trash/empty", map[string]string{"vol": vol})
		}},
		{"delete", func(c *client, vol string) response {
			return c.do("POST", "/api/files/delete", map[string]any{"vol": vol, "paths": []string{pick(vol, space, "shared", "private")}})
		}},
	}

	// expect runs ops as actor against vol and checks every status.
	expect := func(actor, vol string, ops []op, want int) {
		t.Helper()
		for _, o := range ops {
			r := o.run(clients[actor], vol)
			if r.Code != want {
				t.Errorf("%s: %s on volume %s = %d %s, want %d", actor, o.name, vol, r.Code, r.errorCode(), want)
			}
			body := r.Body.String()
			if want >= 400 && (strings.Contains(body, "diary") || strings.Contains(body, "family plan") || strings.Contains(body, "plan.txt")) {
				t.Errorf("%s: %s on volume %s leaked content in a %d response: %s", actor, o.name, vol, r.Code, body)
			}
		}
	}

	// Anonymous: nothing at all, on any volume.
	for _, vol := range []string{"me", space, alicePersonal} {
		expect("anonymous", vol, read, 401)
		expect("anonymous", vol, write, 401)
	}

	// Alice's personal volume, addressed by its number, exists for nobody:
	// not for bob, not for the admin, not even for alice (she uses "me").
	for _, actor := range []string{"alice", "bob", "viewer", "editor", "outsider", "root"} {
		expect(actor, alicePersonal, read, 404)
		expect(actor, alicePersonal, write, 404)
	}

	// The space: non-members (including the administrator) cannot tell it exists.
	for _, actor := range []string{"alice", "bob", "outsider", "root"} {
		expect(actor, space, read, 404)
		expect(actor, space, write, 404)
	}
	for _, bogus := range []string{"0", "-1", "999999", "1e3", "me/../" + space, " " + space, "0" + space, "ME", space + ";x"} {
		expect("bob", bogus, read, 404)
	}

	// The admin API is for administrators only, whatever the caller's role in
	// the space. Managing a space is not a way into its files either: nothing
	// the admin API returns names a file.
	adminOps := []op{
		{"admin-users", func(c *client, _ string) response { return c.do("GET", "/api/admin/users", nil) }},
		{"admin-spaces", func(c *client, _ string) response { return c.do("GET", "/api/admin/spaces", nil) }},
		{"admin-create", func(c *client, _ string) response {
			return c.do("POST", "/api/admin/spaces", map[string]any{"name": "Mine now"})
		}},
		{"admin-update", func(c *client, vol string) response {
			return c.do("PUT", "/api/admin/spaces/"+vol, map[string]any{"name": "Renamed"})
		}},
		{"admin-add-self", func(c *client, vol string) response {
			return c.do("PUT", fmt.Sprintf("/api/admin/spaces/%s/members/%d", vol, userID("outsider")), map[string]any{"canWrite": true})
		}},
		{"admin-promote", func(c *client, vol string) response {
			return c.do("PUT", fmt.Sprintf("/api/admin/spaces/%s/members/%d", vol, userID("viewer")), map[string]any{"canWrite": true})
		}},
		{"admin-remove", func(c *client, vol string) response {
			return c.do("DELETE", fmt.Sprintf("/api/admin/spaces/%s/members/%d", vol, userID("editor")), nil)
		}},
		{"admin-delete", func(c *client, vol string) response {
			return c.do("DELETE", "/api/admin/spaces/"+vol, map[string]string{"confirm": "Family"})
		}},
	}
	expect("anonymous", space, adminOps, 401)
	for _, actor := range []string{"alice", "viewer", "editor", "outsider"} {
		expect(actor, space, adminOps, 403)
	}
	if n := count(t, a, "SELECT count(*) FROM volumes WHERE kind = 'space' AND name = 'Family'"); n != 1 {
		t.Errorf("%d spaces called Family after the admin-API attacks, want 1", n)
	}
	if n := count(t, a, "SELECT count(*) FROM space_members WHERE volume_id = ? AND can_write = 1", spaceID); n != 1 {
		t.Errorf("%d members with write access after the admin-API attacks, want 1", n)
	}
	for _, o := range adminOps[:2] {
		r := o.run(root, space)
		if body := r.Body.String(); r.Code != 200 || strings.Contains(body, "plan") || strings.Contains(body, "diary") {
			t.Errorf("root: %s = %d, or it names a file: %s", o.name, r.Code, body)
		}
	}

	// A read-only member reads everything and changes nothing.
	expect("viewer", space, read, 200)
	expect("viewer", space, write, 403)

	// Everything above was supposed to change nothing.
	if got := clients["alice"].names("me", ""); got != "private/" {
		t.Errorf("alice's volume after the attacks: %q", got)
	}
	if got := clients["alice"].download("me", "private/diary.txt").Body.String(); got != "alice's diary" {
		t.Errorf("alice's diary after the attacks: %q", got)
	}
	if got := clients["editor"].names(space, ""); got != "shared/" {
		t.Errorf("the space after the attacks: %q", got)
	}
	if got := clients["editor"].download(space, "shared/plan.txt").Body.String(); got != "family plan" {
		t.Errorf("the plan after the attacks: %q", got)
	}
	if clients["alice"].trashID("me", "old.txt") != aliceTrashID || clients["editor"].trashID(space, "old-plan.txt") != spaceTrashID {
		t.Error("a trash item was restored or erased by someone without access")
	}
	// Another volume's trash ID is useless even to someone with write access elsewhere.
	if r := clients["editor"].restore(space, aliceTrashID); r.Code != 404 {
		t.Errorf("editor restoring alice's trash item through the space = %d", r.Code)
	}
	if r := clients["bob"].restore("me", aliceTrashID); r.Code != 404 {
		t.Errorf("bob restoring alice's trash item through his own volume = %d", r.Code)
	}
	// Search never crosses the boundary either.
	for _, actor := range []string{"bob", "outsider", "root", "anonymous"} {
		r := clients[actor].do("GET", "/api/search"+q("q", "plan"), nil)
		if strings.Contains(r.Body.String(), "plan.txt") {
			t.Errorf("%s found the space's file by searching", actor)
		}
		r = clients[actor].do("GET", "/api/search"+q("q", "diary"), nil)
		if strings.Contains(r.Body.String(), "diary.txt") {
			t.Errorf("%s found alice's file by searching", actor)
		}
	}

	// "me" always means the caller's own volume: bob sees his, not alice's.
	if got := clients["bob"].names("me", ""); strings.Contains(got, "private") {
		t.Errorf("bob's own volume shows alice's folder: %q", got)
	}
	if r := clients["bob"].download("me", "private/diary.txt"); r.Code != 404 {
		t.Errorf("bob downloading alice's path from his own volume = %d", r.Code)
	}

	// Upload sessions belong to their creator.
	for _, actor := range []string{"bob", "root", "editor"} {
		c := clients[actor]
		if r := c.raw("PUT", "/api/uploads/"+aliceUpload.ID, []byte("hello"), map[string]string{"Upload-Offset": "0"}); r.Code != 404 {
			t.Errorf("%s writing into alice's upload = %d", actor, r.Code)
		}
		if r := c.raw("HEAD", "/api/uploads/"+aliceUpload.ID, nil, nil); r.Code != 404 {
			t.Errorf("%s probing alice's upload = %d", actor, r.Code)
		}
		if r := c.do("DELETE", "/api/uploads/"+aliceUpload.ID, nil); r.Code != 404 {
			t.Errorf("%s cancelling alice's upload = %d", actor, r.Code)
		}
		if r := c.do("POST", "/api/files/commit", map[string]any{"uploadId": aliceUpload.ID, "vol": "me", "path": "taken.txt"}); r.Code != 404 {
			t.Errorf("%s committing alice's upload = %d", actor, r.Code)
		}
	}
	if r := clients["alice"].raw("HEAD", "/api/uploads/"+aliceUpload.ID, nil, nil); r.Code != 204 || r.Header().Get("Upload-Offset") != "0" {
		t.Errorf("alice's upload was disturbed: %d, offset %q", r.Code, r.Header().Get("Upload-Offset"))
	}

	// Volume listings show only what each user can open.
	volumesOf := func(actor string) string {
		var out struct{ Volumes []struct{ ID, Name string } }
		clients[actor].do("GET", "/api/volumes", nil).decode(t, &out)
		var ids []string
		for _, v := range out.Volumes {
			ids = append(ids, v.ID)
		}
		return strings.Join(ids, ",")
	}
	for actor, want := range map[string]string{"alice": "me", "root": "me", "outsider": "me", "viewer": "me," + space, "editor": "me," + space} {
		if got := volumesOf(actor); got != want {
			t.Errorf("%s sees volumes %q, want %q", actor, got, want)
		}
	}

	// Finally the positive cases, so the matrix is not passing by refusing everything.
	expect("editor", space, read, 200)
	for _, o := range write {
		want := 200
		if o.name == "trash-empty" {
			continue // would erase what the last check below looks for
		}
		if o.name == "mkdir" || o.name == "create-upload" || o.name == "commit" || o.name == "overwrite" {
			want = 201
		}
		if r := o.run(clients["editor"], space); r.Code != want {
			t.Errorf("editor: %s on the space = %d %s, want %d", o.name, r.Code, r.Body, want)
		}
	}
	// A space deletion lands in the space's trash, attributed to the editor.
	if n := count(t, a, "SELECT count(*) FROM trash WHERE volume_id = ? AND original_path = 'shared' AND deleted_by_user = (SELECT id FROM users WHERE username = 'editor')", spaceID); n != 1 {
		t.Errorf("%d trash rows in the space, want 1", n)
	}
	// Losing membership cuts access at once.
	if r := root.do("DELETE", fmt.Sprintf("/api/admin/spaces/%s/members/%d", space, userID("viewer")), nil); r.Code != 200 {
		t.Fatalf("remove member = %d %s", r.Code, r.Body)
	}
	expect("viewer", space, read, 404)
	// And so does the space being deleted, for the member who could write.
	if r := root.do("DELETE", "/api/admin/spaces/"+space, map[string]string{"confirm": "Family"}); r.Code != 204 {
		t.Fatalf("delete space = %d %s", r.Code, r.Body)
	}
	expect("editor", space, read, 404)
	expect("editor", space, write, 404)
}

// pick chooses the path that exists in the volume being addressed.
func pick(vol, space, inSpace, inPersonal string) string {
	if vol == space {
		return inSpace
	}
	return inPersonal
}
