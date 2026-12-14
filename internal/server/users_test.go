package server

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nook/internal/admin"
)

type userInfo struct {
	ID                 int64
	Username           string
	IsAdmin, Disabled  bool
	MustChangePassword bool
	Quota              *int64
	Used, TrashUsed    int64
	Devices            int
}

func (c *client) users() map[string]userInfo {
	c.t.Helper()
	var out struct{ Users []userInfo }
	r := c.do("GET", "/api/admin/users", nil)
	if r.Code != 200 {
		c.t.Fatalf("list users = %d %s", r.Code, r.Body)
	}
	r.decode(c.t, &out)
	m := map[string]userInfo{}
	for _, u := range out.Users {
		m[u.Username] = u
	}
	return m
}

type created struct {
	User              userInfo
	TemporaryPassword string
}

type auditEntry struct {
	ID       int64
	UserID   *int64
	Username string
	Action   string
	Detail   map[string]any
}

func (c *client) audit(path string) (entries []auditEntry, more bool) {
	c.t.Helper()
	var out struct {
		Entries []auditEntry
		More    bool
	}
	r := c.do("GET", path, nil)
	if r.Code != 200 {
		c.t.Fatalf("GET %s = %d %s", path, r.Code, r.Body)
	}
	r.decode(c.t, &out)
	return out.Entries, out.More
}

func actions(entries []auditEntry) string {
	var s []string
	for _, e := range entries {
		s = append(s, e.Action)
	}
	return strings.Join(s, " ")
}

func TestAdminCreatesUsers(t *testing.T) {
	a := newTestApp(t)
	mustCreateUser(t, a, "root", true, false)
	mustCreateUser(t, a, "ann", false, false)
	root, ann := loggedIn(t, a, "root"), loggedIn(t, a, "ann")

	// Only administrators, and only signed in.
	for name, c := range map[string]*client{"ann": ann, "nobody": newClient(t, a)} {
		want := map[string]int{"ann": 403, "nobody": 401}[name]
		for _, call := range [][2]string{
			{"GET", "/api/admin/users"}, {"POST", "/api/admin/users"}, {"PUT", "/api/admin/users/1"}, {"DELETE", "/api/admin/users/1"},
			{"POST", "/api/admin/users/1/reset-password"}, {"GET", "/api/admin/audit"}, {"GET", "/api/admin/system"}, {"POST", "/api/admin/rescan"},
		} {
			if r := c.do(call[0], call[1], map[string]any{"username": "x", "confirm": "root"}); r.Code != want {
				t.Errorf("%s %s as %s = %d, want %d", call[0], call[1], name, r.Code, want)
			}
		}
	}

	var ben created
	r := root.do("POST", "/api/admin/users", map[string]any{"username": " Ben ", "quota": 1000})
	if r.Code != 201 {
		t.Fatalf("create = %d %s", r.Code, r.Body)
	}
	r.decode(t, &ben)
	if ben.User.Username != "ben" || ben.User.IsAdmin || !ben.User.MustChangePassword || ben.User.Quota == nil || *ben.User.Quota != 1000 || len(ben.TemporaryPassword) < 16 {
		t.Errorf("created %+v", ben)
	}
	// Only the hash is kept, and the audit log does not have the password either.
	if n := count(t, a, "SELECT count(*) FROM users WHERE password_hash LIKE '%' || ? || '%'", ben.TemporaryPassword) +
		count(t, a, "SELECT count(*) FROM audit_log WHERE detail LIKE '%' || ? || '%'", ben.TemporaryPassword); n != 0 {
		t.Error("the temporary password was stored")
	}

	for body, want := range map[string]string{"ben": "exists", "BEN": "exists", "": "invalid_username", "a b": "invalid_username", "../x": "invalid_username"} {
		if r := root.do("POST", "/api/admin/users", map[string]any{"username": body}); r.errorCode() != want {
			t.Errorf("create %q = %d %s, want %s", body, r.Code, r.errorCode(), want)
		}
	}
	if r := root.do("POST", "/api/admin/users", map[string]any{"username": "zed", "quota": -1}); r.errorCode() != "invalid_quota" {
		t.Errorf("negative quota = %d %s", r.Code, r.errorCode())
	}
	if _, ok := root.users()["zed"]; ok {
		t.Error("a rejected create left an account")
	}

	// The temporary password signs in, and is good for nothing but choosing a real one.
	bc := newClient(t, a)
	if r := bc.login("ben", ben.TemporaryPassword); r.Code != 200 {
		t.Fatalf("login with the temporary password = %d", r.Code)
	}
	if r := bc.do("GET", "/api/files?vol=me", nil); r.Code != 403 || r.errorCode() != "password_change_required" {
		t.Errorf("files with a temporary password = %d %s", r.Code, r.errorCode())
	}
	if r := bc.do("POST", "/api/me/password", map[string]string{"currentPassword": ben.TemporaryPassword, "newPassword": goodPassword}); r.Code != 200 {
		t.Fatalf("choosing a password = %d %s", r.Code, r.Body)
	}
	// The quota set at creation is enforced.
	if r := bc.do("POST", "/api/uploads", map[string]any{"size": 1001}); r.Code != 413 {
		t.Errorf("upload over the quota = %d", r.Code)
	}
	bc.mustUpload("me", "a.txt", "12345")
	if u := root.users()["ben"]; u.Used != 5 || u.MustChangePassword {
		t.Errorf("ben as the admin sees him: %+v", u)
	}
	// Knowing how much is not seeing what.
	if r := root.do("GET", fmt.Sprintf("/api/files?vol=%d", ben.User.ID), nil); r.Code == 200 {
		t.Error("the administrator can list a user's files")
	}

	// An administrator can be created too.
	var eve created
	root.do("POST", "/api/admin/users", map[string]any{"username": "eve", "isAdmin": true}).decode(t, &eve)
	if !eve.User.IsAdmin || eve.User.Quota != nil {
		t.Errorf("created %+v", eve.User)
	}
}

