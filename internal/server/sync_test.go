package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"
)

// device is a stand-in for the nook-sync daemon: a bearer token, no cookies,
// none of the headers a browser sends.
type device struct {
	t     *testing.T
	h     http.Handler
	token string
	id    int64
}

func (d *device) raw(method, path string, body []byte, hdr map[string]string) response {
	d.t.Helper()
	r := httptest.NewRequest(method, path, bytes.NewReader(body))
	r.RemoteAddr = "100.64.0.21:50000"
	if d.token != "" {
		r.Header.Set("Authorization", "Bearer "+d.token)
	}
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	d.h.ServeHTTP(w, r)
	return response{w}
}

func (d *device) do(method, path string, body any) response {
	d.t.Helper()
	var js []byte
	if body != nil {
		js, _ = json.Marshal(body)
	}
	return d.raw(method, path, js, nil)
}

// connect runs the whole enrollment: the daemon asks, owner approves in the
// browser, the daemon collects its token.
func connect(t *testing.T, a *App, owner *client, name string) *device {
	t.Helper()
	d := &device{t: t, h: a.PrivateHandler()}
	var start struct{ EnrollID, Code, PollSecret string }
	if r := d.do("POST", "/api/sync/v1/enroll", map[string]string{"name": name, "platform": "linux", "version": "0.1"}); r.Code != 201 {
		t.Fatalf("enroll = %d %s", r.Code, r.Body)
	} else {
		r.decode(t, &start)
	}
	if r := owner.do("POST", "/api/sync/enrollments/"+start.Code+"/approve", nil); r.Code != 204 {
		t.Fatalf("approve = %d %s", r.Code, r.Body)
	}
	var done struct {
		Status, Token string
		DeviceID      int64
	}
	r := d.do("POST", "/api/sync/v1/enroll/"+start.EnrollID+"/poll", map[string]string{"pollSecret": start.PollSecret})
	r.decode(t, &done)
	if r.Code != 200 || done.Status != "approved" || len(done.Token) != 43 {
		t.Fatalf("poll after approval = %d %s", r.Code, r.Body)
	}
	d.token, d.id = done.Token, done.DeviceID
	return d
}

// mapFolder adds a synced folder from the browser and returns its ID.
func (c *client) mapFolder(d *device, vol, path, localDir string) int64 {
	c.t.Helper()
	var out struct{ ID int64 }
	r := c.do("POST", fmt.Sprintf("/api/sync/devices/%d/folders", d.id), map[string]string{"vol": vol, "path": path, "localDir": localDir})
	if r.Code != 201 {
		c.t.Fatalf("add folder = %d %s", r.Code, r.Body)
	}
	r.decode(c.t, &out)
	return out.ID
}

type syncEntry struct {
	Path, Sha256 string
	IsDir        bool
	Size, Seq    int64
	Deleted      bool
}

type changeSet struct {
	Entries   []syncEntry
	LatestSeq int64
	More      bool
}

func (cs changeSet) String() string {
	var out []string
	for _, e := range cs.Entries {
		s := e.Path
		if e.IsDir {
			s += "/"
		}
		if e.Deleted {
			s = "-" + s
		}
		out = append(out, s)
	}
	return strings.Join(out, " ")
}

func (d *device) folder(id int64, suffix string) string {
	return fmt.Sprintf("/api/sync/v1/folders/%d%s", id, suffix)
}

func (d *device) changes(folder, since int64) changeSet {
	d.t.Helper()
	var cs changeSet
	r := d.do("GET", d.folder(folder, fmt.Sprintf("/changes?since=%d", since)), nil)
	if r.Code != 200 {
		d.t.Fatalf("changes = %d %s", r.Code, r.Body)
	}
	r.decode(d.t, &cs)
	return cs
}

// put uploads content and commits it at path on top of base ("" = new file).
func (d *device) put(folder int64, path, content, base string, extra map[string]any) response {
	d.t.Helper()
	var up struct{ ID string }
	r := d.do("POST", d.folder(folder, "/uploads"), map[string]any{"size": len(content), "path": path})
	if r.Code != 201 {
		return r
	}
	r.decode(d.t, &up)
	if len(content) > 0 {
		if r := d.raw("PUT", "/api/sync/v1/uploads/"+up.ID, []byte(content), map[string]string{"Upload-Offset": "0"}); r.Code != 200 {
			return r
		}
	}
	body := map[string]any{"uploadId": up.ID, "path": path, "baseSha256": base}
	for k, v := range extra {
		body[k] = v
	}
	return d.do("POST", d.folder(folder, "/commit"), body)
}