func TestAdminUpdatesUsers(t *testing.T) {
	a := newTestApp(t)
	rootID := mustCreateUser(t, a, "root", true, false)
	annID := mustCreateUser(t, a, "ann", false, false)
	root, ann := loggedIn(t, a, "root"), loggedIn(t, a, "ann")
	url := fmt.Sprintf("/api/admin/users/%d", annID)
	self := fmt.Sprintf("/api/admin/users/%d", rootID)
	d := connect(t, a, ann, "laptop")

	// Quota only: nobody is signed out.
	if r := root.do("PUT", url, map[string]any{"quota": 10}); r.Code != 200 {
		t.Fatalf("set quota = %d %s", r.Code, r.Body)
	}
	if r := ann.do("POST", "/api/uploads", map[string]any{"size": 11}); r.Code != 413 {
		t.Errorf("upload over the new quota = %d", r.Code)
	}
	if r := root.do("PUT", url, map[string]any{"quota": 0}); r.errorCode() != "invalid_quota" {
		t.Errorf("zero quota = %d %s", r.Code, r.errorCode())
	}
	if r := root.do("PUT", url, map[string]any{}); r.Code != 200 || root.users()["ann"].Quota != nil {
		t.Errorf("removing the quota = %d, %+v", r.Code, root.users()["ann"])
	}
	if u := root.users()["ann"]; u.Devices != 1 {
		t.Errorf("ann's devices = %d", u.Devices)
	}

	// Disabled: signed out at once, cannot sign in, devices refused.
	if r := root.do("PUT", url, map[string]any{"disabled": true}); r.Code != 200 {
		t.Fatalf("disable = %d %s", r.Code, r.Body)
	}
	if r := ann.do("GET", "/api/me", nil); r.Code != 401 {
		t.Errorf("disabled user's session = %d", r.Code)
	}
	if r := newClient(t, a).login("ann", goodPassword); r.Code != 401 {
		t.Errorf("disabled user's login = %d", r.Code)
	}
	// (Refused, but not told to give up: the account can come back.)
	if r := d.do("GET", "/api/sync/v1/config", nil); r.Code != 403 || r.errorCode() != "account_disabled" {
		t.Errorf("disabled user's device = %d %s", r.Code, r.errorCode())
	}
	// Enabled again: the files and the device are as they were.
	if r := root.do("PUT", url, map[string]any{}); r.Code != 200 {
		t.Fatalf("enable = %d", r.Code)
	}
	ann = loggedIn(t, a, "ann")
	if r := d.do("GET", "/api/sync/v1/config", nil); r.Code != 200 {
		t.Errorf("device after enabling = %d", r.Code)
	}

	// Promoted: the old session ends, the new one is an administrator's.
	if r := root.do("PUT", url, map[string]any{"isAdmin": true}); r.Code != 200 {
		t.Fatalf("promote = %d", r.Code)
	}
	if r := ann.do("GET", "/api/me", nil); r.Code != 401 {
		t.Errorf("session from before the promotion = %d", r.Code)
	}
	ann = loggedIn(t, a, "ann")
	if r := ann.do("GET", "/api/admin/users", nil); r.Code != 200 {
		t.Errorf("promoted user on an admin route = %d", r.Code)
	}

	// Nobody locks themselves out, so there is always an administrator left.
	for _, body := range []map[string]any{{"isAdmin": false}, {"isAdmin": true, "disabled": true}} {
		if r := root.do("PUT", self, body); r.Code != 400 || r.errorCode() != "self" {
			t.Errorf("changing my own access with %v = %d %s", body, r.Code, r.errorCode())
		}
	}
	if r := root.do("PUT", self, map[string]any{"isAdmin": true, "quota": 5000}); r.Code != 200 {
		t.Errorf("my own quota = %d %s", r.Code, r.Body)
	}
	if r := root.do("GET", "/api/me", nil); r.Code != 200 {
		t.Errorf("my session after changing my quota = %d", r.Code)
	}
	if r := root.do("PUT", "/api/admin/users/999", map[string]any{}); r.Code != 404 {
		t.Errorf("unknown user = %d", r.Code)
	}

	// Each change is in the log once, with what changed; a save that changes nothing is not.
	all, _ := root.audit("/api/admin/audit")
	var updates []string
	for _, e := range all {
		if e.Action == "user_update" {
			delete(e.Detail, "user")
			updates = append(updates, fmt.Sprint(e.Detail))
		}
	}
	want := "map[quota:5000 username:root] map[admin:true username:ann] map[disabled:false username:ann] map[disabled:true username:ann] map[quota:<nil> username:ann] map[quota:10 username:ann]"
	if got := strings.Join(updates, " "); got != want {
		t.Errorf("user_update entries:\n got %s\nwant %s", got, want)
	}
}