func TestDeviceEnrollment(t *testing.T) {
	a := newTestApp(t)
	now := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	a.sync.SetClock(func() time.Time { return now })
	mustCreateUser(t, a, "ann", false, false)
	mustCreateUser(t, a, "ben", false, false)
	ann, ben := loggedIn(t, a, "ann"), loggedIn(t, a, "ben")
	d := &device{t: t, h: a.PrivateHandler()}

	type started struct {
		EnrollID, Code, PollSecret, ApproveURL string
		ExpiresIn                              int
	}
	start := func() started {
		t.Helper()
		var s started
		r := d.do("POST", "/api/sync/v1/enroll", map[string]string{"name": "ann-laptop", "platform": "linux", "version": "0.1.0"})
		if r.Code != 201 {
			t.Fatalf("enroll = %d %s", r.Code, r.Body)
		}
		r.decode(t, &s)
		return s
	}
	poll := func(s started, secret string) response {
		return d.do("POST", "/api/sync/v1/enroll/"+s.EnrollID+"/poll", map[string]string{"pollSecret": secret})
	}

	s := start()
	if !regexp.MustCompile(`^[A-HJKMNP-Z2-9]{4}-[A-HJKMNP-Z2-9]{4}$`).MatchString(s.Code) || s.ApproveURL != "http://example.com/devices/approve/"+s.Code || s.ExpiresIn != 600 {
		t.Errorf("enrollment = %+v", s)
	}
	// Nothing is granted yet.
	if r := poll(s, s.PollSecret); r.Code != 200 || !strings.Contains(r.Body.String(), `"pending"`) || strings.Contains(r.Body.String(), "token") {
		t.Errorf("poll before approval = %d %s", r.Code, r.Body)
	}
	if r := poll(s, "not-the-secret"); r.Code != 404 {
		t.Errorf("poll with a wrong secret = %d", r.Code)
	}
	if n := count(t, a, "SELECT count(*) FROM devices"); n != 0 {
		t.Errorf("%d devices before any approval", n)
	}

	// The approval page: sign-in required, shows the same code and the name.
	if r := newClient(t, a).do("GET", "/api/sync/enrollments/"+s.Code, nil); r.Code != 401 {
		t.Errorf("anonymous enrollment info = %d", r.Code)
	}
	if r := newClient(t, a).do("POST", "/api/sync/enrollments/"+s.Code+"/approve", nil); r.Code != 401 {
		t.Errorf("anonymous approval = %d", r.Code)
	}
	var info struct{ Code, Name, Platform string }
	r := ann.do("GET", "/api/sync/enrollments/"+strings.ToLower(strings.ReplaceAll(s.Code, "-", "")), nil) // typed by hand
	r.decode(t, &info)
	if r.Code != 200 || info.Code != s.Code || info.Name != "ann-laptop" || info.Platform != "linux" {
		t.Errorf("enrollment info = %d %s", r.Code, r.Body)
	}
	if strings.Contains(r.Body.String(), s.PollSecret) || strings.Contains(r.Body.String(), s.EnrollID) {
		t.Error("the approval page is told the poll secret or the enrollment ID")
	}
	if r := ann.do("GET", "/api/sync/enrollments/AAAA-AAAA", nil); r.Code != 404 {
		t.Errorf("unknown code = %d", r.Code)
	}

	// Ann approves: the device is hers. The token comes once.
	if r := ann.do("POST", "/api/sync/enrollments/"+s.Code+"/approve", nil); r.Code != 204 {
		t.Fatalf("approve = %d %s", r.Code, r.Body)
	}
	if r := ben.do("POST", "/api/sync/enrollments/"+s.Code+"/approve", nil); r.Code != 404 {
		t.Errorf("approving an already approved code = %d", r.Code)
	}
	var done struct {
		Status, Token, User string
		DeviceID            int64
	}
	r = poll(s, s.PollSecret)
	r.decode(t, &done)
	if r.Code != 200 || done.Status != "approved" || len(done.Token) != 43 || done.User != "ann" {
		t.Fatalf("poll after approval = %d %s", r.Code, r.Body)
	}
	if r := poll(s, s.PollSecret); r.Code != 404 {
		t.Errorf("second poll after approval = %d, want 404 (the token is handed out once)", r.Code)
	}
	if n := count(t, a, "SELECT count(*) FROM devices WHERE user_id = (SELECT id FROM users WHERE username = 'ann') AND name = 'ann-laptop'"); n != 1 {
		t.Errorf("%d devices for ann, want 1", n)
	}
	if n := count(t, a, "SELECT count(*) FROM devices WHERE token_hash = ?", done.Token); n != 0 {
		t.Error("the device token is stored as it is")
	}
	if n := count(t, a, "SELECT count(*) FROM device_enrollments"); n != 0 {
		t.Errorf("%d enrollments left", n)
	}
	for _, action := range []string{"device_approve", "device_enroll"} {
		if n := count(t, a, "SELECT count(*) FROM audit_log WHERE action = ?", action); n != 1 {
			t.Errorf("%d audit rows for %s", n, action)
		}
	}

	// Cancel ("not my device"): the daemon's next poll finds nothing.
	s = start()
	if r := ann.do("DELETE", "/api/sync/enrollments/"+s.Code, nil); r.Code != 204 {
		t.Errorf("cancel = %d", r.Code)
	}
	if r := poll(s, s.PollSecret); r.Code != 404 {
		t.Errorf("poll after a cancel = %d", r.Code)
	}

	// Ten minutes to approve.
	s = start()
	now = now.Add(9 * time.Minute)
	if r := ann.do("GET", "/api/sync/enrollments/"+s.Code, nil); r.Code != 200 {
		t.Errorf("info a minute before expiry = %d", r.Code)
	}
	now = now.Add(2 * time.Minute)
	if r := ann.do("POST", "/api/sync/enrollments/"+s.Code+"/approve", nil); r.Code != 404 {
		t.Errorf("approving an expired code = %d", r.Code)
	}
	if r := poll(s, s.PollSecret); r.Code != 404 {
		t.Errorf("poll after expiry = %d", r.Code)
	}
	if err := a.sync.Purge(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := count(t, a, "SELECT count(*) FROM device_enrollments"); n != 0 {
		t.Errorf("%d expired enrollments survived the purge", n)
	}

	// Guessing codes is slowed down per user, and starting enrollments per address.
	a.sync.SetClock(func() time.Time { return now })
	last := 0
	for range 7 {
		last = ben.do("GET", "/api/sync/enrollments/ZZZZ-ZZZZ", nil).Code
	}
	if last != 429 {
		t.Errorf("after many wrong codes = %d, want 429", last)
	}
	for range 11 {
		last = d.do("POST", "/api/sync/v1/enroll", map[string]string{"name": "x", "platform": "linux"}).Code
	}
	if last != 429 {
		t.Errorf("the 11th enrollment from one address = %d, want 429", last)
	}
	// Bad input.
	a.sync.SetClock(func() time.Time { return now })
	for name, body := range map[string]map[string]string{
		"no platform":   {"name": "x"},
		"odd platform":  {"name": "x", "platform": "Li nux"},
		"unknown field": {"name": "x", "platform": "linux", "user": "ann"},
	} {
		if r := d.do("POST", "/api/sync/v1/enroll", body); r.Code != 400 {
			t.Errorf("enroll with %s = %d", name, r.Code)
		}
	}
}

// A device is its token and nothing else; a browser session is not a device.
func TestDeviceAuthentication(t *testing.T) {
	a := newTestApp(t)
	annID := mustCreateUser(t, a, "ann", false, false)
	ann := loggedIn(t, a, "ann")
	d := connect(t, a, ann, "laptop")

	if r := d.do("GET", "/api/sync/v1/config", nil); r.Code != 200 {
		t.Fatalf("config with the token = %d %s", r.Code, r.Body)
	}
	// The session cookie does not open device routes...
	if r := ann.do("GET", "/api/sync/v1/config", nil); r.Code != 401 || r.errorCode() != "invalid_token" {
		t.Errorf("device route with a session cookie = %d %s", r.Code, r.errorCode())
	}
	// ...and the device token does not open anything else.
	for _, path := range []string{"/api/me", "/api/files?vol=me", "/api/sync/devices", "/api/volumes", "/api/transfers"} {
		if r := d.do("GET", path, nil); r.Code != 401 {
			t.Errorf("GET %s with a device token = %d, want 401", path, r.Code)
		}
	}
	// "almost" differs from the real token in its first character. (Replacing
	// the last one with a fixed letter gave the real token back one time in 16:
	// the last character of 32 bytes in base64 has only 16 possible values.)
	first := "A"
	if d.token[0] == 'A' {
		first = "B"
	}
	for name, token := range map[string]string{"none": "", "garbage": strings.Repeat("x", 43), "short": "abc", "almost": first + d.token[1:]} {
		bad := &device{t: t, h: d.h, token: token}
		for _, path := range []string{"/api/sync/v1/config", "/api/sync/v1/folders/1/changes?since=0"} {
			if r := bad.do("GET", path, nil); r.Code != 401 {
				t.Errorf("GET %s with token %q = %d, want 401", path, name, r.Code)
			}
		}
		if r := bad.do("POST", "/api/sync/v1/status", map[string]any{}); r.Code != 401 {
			t.Errorf("status with token %q = %d", name, r.Code)
		}
	}

	// The owner's account being disabled stops the device at once.
	a.db.W.Exec("UPDATE users SET disabled = 1 WHERE id = ?", annID)
	if r := d.do("GET", "/api/sync/v1/config", nil); r.Code != 403 || r.errorCode() != "account_disabled" {
		t.Errorf("device of a disabled user = %d %s", r.Code, r.errorCode())
	}
	a.db.W.Exec("UPDATE users SET disabled = 0 WHERE id = ?", annID)

	// Rename and revoke, from the browser.
	if r := ann.do("PUT", fmt.Sprintf("/api/sync/devices/%d", d.id), map[string]string{"name": "  Work\tlaptop "}); r.Code != 204 {
		t.Errorf("rename = %d %s", r.Code, r.Body)
	}
	var list struct {
		Devices []struct {
			ID      int64
			Name    string
			Online  bool
			Folders []any
		}
		ServerURL string
	}
	ann.do("GET", "/api/sync/devices", nil).decode(t, &list)
	if len(list.Devices) != 1 || list.Devices[0].Name != "Work laptop" || !list.Devices[0].Online || list.ServerURL != "http://example.com" {
		t.Errorf("devices = %+v", list)
	}
	ann.mustUpload("me", "Docs/a.txt", "a")
	folder := ann.mapFolder(d, "me", "Docs", "Docs")
	var held struct{ ID string }
	d.do("POST", d.folder(folder, "/uploads"), map[string]any{"size": 5}).decode(t, &held)
	if r := ann.do("DELETE", fmt.Sprintf("/api/sync/devices/%d", d.id), nil); r.Code != 204 {
		t.Fatalf("revoke = %d %s", r.Code, r.Body)
	}
	if r := d.do("GET", "/api/sync/v1/config", nil); r.Code != 401 {
		t.Errorf("revoked device = %d", r.Code)
	}
	if n := count(t, a, "SELECT count(*) FROM device_folders") + count(t, a, "SELECT count(*) FROM uploads"); n != 0 {
		t.Errorf("%d folders/uploads left after the revoke", n)
	}
	ann.do("GET", "/api/sync/devices", nil).decode(t, &list)
	if len(list.Devices) != 0 {
		t.Errorf("revoked device still listed: %+v", list.Devices)
	}
	if r := ann.do("DELETE", fmt.Sprintf("/api/sync/devices/%d", d.id), nil); r.Code != 404 {
		t.Errorf("revoking twice = %d", r.Code)
	}
}

func TestSyncFolderConfig(t *testing.T) {
	a := newTestApp(t)
	a.sync.SetMaxWait(150 * time.Millisecond)
	mustCreateUser(t, a, "root", true, false)
	annID := mustCreateUser(t, a, "ann", false, false)
	mustCreateUser(t, a, "ben", false, false)
	root, ann, ben := loggedIn(t, a, "root"), loggedIn(t, a, "ann"), loggedIn(t, a, "ben")
	d := connect(t, a, ann, "laptop")
	ann.mustUpload("me", "Docs/Work/plan.txt", "plan")
	ann.mustUpload("me", "Photos/a.jpg", "a")
	ann.mustUpload("me", "file.txt", "not a folder")
	var sp spaceInfo
	root.do("POST", "/api/admin/spaces", map[string]any{"name": "Team", "members": []map[string]any{{"userId": annID, "canWrite": false}}}).decode(t, &sp)
	space := fmt.Sprint(sp.ID)

	type config struct {
		Version    int64
		DeviceName string
		Folders    []struct {
			ID                     int64
			LocalDir, PausedReason string
			Paused                 bool
			BrakeAck               int64
		}
	}
	getConfig := func(query string) (config, time.Duration) {
		t.Helper()
		var c config
		start := time.Now()
		r := d.do("GET", "/api/sync/v1/config"+query, nil)
		if r.Code != 200 {
			t.Fatalf("config = %d %s", r.Code, r.Body)
		}
		r.decode(t, &c)
		return c, time.Since(start)
	}
	c, _ := getConfig("")
	if c.Version != 0 || c.DeviceName != "laptop" || len(c.Folders) != 0 {
		t.Errorf("first config = %+v", c)
	}

	docs := ann.mapFolder(d, "me", "Docs", "Docs")
	c, _ = getConfig("?since=0") // newer than 0: answers at once
	if c.Version != 1 || len(c.Folders) != 1 || c.Folders[0].ID != docs || c.Folders[0].LocalDir != "Docs" || c.Folders[0].Paused {
		t.Errorf("config after adding a folder = %+v", c)
	}
	// Nothing new: the poll is held, then answers with the same version.
	if c, took := getConfig("?since=1"); c.Version != 1 || took < 100*time.Millisecond {
		t.Errorf("idle long-poll: version %d after %v", c.Version, took)
	}
	// A change while waiting wakes it.
	a.sync.SetMaxWait(5 * time.Second)
	woken := make(chan config, 1)
	go func() {
		c, _ := getConfig("?since=1")
		woken <- c
	}()
	time.Sleep(50 * time.Millisecond)
	if r := ann.do("POST", fmt.Sprintf("/api/sync/folders/%d/pause", docs), nil); r.Code != 204 {
		t.Fatalf("pause = %d %s", r.Code, r.Body)
	}
	select {
	case c := <-woken:
		if c.Version != 2 || !c.Folders[0].Paused || c.Folders[0].PausedReason != "user" {
			t.Errorf("config after a pause = %+v", c)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the config long-poll was not woken by a pause")
	}
	a.sync.SetMaxWait(150 * time.Millisecond)

	// What cannot be mapped.
	for name, tc := range map[string]struct {
		body map[string]string
		want int
	}{
		"same local name":         {map[string]string{"vol": "me", "path": "Photos", "localDir": "docs"}, 409},
		"same folder again":       {map[string]string{"vol": "me", "path": "Docs", "localDir": "Docs2"}, 409},
		"a folder inside it":      {map[string]string{"vol": "me", "path": "Docs/Work", "localDir": "Work"}, 409},
		"the volume around it":    {map[string]string{"vol": "me", "path": "", "localDir": "All"}, 409},
		"a file":                  {map[string]string{"vol": "me", "path": "file.txt", "localDir": "f"}, 404},
		"a missing folder":        {map[string]string{"vol": "me", "path": "Nope", "localDir": "Nope"}, 404},
		"a path as local name":    {map[string]string{"vol": "me", "path": "Photos", "localDir": "a/b"}, 400},
		"dot-dot as local name":   {map[string]string{"vol": "me", "path": "Photos", "localDir": ".."}, 400},
		"an absolute local name":  {map[string]string{"vol": "me", "path": "Photos", "localDir": "/etc"}, 400},
		"a Windows drive":         {map[string]string{"vol": "me", "path": "Photos", "localDir": "C:"}, 400},
		"the daemon's own folder": {map[string]string{"vol": "me", "path": "Photos", "localDir": ".Nook"}, 400},
		"a view-only space":       {map[string]string{"vol": space, "path": "", "localDir": "Team"}, 403},
		"somebody else's volume":  {map[string]string{"vol": "999", "path": "", "localDir": "X"}, 404},
	} {
		if r := ann.do("POST", fmt.Sprintf("/api/sync/devices/%d/folders", d.id), tc.body); r.Code != tc.want {
			t.Errorf("mapping %s = %d %s, want %d", name, r.Code, r.Body, tc.want)
		}
	}
	// Other people's devices and folders do not exist.
	for name, r := range map[string]response{
		"add folder": ben.do("POST", fmt.Sprintf("/api/sync/devices/%d/folders", d.id), map[string]string{"vol": "me", "path": "", "localDir": "Mine"}),
		"rename":     ben.do("PUT", fmt.Sprintf("/api/sync/devices/%d", d.id), map[string]string{"name": "pwned"}),
		"revoke":     ben.do("DELETE", fmt.Sprintf("/api/sync/devices/%d", d.id), nil),
		"pause":      ben.do("POST", fmt.Sprintf("/api/sync/folders/%d/pause", docs), nil),
		"resume":     ben.do("POST", fmt.Sprintf("/api/sync/folders/%d/resume", docs), nil),
		"remove":     ben.do("DELETE", fmt.Sprintf("/api/sync/folders/%d", docs), nil),
	} {
		if r.Code != 404 {
			t.Errorf("ben: %s on ann's device = %d, want 404", name, r.Code)
		}
	}
	if r := ben.do("GET", "/api/sync/devices", nil); strings.Contains(r.Body.String(), "laptop") {
		t.Error("ben's device list shows ann's device")
	}
	if c, _ := getConfig(""); c.Version != 2 || len(c.Folders) != 1 {
		t.Errorf("config after the rejected attempts = %+v", c)
	}

	// A paused folder serves nothing; resumed, it does.
	if r := d.do("GET", d.folder(docs, "/changes?since=0"), nil); r.Code != 409 || r.errorCode() != "paused" {
		t.Errorf("changes of a paused folder = %d %s", r.Code, r.errorCode())
	}
	ann.do("POST", fmt.Sprintf("/api/sync/folders/%d/resume", docs), nil)
	if got := d.changes(docs, 0).String(); got != "Work/ Work/plan.txt" {
		t.Errorf("changes after resume = %q", got)
	}

	// Safety brake: the daemon pauses, the owner resumes, the daemon is told
	// the deletions are wanted.
	if r := d.do("POST", d.folder(docs, "/brake"), map[string]int{"deletes": 80, "total": 100}); r.Code != 204 {
		t.Fatalf("brake = %d %s", r.Code, r.Body)
	}
	if c, _ := getConfig(""); !c.Folders[0].Paused || c.Folders[0].PausedReason != "safety_brake" || c.Folders[0].BrakeAck != 0 {
		t.Errorf("config after the brake = %+v", c)
	}
	var list struct {
		Devices []struct {
			Folders []struct {
				Vol, VolName, RemotePath, LocalDir, PausedReason string
				Paused, Available                                bool
				Status                                           *struct {
					State     string
					Pending   int
					LastError string
				}
			}
		}
	}
	ann.do("GET", "/api/sync/devices", nil).decode(t, &list)
	if f := list.Devices[0].Folders[0]; f.Vol != "me" || f.RemotePath != "Docs" || f.PausedReason != "safety_brake" || !f.Available || f.Status != nil {
		t.Errorf("folder as the Sync page sees it = %+v", f)
	}
	ann.do("POST", fmt.Sprintf("/api/sync/folders/%d/resume", docs), nil)
	if c, _ := getConfig(""); c.Folders[0].Paused || c.Folders[0].BrakeAck != 1 {
		t.Errorf("config after resuming from the brake = %+v", c)
	}
	// An ordinary pause and resume does not acknowledge anything.
	ann.do("POST", fmt.Sprintf("/api/sync/folders/%d/pause", docs), nil)
	ann.do("POST", fmt.Sprintf("/api/sync/folders/%d/resume", docs), nil)
	if c, _ := getConfig(""); c.Folders[0].BrakeAck != 1 {
		t.Errorf("brake_ack after an ordinary resume = %d", c.Folders[0].BrakeAck)
	}

	// Status reports show up on the Sync page; a device reports only on its own folders.
	other := connect(t, a, ben, "ben-pc")
	ben.mustUpload("me", "Stuff/x", "x")
	bens := ben.mapFolder(other, "me", "Stuff", "Stuff")
	status := map[string]any{"folders": []map[string]any{
		{"id": docs, "state": "error", "pending": 3, "lastError": "disk full\nline two", "lastSeq": 7, "skipped": []string{"a:b.txt"}},
		{"id": bens, "state": "error", "pending": 9, "lastError": "not yours to say", "lastSeq": 1},
	}}
	if r := d.do("POST", "/api/sync/v1/status", status); r.Code != 204 {
		t.Fatalf("status = %d %s", r.Code, r.Body)
	}
	ann.do("GET", "/api/sync/devices", nil).decode(t, &list)
	if st := list.Devices[0].Folders[0].Status; st == nil || st.State != "error" || st.Pending != 3 || st.LastError != "disk full line two" {
		t.Errorf("reported status = %+v", st)
	}
	if n := count(t, a, "SELECT count(*) FROM device_folders WHERE id = ? AND status IS NOT NULL", bens); n != 0 {
		t.Error("a device changed the status of another device's folder")
	}
	if r := d.do("POST", "/api/sync/v1/status", map[string]any{"folders": []map[string]any{{"id": docs, "state": "hacked"}}}); r.Code != 400 {
		t.Errorf("status with an unknown state = %d", r.Code)
	}

	// Removing the mapping: the daemon is told; the files stay.
	if r := ann.do("DELETE", fmt.Sprintf("/api/sync/folders/%d", docs), nil); r.Code != 204 {
		t.Errorf("remove folder = %d", r.Code)
	}
	if c, _ := getConfig(""); len(c.Folders) != 0 {
		t.Errorf("config after removing the folder = %+v", c)
	}
	if r := d.do("GET", d.folder(docs, "/changes?since=0"), nil); r.Code != 404 || r.errorCode() != "no_folder" {
		t.Errorf("changes of a removed folder = %d %s", r.Code, r.errorCode())
	}
	if got := ann.download("me", "Docs/Work/plan.txt").Body.String(); got != "plan" {
		t.Errorf("the file after un-syncing its folder = %q", got)
	}
}

func TestSyncProtocol(t *testing.T) {
	a := newTestApp(t)
	a.sync.SetMaxWait(150 * time.Millisecond)
	mustCreateUser(t, a, "ann", false, false)
	ann := loggedIn(t, a, "ann")
	d := connect(t, a, ann, "laptop")
	ann.mustUpload("me", "Docs/report.txt", "v1")
	ann.mustUpload("me", "Docs/Sub/deep.txt", "deep")
	ann.do("POST", "/api/files/mkdir", map[string]string{"vol": "me", "path": "Docs/Empty"})
	ann.mustUpload("me", "Docs-other/not-mine.txt", "outside, with a similar name")
	ann.mustUpload("me", "outside.txt", "outside")
	f := ann.mapFolder(d, "me", "Docs", "Docs")

	// First sync: everything in the folder, relative paths, nothing from outside.
	cs := d.changes(f, 0)
	if got := cs.String(); got != "report.txt Sub/ Sub/deep.txt Empty/" || cs.More {
		t.Errorf("first listing = %q (more=%v)", got, cs.More)
	}
	if cs.Entries[0].Sha256 != shaOf("v1") || cs.Entries[0].Size != 2 {
		t.Errorf("entry = %+v", cs.Entries[0])
	}
	cursor := cs.LatestSeq
	if got := d.changes(f, cursor); len(got.Entries) != 0 || got.LatestSeq != cursor {
		t.Errorf("nothing changed, yet: %+v", got)
	}
	// Pages.
	page := changeSet{}
	d.do("GET", d.folder(f, "/changes?since=0&limit=2"), nil).decode(t, &page)
	if page.String() != "report.txt Sub/" || !page.More {
		t.Errorf("first page = %q more=%v", page.String(), page.More)
	}
	d.do("GET", d.folder(f, fmt.Sprintf("/changes?since=%d&limit=2", page.Entries[1].Seq)), nil).decode(t, &page)
	if page.String() != "Sub/deep.txt Empty/" || page.More {
		t.Errorf("second page = %q more=%v", page.String(), page.More)
	}

	// Download, with the hash to verify against; ranges work.
	r := d.do("GET", d.folder(f, "/file"+q("path", "Sub/deep.txt")), nil)
	if r.Code != 200 || r.Body.String() != "deep" || r.Header().Get("X-Sha256") != shaOf("deep") {
		t.Errorf("file = %d %q sha %q", r.Code, r.Body, r.Header().Get("X-Sha256"))
	}
	if r := d.raw("GET", d.folder(f, "/file"+q("path", "Sub/deep.txt")), nil, map[string]string{"Range": "bytes=2-"}); r.Code != 206 || r.Body.String() != "ep" {
		t.Errorf("ranged file = %d %q", r.Code, r.Body)
	}
	// The folder is the boundary.
	for _, path := range []string{"../outside.txt", "../Docs-other/not-mine.txt", "/outside.txt", "Sub/../../outside.txt", "", "Sub"} {
		if r := d.do("GET", d.folder(f, "/file"+q("path", path)), nil); r.Code != 400 && r.Code != 404 {
			t.Errorf("file %q = %d %q", path, r.Code, r.Body)
		} else if strings.Contains(r.Body.String(), "outside") {
			t.Errorf("file %q leaked content", path)
		}
	}

	// Waiting: a change made in the browser wakes the daemon.
	a.sync.SetMaxWait(5 * time.Second)
	woken := make(chan response, 1)
	go func() { woken <- d.do("GET", d.folder(f, fmt.Sprintf("/wait?since=%d", cursor)), nil) }()
	time.Sleep(50 * time.Millisecond)
	ann.upload("me", "Docs/report.txt", "v2 from the web", true)
	select {
	case r := <-woken:
		if r.Code != 200 || !strings.Contains(r.Body.String(), `"changed":true`) {
			t.Errorf("wait = %d %s", r.Code, r.Body)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the wait long-poll was not woken by an upload")
	}
	a.sync.SetMaxWait(150 * time.Millisecond)
	cs = d.changes(f, cursor)
	if cs.String() != "report.txt" || cs.Entries[0].Sha256 != shaOf("v2 from the web") {
		t.Errorf("changes after the web edit = %q", cs.String())
	}
	cursor = cs.LatestSeq
	if r := d.do("GET", d.folder(f, fmt.Sprintf("/wait?since=%d", cursor)), nil); r.Code != 200 || !strings.Contains(r.Body.String(), `"changed":false`) {
		t.Errorf("idle wait = %d %s", r.Code, r.Body)
	}

	// Optimistic concurrency. The daemon still has v1 as its base.
	r = d.put(f, "report.txt", "edited on the laptop", shaOf("v1"), nil)
	var conflict struct {
		Current *syncEntry
	}
	r.decode(t, &conflict)
	if r.Code != 409 || r.errorCode() != "conflict" || conflict.Current == nil || conflict.Current.Sha256 != shaOf("v2 from the web") || conflict.Current.Path != "report.txt" {
		t.Errorf("commit on a stale base = %d %s", r.Code, r.Body)
	}
	if got := ann.download("me", "Docs/report.txt").Body.String(); got != "v2 from the web" {
		t.Fatalf("a stale commit overwrote the server's version: %q", got)
	}
	// "New file" where one exists, in any capitals: refused too.
	for _, path := range []string{"report.txt", "REPORT.TXT"} {
		if r := d.put(f, path, "x", "", nil); r.Code != 409 || r.errorCode() != "conflict" {
			t.Errorf("creating %s over the existing file = %d %s", path, r.Code, r.errorCode())
		}
	}
	// An edit of a file that is gone, or that is a folder.
	if r := d.put(f, "ghost.txt", "x", shaOf("whatever"), nil); r.Code != 409 || strings.Contains(r.Body.String(), `"current":{`) {
		t.Errorf("edit of a missing file = %d %s", r.Code, r.Body)
	}
	if r := d.put(f, "Sub", "x", "", nil); r.Code != 409 {
		t.Errorf("a file over a folder = %d", r.Code)
	}
	// The conflict copy, then the edit on the right base, then a new file in a new folder.
	if r := d.put(f, "report (conflict laptop 2026-11-11 1200).txt", "edited on the laptop", "", map[string]any{"conflictOf": "report.txt"}); r.Code != 201 {
		t.Fatalf("conflict copy = %d %s", r.Code, r.Body)
	}
	if r := d.put(f, "report.txt", "v3", shaOf("v2 from the web"), map[string]any{"mtime": 1_700_000_000_000}); r.Code != 201 {
		t.Fatalf("commit on the right base = %d %s", r.Code, r.Body)
	}
	if r := d.put(f, "New/Deeper/fresh.txt", "fresh", "", nil); r.Code != 201 {
		t.Fatalf("new file = %d %s", r.Code, r.Body)
	}
	if got := ann.names("me", "Docs"); got != "Empty/ New/ Sub/ report (conflict laptop 2026-11-11 1200).txt report.txt" {
		t.Errorf("Docs as the browser sees it = %q", got)
	}
	var l listing
	l, _ = ann.list("me", "Docs")
	for _, e := range l.Entries {
		if e.Name == "report.txt" && e.Mtime != 1_700_000_000_000 {
			t.Errorf("mtime of a synced file = %d", e.Mtime)
		}
	}
	// A retried commit (its answer was lost) cannot do harm: the upload is gone.
	if r := d.do("POST", d.folder(f, "/commit"), map[string]any{"uploadId": strings.Repeat("A", 22), "path": "report.txt", "baseSha256": shaOf("v3")}); r.Code != 404 || r.errorCode() != "no_upload" {
		t.Errorf("commit of an unknown upload = %d %s", r.Code, r.errorCode())
	}
	// Traversal in what the daemon names.
	for _, path := range []string{"../escape.txt", "a/../../escape.txt", "", "/abs.txt", "a//b.txt", "CON", "x."} {
		if r := d.put(f, path, "x", "", nil); r.Code != 400 {
			t.Errorf("commit to %q = %d", path, r.Code)
		}
	}
	if got := ann.names("me", ""); got != "Docs/ Docs-other/ outside.txt" {
		t.Errorf("the volume root = %q", got)
	}

	// mkdir: idempotent, and not over a file.
	for range 2 {
		if r := d.do("POST", d.folder(f, "/mkdir"), map[string]string{"path": "Made/By/Daemon"}); r.Code != 204 {
			t.Errorf("mkdir = %d %s", r.Code, r.Body)
		}
	}
	if r := d.do("POST", d.folder(f, "/mkdir"), map[string]string{"path": "report.txt/x"}); r.Code != 409 {
		t.Errorf("mkdir under a file = %d", r.Code)
	}

	// Deleting: same precondition, and into the trash under the device's name.
	if r := d.do("POST", d.folder(f, "/delete"), map[string]string{"path": "report.txt", "baseSha256": shaOf("v1")}); r.Code != 409 || r.errorCode() != "conflict" {
		t.Errorf("delete on a stale base = %d %s", r.Code, r.errorCode())
	}
	if r := d.do("POST", d.folder(f, "/delete"), map[string]string{"path": "Sub", "baseSha256": ""}); r.Code != 409 || r.errorCode() != "not_empty" {
		t.Errorf("delete of a folder with content = %d %s", r.Code, r.errorCode())
	}
	for _, del := range []map[string]string{
		{"path": "report.txt", "baseSha256": shaOf("v3")},
		{"path": "Sub/deep.txt", "baseSha256": shaOf("deep")},
		{"path": "Sub", "baseSha256": ""},
		{"path": "never-existed.txt", "baseSha256": shaOf("x")}, // already gone is fine
	} {
		if r := d.do("POST", d.folder(f, "/delete"), del); r.Code != 204 {
			t.Errorf("delete %s = %d %s", del["path"], r.Code, r.Body)
		}
	}
	tl := ann.trash("me")
	byDevice := 0
	for _, it := range tl.Items {
		if it.DeletedBy == "laptop" && it.ByDevice {
			byDevice++
		}
	}
	if byDevice != 3 {
		t.Errorf("%d trash items labelled with the device, want 3: %+v", byDevice, tl.Items)
	}
	if r := ann.restore("me", ann.trashID("me", "Docs/report.txt")); r.Code != 200 {
		t.Errorf("restoring what the device deleted = %d", r.Code)
	}

	// The daemon sees its own and everybody's changes, deletions included.
	cs = d.changes(f, cursor)
	got := map[string]bool{}
	for _, e := range cs.Entries {
		got[fmt.Sprintf("%s deleted=%v", e.Path, e.Deleted)] = true
	}
	for _, want := range []string{"report.txt deleted=false", "Sub/deep.txt deleted=true", "Sub deleted=true", "New/Deeper/fresh.txt deleted=false", "Made/By/Daemon deleted=false"} {
		if !got[want] {
			t.Errorf("changes lack %q: %v", want, got)
		}
	}

	// The conflict is on the Sync page.
	var conflicts struct {
		Conflicts []struct {
			ID                              int64
			Vol, Path, ConflictPath, Device string
		}
	}
	ann.do("GET", "/api/sync/conflicts", nil).decode(t, &conflicts)
	if len(conflicts.Conflicts) != 1 || conflicts.Conflicts[0].Path != "Docs/report.txt" || conflicts.Conflicts[0].Device != "laptop" || conflicts.Conflicts[0].Vol != "me" {
		t.Fatalf("conflicts = %+v", conflicts)
	}

	// Quota applies to what devices upload.
	a.db.W.Exec("UPDATE volumes SET quota_bytes = 100")
	if r := d.put(f, "big.bin", strings.Repeat("x", 500), "", nil); r.Code != 413 || r.errorCode() != "quota_exceeded" {
		t.Errorf("upload past the quota = %d %s", r.Code, r.errorCode())
	}
	a.db.W.Exec("UPDATE volumes SET quota_bytes = NULL")

	// Forgotten deletions: a daemon that was away longer than the retention
	// is told to start over; one that is current is not.
	old := cursor
	current := d.changes(f, cursor).LatestSeq
	a.db.W.Exec("UPDATE entries SET deleted_at = unixepoch() - 91 * 86400 WHERE deleted = 1")
	if err := a.sync.Purge(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := count(t, a, "SELECT count(*) FROM entries WHERE deleted = 1"); n != 0 {
		t.Errorf("%d tombstones survived the purge", n)
	}
	if r := d.do("GET", d.folder(f, fmt.Sprintf("/changes?since=%d", old)), nil); r.Code != 410 || r.errorCode() != "resync" {
		t.Errorf("changes from before the purge = %d %s", r.Code, r.errorCode())
	}
	if r := d.do("GET", d.folder(f, fmt.Sprintf("/changes?since=%d", current)), nil); r.Code != 200 {
		t.Errorf("changes from a current cursor = %d", r.Code)
	}
	resync := d.changes(f, 0)
	if !resync.contains("report.txt") || !resync.contains("New/Deeper/fresh.txt") {
		t.Errorf("full resync = %q", resync.String())
	}
	for _, e := range resync.Entries {
		if e.Deleted {
			t.Errorf("a full resync lists the deletion of %q", e.Path)
		}
	}
}

func TestConflictResolution(t *testing.T) {
	a := newTestApp(t)
	mustCreateUser(t, a, "ann", false, false)
	mustCreateUser(t, a, "ben", false, false)
	ann, ben := loggedIn(t, a, "ann"), loggedIn(t, a, "ben")
	d := connect(t, a, ann, "laptop")
	ann.do("POST", "/api/files/mkdir", map[string]string{"vol": "me", "path": "Docs"})
	f := ann.mapFolder(d, "me", "Docs", "Docs")

	// conflict makes "<name>.txt" (server's) and its conflict copy (device's).
	conflict := func(name string) int64 {
		t.Helper()
		ann.mustUpload("me", "Docs/"+name+".txt", "server's "+name)
		if r := d.put(f, name+" (conflict).txt", "device's "+name, "", map[string]any{"conflictOf": name + ".txt"}); r.Code != 201 {
			t.Fatalf("conflict copy = %d %s", r.Code, r.Body)
		}
		var id int64
		a.db.R.QueryRow("SELECT id FROM conflicts WHERE path = ?", "Docs/"+name+".txt").Scan(&id)
		return id
	}
	resolve := func(c *client, id int64, keep string) response {
		return c.do("POST", fmt.Sprintf("/api/sync/conflicts/%d/resolve", id), map[string]string{"keep": keep})
	}
	open := func() int {
		var out struct{ Conflicts []any }
		ann.do("GET", "/api/sync/conflicts", nil).decode(t, &out)
		return len(out.Conflicts)
	}
	read := func(name string) string { return ann.download("me", "Docs/"+name).Body.String() }

	one, two, three, four := conflict("one"), conflict("two"), conflict("three"), conflict("four")
	if open() != 4 {
		t.Fatalf("%d open conflicts, want 4", open())
	}
	// Not ben's to see or settle.
	if r := resolve(ben, one, "server"); r.Code != 404 {
		t.Errorf("ben resolving ann's conflict = %d", r.Code)
	}
	if r := ben.do("GET", "/api/sync/conflicts", nil); strings.Contains(r.Body.String(), "one") {
		t.Error("ben sees ann's conflict")
	}
	if r := resolve(ann, one, "mine"); r.Code != 400 {
		t.Errorf("unknown resolution = %d", r.Code)
	}

	// Keep the server's: the copy goes to the trash.
	if r := resolve(ann, one, "server"); r.Code != 204 {
		t.Fatalf("keep server = %d %s", r.Code, r.Body)
	}
	if read("one.txt") != "server's one" || ann.trashID("me", "Docs/one (conflict).txt") == "" {
		t.Errorf("after keeping the server's version: %q", read("one.txt"))
	}
	// Keep the device's: the server's goes to the trash, the copy takes its name.
	if r := resolve(ann, two, "device"); r.Code != 204 {
		t.Fatalf("keep device = %d %s", r.Code, r.Body)
	}
	if read("two.txt") != "device's two" || ann.trashID("me", "Docs/two.txt") == "" {
		t.Errorf("after keeping the device's version: %q", read("two.txt"))
	}
	// Keep both: nothing moves.
	if r := resolve(ann, three, "both"); r.Code != 204 {
		t.Fatalf("keep both = %d", r.Code)
	}
	if read("three.txt") != "server's three" || read("three (conflict).txt") != "device's three" {
		t.Error("keeping both moved something")
	}
	if got := ann.names("me", "Docs"); got != "four (conflict).txt four.txt one.txt three (conflict).txt three.txt two.txt" {
		t.Errorf("Docs = %q", got)
	}
	if r := resolve(ann, one, "server"); r.Code != 404 {
		t.Errorf("resolving twice = %d", r.Code)
	}
	// The daemon learns of the resolutions as ordinary changes.
	changed := d.changes(f, 0).String()
	if strings.Contains(changed, "one (conflict)") || strings.Contains(changed, "two (conflict)") {
		t.Errorf("the daemon still sees resolved copies: %q", changed)
	}

	// The copy removed by hand: "keep the device's" must not throw the
	// server's version away for nothing, and the conflict closes by itself.
	ann.del("me", "Docs/four (conflict).txt")
	if r := resolve(ann, four, "device"); r.Code != 409 {
		t.Errorf("keeping a copy that is gone = %d", r.Code)
	}
	if read("four.txt") != "server's four" {
		t.Errorf("the server's version after that = %q", read("four.txt"))
	}
	if open() != 0 {
		t.Errorf("%d open conflicts at the end, want 0", open())
	}
}

// Devices are held to what their user may do now, and to their own folders.
func TestSyncIsolation(t *testing.T) {
	a := newTestApp(t)
	mustCreateUser(t, a, "root", true, false)
	annID := mustCreateUser(t, a, "ann", false, false)
	benID := mustCreateUser(t, a, "ben", false, false)
	root, ann, ben := loggedIn(t, a, "root"), loggedIn(t, a, "ann"), loggedIn(t, a, "ben")
	var sp spaceInfo
	root.do("POST", "/api/admin/spaces", map[string]any{"name": "Team", "members": []map[string]any{
		{"userId": annID, "canWrite": true}, {"userId": benID, "canWrite": true},
	}}).decode(t, &sp)
	space := fmt.Sprint(sp.ID)
	ann.mustUpload(space, "plan.txt", "team plan")
	ann.mustUpload("me", "Private/diary.txt", "ann's diary")
	ben.mustUpload("me", "Stuff/x.txt", "ben's")

	annPC, benPC := connect(t, a, ann, "ann-pc"), connect(t, a, ben, "ben-pc")
	annPrivate := ann.mapFolder(annPC, "me", "Private", "Private")
	annTeam := ann.mapFolder(annPC, space, "", "Team")
	benStuff := ben.mapFolder(benPC, "me", "Stuff", "Stuff")
	benTeam := ben.mapFolder(benPC, space, "", "Team")

	// Ben's device against ann's folders: they do not exist.
	var annUpload struct{ ID string }
	annPC.do("POST", annPC.folder(annPrivate, "/uploads"), map[string]any{"size": 3}).decode(t, &annUpload)
	for name, r := range map[string]response{
		"changes": benPC.do("GET", benPC.folder(annPrivate, "/changes?since=0"), nil),
		"wait":    benPC.do("GET", benPC.folder(annPrivate, "/wait?since=0"), nil),
		"file":    benPC.do("GET", benPC.folder(annPrivate, "/file"+q("path", "diary.txt")), nil),
		"upload":  benPC.do("POST", benPC.folder(annPrivate, "/uploads"), map[string]any{"size": 1}),
		"commit":  benPC.put(annPrivate, "planted.txt", "x", "", nil),
		"delete":  benPC.do("POST", benPC.folder(annPrivate, "/delete"), map[string]string{"path": "diary.txt", "baseSha256": shaOf("ann's diary")}),
		"mkdir":   benPC.do("POST", benPC.folder(annPrivate, "/mkdir"), map[string]string{"path": "x"}),
		"brake":   benPC.do("POST", benPC.folder(annPrivate, "/brake"), map[string]int{"deletes": 1, "total": 1}),
	} {
		if r.Code != 404 || strings.Contains(r.Body.String(), "diary") {
			t.Errorf("ben's device: %s on ann's folder = %d %s", name, r.Code, r.Body)
		}
	}
	// Nor can it use ann's upload, even through its own folder.
	for name, r := range map[string]response{
		"chunk":  benPC.raw("PUT", "/api/sync/v1/uploads/"+annUpload.ID, []byte("abc"), map[string]string{"Upload-Offset": "0"}),
		"status": benPC.raw("HEAD", "/api/sync/v1/uploads/"+annUpload.ID, nil, nil),
		"cancel": benPC.do("DELETE", "/api/sync/v1/uploads/"+annUpload.ID, nil),
		"commit": benPC.do("POST", benPC.folder(benStuff, "/commit"), map[string]any{"uploadId": annUpload.ID, "path": "stolen.txt", "baseSha256": ""}),
	} {
		if r.Code != 404 {
			t.Errorf("ben's device: %s of ann's upload = %d", name, r.Code)
		}
	}
	// A device's upload is not a browser upload either.
	if r := ann.do("POST", "/api/files/commit", map[string]any{"uploadId": annUpload.ID, "vol": "me", "path": "x"}); r.Code != 404 {
		t.Errorf("committing a device upload from the browser = %d", r.Code)
	}
	if got := ann.names("me", "Private"); got != "diary.txt" {
		t.Errorf("ann's folder after ben's device tried = %q", got)
	}
	if !annPC.changes(annPrivate, 0).contains("diary.txt") || benPC.changes(benStuff, 0).contains("diary.txt") {
		t.Error("devices do not see exactly their own folders")
	}

	// Both sync the space, and see each other's changes there.
	if r := benPC.put(benTeam, "from-ben.txt", "hi", "", nil); r.Code != 201 {
		t.Fatalf("ben's device writing to the space = %d %s", r.Code, r.Body)
	}
	if !annPC.changes(annTeam, 0).contains("from-ben.txt") {
		t.Error("ann's device does not see ben's file in the space")
	}

	// Ben is made view-only: his device is cut off at its next request, the
	// folder shows as paused "access removed", and he cannot resume it.
	member := fmt.Sprintf("/api/admin/spaces/%d/members/%d", sp.ID, benID)
	root.do("PUT", member, map[string]any{"canWrite": false})
	for name, r := range map[string]response{
		"changes": benPC.do("GET", benPC.folder(benTeam, "/changes?since=0"), nil),
		"file":    benPC.do("GET", benPC.folder(benTeam, "/file"+q("path", "plan.txt")), nil),
		"commit":  benPC.put(benTeam, "late.txt", "x", "", nil),
		"delete":  benPC.do("POST", benPC.folder(benTeam, "/delete"), map[string]string{"path": "plan.txt", "baseSha256": shaOf("team plan")}),
	} {
		if r.Code != 403 || r.errorCode() != "access_removed" || strings.Contains(r.Body.String(), "team plan") {
			t.Errorf("view-only member's device: %s = %d %s", name, r.Code, r.Body)
		}
	}
	var list struct {
		Devices []struct {
			Folders []struct {
				ID                    int64
				VolName, PausedReason string
				Paused, Available     bool
			}
		}
	}
	ben.do("GET", "/api/sync/devices", nil).decode(t, &list)
	for _, fo := range list.Devices[0].Folders {
		if fo.ID == benTeam && (!fo.Paused || fo.PausedReason != "access_removed" || fo.Available || fo.VolName != "Team") {
			t.Errorf("ben's space folder on the Sync page = %+v", fo)
		}
		if fo.ID == benStuff && (fo.Paused || !fo.Available) {
			t.Errorf("ben's own folder was affected = %+v", fo)
		}
	}
	if r := ben.do("POST", fmt.Sprintf("/api/sync/folders/%d/resume", benTeam), nil); r.Code != 403 {
		t.Errorf("resuming without access = %d", r.Code)
	}
	// Given back, it stays paused until he resumes it himself.
	root.do("PUT", member, map[string]any{"canWrite": true})
	if r := benPC.do("GET", benPC.folder(benTeam, "/changes?since=0"), nil); r.Code != 409 || r.errorCode() != "paused" {
		t.Errorf("after access is back, before resuming = %d %s", r.Code, r.errorCode())
	}
	if r := ben.do("POST", fmt.Sprintf("/api/sync/folders/%d/resume", benTeam), nil); r.Code != 204 {
		t.Errorf("resume = %d %s", r.Code, r.Body)
	}
	if r := benPC.do("GET", benPC.folder(benTeam, "/changes?since=0"), nil); r.Code != 200 {
		t.Errorf("after resuming = %d", r.Code)
	}
	// The space is deleted: the mappings go with it.
	root.do("DELETE", "/api/admin/spaces/"+space, map[string]string{"confirm": "Team"})
	if r := annPC.do("GET", annPC.folder(annTeam, "/changes?since=0"), nil); r.Code != 404 || r.errorCode() != "no_folder" {
		t.Errorf("folder of a deleted space = %d %s", r.Code, r.errorCode())
	}
	if !annPC.changes(annPrivate, 0).contains("diary.txt") {
		t.Error("ann's own folder stopped working")
	}
}

func (cs changeSet) contains(path string) bool {
	for _, e := range cs.Entries {
		if e.Path == path && !e.Deleted {
			return true
		}
	}
	return false
}