func TestAdminResetsPassword(t *testing.T) {
	a := newTestApp(t)
	rootID := mustCreateUser(t, a, "root", true, false)
	annID := mustCreateUser(t, a, "ann", false, false)
	root, ann := loggedIn(t, a, "root"), loggedIn(t, a, "ann")
	d := connect(t, a, ann, "laptop")

	var out struct{ TemporaryPassword string }
	r := root.do("POST", fmt.Sprintf("/api/admin/users/%d/reset-password", annID), nil)
	if r.Code != 200 {
		t.Fatalf("reset = %d %s", r.Code, r.Body)
	}
	r.decode(t, &out)
	if r := ann.do("GET", "/api/me", nil); r.Code != 401 {
		t.Errorf("session after a reset = %d", r.Code)
	}
	if r := newClient(t, a).login("ann", goodPassword); r.Code != 401 {
		t.Errorf("old password after a reset = %d", r.Code)
	}
	// The user is told, once, and must choose a new password.
	c := newClient(t, a)
	var me struct {
		User   userInfo
		Notice string
	}
	c.login("ann", out.TemporaryPassword).decode(t, &me)
	if !me.User.MustChangePassword || !strings.Contains(me.Notice, "reset by an administrator") {
		t.Errorf("login after a reset: %+v", me)
	}
	// Devices are not touched by a password reset.
	if r := d.do("GET", "/api/sync/v1/config", nil); r.Code != 200 {
		t.Errorf("device after a reset = %d", r.Code)
	}
	if r := root.do("POST", fmt.Sprintf("/api/admin/users/%d/reset-password", rootID), nil); r.Code != 400 || r.errorCode() != "self" {
		t.Errorf("resetting my own password = %d %s", r.Code, r.errorCode())
	}
	if r := root.do("POST", "/api/admin/users/999/reset-password", nil); r.Code != 404 {
		t.Errorf("unknown user = %d", r.Code)
	}
}

func TestDeleteUserHoldsFilesFor30Days(t *testing.T) {
	a := newTestApp(t)
	rootID := mustCreateUser(t, a, "root", true, false)
	annID := mustCreateUser(t, a, "ann", false, false)
	benID := mustCreateUser(t, a, "ben", false, false)
	root, ann, ben := loggedIn(t, a, "root"), loggedIn(t, a, "ann"), loggedIn(t, a, "ben")
	now := time.Date(2026, 11, 12, 12, 0, 0, 0, time.UTC)
	a.admin.SetClock(func() time.Time { return now })
	var annVol int64
	a.db.R.QueryRow("SELECT volume_id FROM users WHERE id = ?", annID).Scan(&annVol)

	// Ann has files, a trashed file, a device with a folder, a link, an
	// upload in progress, and a seat in a space she shares with ben.
	ann.mustUpload("me", "Docs/thesis.txt", "years of work")
	ann.mustUpload("me", "old.txt", "binned")
	ann.del("me", "old.txt")
	d := connect(t, a, ann, "laptop")
	ann.mapFolder(d, "me", "Docs", "Docs")
	link := ann.mustSend(map[string]any{"uploads": []map[string]string{{"uploadId": ann.staged("shared"), "name": "s.txt"}}})
	ann.staged("half")
	var sp spaceInfo
	root.do("POST", "/api/admin/spaces", map[string]any{"name": "Trip", "members": []map[string]any{{"userId": annID, "canWrite": true}, {"userId": benID, "canWrite": true}}}).decode(t, &sp)
	space := fmt.Sprint(sp.ID)
	ann.mustUpload(space, "from-ann.txt", "stays")
	ben.mustUpload("me", "bens.txt", "ben's own")

	url := fmt.Sprintf("/api/admin/users/%d", annID)
	for _, confirm := range []string{"", "ben", "ann2", fmt.Sprint(annID)} {
		if r := root.do("DELETE", url, map[string]string{"confirm": confirm}); r.Code != 400 || r.errorCode() != "not_confirmed" {
			t.Errorf("delete confirmed with %q = %d %s", confirm, r.Code, r.errorCode())
		}
	}
	if r := root.do("DELETE", fmt.Sprintf("/api/admin/users/%d", rootID), map[string]string{"confirm": "root"}); r.Code != 400 || r.errorCode() != "self" {
		t.Errorf("deleting myself = %d %s", r.Code, r.errorCode())
	}
	if got := ann.download("me", "Docs/thesis.txt").Body.String(); got != "years of work" {
		t.Fatalf("the account was touched by a rejected delete: %q", got)
	}

	if r := root.do("DELETE", url, map[string]string{"confirm": "ann"}); r.Code != 204 {
		t.Fatalf("delete = %d %s", r.Code, r.Body)
	}
	// Everything of hers stops at once.
	if r := ann.do("GET", "/api/me", nil); r.Code != 401 {
		t.Errorf("deleted user's session = %d", r.Code)
	}
	if r := newClient(t, a).login("ann", goodPassword); r.Code != 401 {
		t.Errorf("deleted user's login = %d", r.Code)
	}
	if r := d.do("GET", "/api/sync/v1/config", nil); r.Code != 401 {
		t.Errorf("deleted user's device = %d", r.Code)
	}
	if r := newClient(t, a).do("GET", link.send(""), nil); r.Code != 404 {
		t.Errorf("deleted user's link = %d", r.Code)
	}
	for _, q := range []string{
		"SELECT count(*) FROM users WHERE username = 'ann'", "SELECT count(*) FROM sessions WHERE user_id = ?1", "SELECT count(*) FROM devices WHERE user_id = ?1",
		"SELECT count(*) FROM device_folders", "SELECT count(*) FROM transfers WHERE user_id = ?1", "SELECT count(*) FROM transfer_files",
		"SELECT count(*) FROM space_members WHERE user_id = ?1", "SELECT count(*) FROM uploads",
		fmt.Sprintf("SELECT count(*) FROM volumes WHERE id = %d", annVol), fmt.Sprintf("SELECT count(*) FROM entries WHERE volume_id = %d", annVol),
		fmt.Sprintf("SELECT count(*) FROM trash WHERE volume_id = %d", annVol),
	} {
		if n := count(t, a, q, annID); n != 0 {
			t.Errorf("%d rows left: %s", n, q)
		}
	}
	for _, dir := range []string{"transfers", "tmp"} {
		if left, _ := os.ReadDir(filepath.Join(a.cfg.DataDir, dir)); len(left) != 0 {
			t.Errorf("%d entries left in %s/", len(left), dir)
		}
	}
	if _, ok := root.users()["ann"]; ok {
		t.Error("the deleted user is still listed")
	}
	if r := root.do("DELETE", url, map[string]string{"confirm": "ann"}); r.Code != 404 {
		t.Errorf("deleting twice = %d", r.Code)
	}
	// What she put in a shared space belongs to the space, and stays.
	if got := ben.download(space, "from-ann.txt").Body.String(); got != "stays" {
		t.Errorf("her file in the shared space: %q", got)
	}
	if got := ben.download("me", "bens.txt").Body.String(); got != "ben's own" {
		t.Errorf("another user's file: %q", got)
	}

	// Her files are held, whole and readable, outside volumes/.
	held := filepath.Join(a.cfg.DataDir, "trash-users", fmt.Sprintf("user-%d-%d", annVol, now.Unix()))
	if got, err := os.ReadFile(filepath.Join(held, "files", "Docs", "thesis.txt")); err != nil || string(got) != "years of work" {
		t.Errorf("held file = %q, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(a.cfg.DataDir, "volumes", fmt.Sprint(annVol))); !os.IsNotExist(err) {
		t.Errorf("volumes/%d still exists (%v)", annVol, err)
	}

	// The log keeps what she did, under a number nobody else will get.
	all, _ := root.audit("/api/admin/audit")
	var hers int
	var deletion auditEntry
	for _, e := range all {
		if e.Action == "user_delete" {
			deletion = e
		}
		if e.UserID != nil && *e.UserID == annID {
			hers++
			if e.Username != "" {
				t.Errorf("entry of a deleted user is named %q", e.Username)
			}
		}
	}
	if hers == 0 || deletion.Username != "root" || deletion.Detail["username"] != "ann" {
		t.Errorf("audit after the delete: %d of hers, deletion %+v", hers, deletion)
	}
	// A new "ann" is a stranger: new number, empty volume, empty history.
	var again created
	root.do("POST", "/api/admin/users", map[string]any{"username": "ann"}).decode(t, &again)
	if again.User.ID <= benID || again.User.Used != 0 {
		t.Errorf("new ann = %+v (old ID %d)", again.User, annID)
	}
	c := newClient(t, a)
	c.login("ann", again.TemporaryPassword)
	c.do("POST", "/api/me/password", map[string]string{"currentPassword": again.TemporaryPassword, "newPassword": goodPassword})
	if got := c.names("me", ""); got != "" {
		t.Errorf("the new ann sees %q", got)
	}
	mine, _ := c.audit("/api/me/audit")
	if got := actions(mine); got != "password_change login" {
		t.Errorf("the new ann's history = %q", got)
	}
	if err := a.Rescan(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := count(t, a, "SELECT count(*) FROM entries WHERE path LIKE '%thesis%'"); n != 0 {
		t.Error("the held files were indexed again by a rescan")
	}

	// Held for 30 days, then erased.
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
}

// A user who never stored a file has no directory; deleting must still work.
func TestDeleteUserWithoutFiles(t *testing.T) {
	a := newTestApp(t)
	mustCreateUser(t, a, "root", true, false)
	id := mustCreateUser(t, a, "ann", false, true)
	root := loggedIn(t, a, "root")
	if r := root.do("DELETE", fmt.Sprintf("/api/admin/users/%d", id), map[string]string{"confirm": " Ann "}); r.Code != 204 {
		t.Fatalf("delete = %d %s", r.Code, r.Body)
	}
	if n := count(t, a, "SELECT count(*) FROM users") + count(t, a, "SELECT count(*) FROM volumes"); n != 2 {
		t.Errorf("%d users + volumes left, want root and its volume", n)
	}
}

func TestAuditViews(t *testing.T) {
	a := newTestApp(t)
	mustCreateUser(t, a, "root", true, false)
	annID := mustCreateUser(t, a, "ann", false, false)
	root, ann := loggedIn(t, a, "root"), loggedIn(t, a, "ann")
	newClient(t, a).login("ann", "wrong-password-here")
	newClient(t, a).login("ghost", "wrong-password-here")
	root.do("POST", "/api/admin/spaces", map[string]any{"name": "Trip"})

	// Mine: what I did, and what was tried in my name. Nothing of anyone else's.
	mine, more := ann.audit("/api/me/audit")
	if got := actions(mine); got != "login_failed login" || more {
		t.Errorf("ann's own log = %q (more %v)", got, more)
	}
	for _, e := range mine {
		if e.Username != "ann" {
			t.Errorf("entry in ann's log belongs to %q", e.Username)
		}
	}
	// "user" is an administrator's filter; it does nothing for anyone else.
	if other, _ := ann.audit("/api/me/audit?user=1"); actions(other) != actions(mine) {
		t.Errorf("ann with user=1 sees %q", actions(other))
	}
	if r := ann.do("GET", "/api/admin/audit", nil); r.Code != 403 {
		t.Errorf("global log as a user = %d", r.Code)
	}

	all, _ := root.audit("/api/admin/audit")
	if got := actions(all); got != "space_create login_failed login_failed login login" {
		t.Errorf("global log = %q", got)
	}
	if all[1].UserID != nil || all[1].Username != "" || all[1].Detail["username"] != "ghost" {
		t.Errorf("failed login of an unknown name: %+v", all[1])
	}
	hers, _ := root.audit(fmt.Sprintf("/api/admin/audit?user=%d", annID))
	if actions(hers) != actions(mine) {
		t.Errorf("filtered by ann = %q", actions(hers))
	}

	// Paging: 100 at a time, each page continuing where the last ended.
	for i := 0; i < 150; i++ {
		a.audit.Record(t.Context(), annID, "100.64.0.9", "test", map[string]any{"n": i})
	}
	page, more := ann.audit("/api/me/audit")
	if len(page) != 100 || !more {
		t.Fatalf("first page = %d entries, more %v", len(page), more)
	}
	rest, more := ann.audit(fmt.Sprintf("/api/me/audit?before=%d", page[99].ID))
	if len(rest) != 52 || more || rest[0].ID >= page[99].ID || rest[51].Action != "login" {
		t.Errorf("second page = %d entries, more %v", len(rest), more)
	}
}

func TestSystemAndStatus(t *testing.T) {
	a := newTestApp(t)
	mustCreateUser(t, a, "root", true, false)
	mustCreateUser(t, a, "ann", false, false)
	root, ann := loggedIn(t, a, "root"), loggedIn(t, a, "ann")

	var sys struct {
		Version                    string
		UptimeSeconds, MemoryBytes int64
		DiskTotal, DiskFree        int64
		DiskAlmostFull             bool
		Rescan                     struct {
			Running    bool
			FinishedAt int64
			Error      string
		}
	}
	read := func() {
		t.Helper()
		if r := root.do("GET", "/api/admin/system", nil); r.Code != 200 {
			t.Fatalf("system = %d %s", r.Code, r.Body)
		} else {
			r.decode(t, &sys)
		}
	}
	read()
	if sys.Version != "test" || sys.MemoryBytes <= 0 || sys.DiskTotal <= 0 || sys.DiskFree < 0 || sys.DiskFree > sys.DiskTotal || sys.Rescan.Running || sys.Rescan.FinishedAt != 0 {
		t.Errorf("system = %+v", sys)
	}

	// Every user learns whether the disk is nearly full, and nothing more.
	r := ann.do("GET", "/api/status", nil)
	if got := strings.TrimSpace(r.Body.String()); r.Code != 200 || got != fmt.Sprintf(`{"diskAlmostFull":%v}`, sys.DiskAlmostFull) {
		t.Errorf("status = %d %s", r.Code, got)
	}
	if r := newClient(t, a).do("GET", "/api/status", nil); r.Code != 401 {
		t.Errorf("status without a session = %d", r.Code)
	}
	for _, c := range []struct {
		total, free int64
		want        bool
	}{{100, 11, false}, {100, 10, false}, {100, 9, true}, {100, 0, true}, {0, 0, false}} {
		if got := admin.DiskAlmostFull(c.total, c.free); got != c.want {
			t.Errorf("almost full with %d of %d free = %v", c.free, c.total, got)
		}
	}

	// Rescan storage: a file put on the disk by hand shows up.
	ann.mustUpload("me", "a.txt", "a")
	var vol int64
	a.db.R.QueryRow("SELECT volume_id FROM users WHERE username = 'ann'").Scan(&vol)
	if err := os.WriteFile(filepath.Join(a.cfg.DataDir, "volumes", fmt.Sprint(vol), "files", "by-hand.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := root.do("POST", "/api/admin/rescan", nil); r.Code != 202 {
		t.Fatalf("rescan = %d %s", r.Code, r.Body)
	}
	for i := 0; i < 500; i++ {
		if read(); !sys.Rescan.Running && sys.Rescan.FinishedAt != 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if sys.Rescan.Running || sys.Rescan.FinishedAt == 0 || sys.Rescan.Error != "" {
		t.Fatalf("rescan did not finish cleanly: %+v", sys.Rescan)
	}
	if got := ann.names("me", ""); got != "a.txt by-hand.txt" {
		t.Errorf("after the rescan ann has %q", got)
	}
	all, _ := root.audit("/api/admin/audit")
	if all[0].Action != "rescan" {
		t.Errorf("newest audit entry = %q", all[0].Action)
	}
}
