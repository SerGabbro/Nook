package server

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const internetPeer = "203.0.113.9:5555"

// visitor is somebody on the internet opening a link: the public listener,
// no session, an address outside the tailnet.
func visitor(t *testing.T, a *App) *client {
	return &client{t: t, h: a.PublicHandler(), remote: internetPeer, cookies: map[string]string{}}
}

type transferInfo struct {
	ID, Kind, Title, Status, URL string
	HasPassword                  bool
	ExpiresAt                    int64
	Files                        int
	Size                         int64
	MaxDownloads                 *int64
	DownloadCount                int64
	TargetVol, TargetDir         string
	Inbox                        bool
}

// token is the secret part of the link.
func (ti transferInfo) token() string { return ti.URL[strings.LastIndexByte(ti.URL, '/')+1:] }

// send and recv are the public API paths of a link.
func (ti transferInfo) send(suffix string) string { return "/api/public/t/" + ti.token() + suffix }
func (ti transferInfo) recv(suffix string) string { return "/api/public/r/" + ti.token() + suffix }

// staged uploads content with the normal protocol and leaves it finished
// but not committed anywhere: what "New transfer" does with dropped files.
func (c *client) staged(content string) string {
	c.t.Helper()
	var up struct{ ID string }
	if r := c.do("POST", "/api/uploads", map[string]any{"size": len(content)}); r.Code != 201 {
		c.t.Fatalf("create upload = %d %s", r.Code, r.Body)
	} else {
		r.decode(c.t, &up)
	}
	if r := c.raw("PUT", "/api/uploads/"+up.ID, []byte(content), map[string]string{"Upload-Offset": "0"}); r.Code != 200 {
		c.t.Fatalf("chunk = %d %s", r.Code, r.Body)
	}
	return up.ID
}

func (c *client) mustSend(body map[string]any) transferInfo {
	c.t.Helper()
	if _, ok := body["expiresIn"]; !ok {
		body["expiresIn"] = 86400
	}
	var ti transferInfo
	r := c.do("POST", "/api/transfers/send", body)
	if r.Code != 201 {
		c.t.Fatalf("create send link = %d %s", r.Code, r.Body)
	}
	r.decode(c.t, &ti)
	return ti
}

func (c *client) mustReceive(body map[string]any) transferInfo {
	c.t.Helper()
	if _, ok := body["expiresIn"]; !ok {
		body["expiresIn"] = 86400
	}
	var ti transferInfo
	r := c.do("POST", "/api/transfers/receive", body)
	if r.Code != 201 {
		c.t.Fatalf("create receive link = %d %s", r.Code, r.Body)
	}
	r.decode(c.t, &ti)
	return ti
}

func (c *client) transfer(id string) transferInfo {
	c.t.Helper()
	var out struct{ Transfer transferInfo }
	r := c.do("GET", "/api/transfers/"+id, nil)
	if r.Code != 200 {
		c.t.Fatalf("get transfer = %d %s", r.Code, r.Body)
	}
	r.decode(c.t, &out)
	return out.Transfer
}

// give uploads one file through a receive link and returns the last response.
func (c *client) give(ti transferInfo, name, content, uploader string) response {
	c.t.Helper()
	var up struct{ ID string }
	r := c.do("POST", ti.recv("/uploads"), map[string]any{"size": len(content)})
	if r.Code != 201 {
		return r
	}
	r.decode(c.t, &up)
	if r := c.raw("PUT", ti.recv("/uploads/"+up.ID), []byte(content), map[string]string{"Upload-Offset": "0"}); r.Code != 200 {
		return r
	}
	return c.do("POST", ti.recv("/files"), map[string]any{"uploadId": up.ID, "name": name, "uploader": uploader})
}

func setClock(a *App, now *time.Time) {
	clock := func() time.Time { return *now }
	a.xfers.SetClock(clock)
	a.uploads.SetClock(clock)
}

func TestSendLink(t *testing.T) {
	a := newTestApp(t)
	mustCreateUser(t, a, "alice", false, false)
	alice := loggedIn(t, a, "alice")
	alice.mustUpload("me", "Album/a.jpg", "AAAA")
	alice.mustUpload("me", "Album/sub/b.jpg", "BB")
	alice.do("POST", "/api/files/mkdir", map[string]string{"vol": "me", "path": "Album/empty"})
	alice.mustUpload("me", "notes.txt", "from the cloud")

	ti := alice.mustSend(map[string]any{
		"title": "Holiday", "message": "Here you go.\nEnjoy!",
		"uploads": []map[string]string{{"uploadId": alice.staged("dropped one"), "name": "one.txt"}, {"uploadId": alice.staged("dropped two"), "name": "notes.txt"}},
		"cloud":   []map[string]string{{"vol": "me", "path": "Album"}, {"vol": "me", "path": "notes.txt"}},
	})
	if ti.Kind != "send" || ti.Status != "active" || ti.Files != 5 || ti.Size != int64(len("dropped onedropped twoAAAABBfrom the cloud")) {
		t.Errorf("created transfer = %+v", ti)
	}
	if !strings.HasPrefix(ti.URL, "http://example.com/t/") || len(ti.token()) != 43 {
		t.Errorf("link = %q", ti.URL)
	}
	// Only the hash of the token is stored.
	sum := sha256.Sum256([]byte(ti.token()))
	if n := count(t, a, "SELECT count(*) FROM transfers WHERE id = ? AND token_hash = ?", ti.ID, hex.EncodeToString(sum[:])); n != 1 {
		t.Error("token_hash is not sha256(token)")
	}
	dump, _ := os.ReadFile(filepath.Join(a.cfg.DataDir, "nook.db"))
	wal, _ := os.ReadFile(filepath.Join(a.cfg.DataDir, "nook.db-wal"))
	if bytes.Contains(dump, []byte(ti.token())) || bytes.Contains(wal, []byte(ti.token())) {
		t.Error("the token itself is in the database")
	}
	// The staged uploads were consumed; the cloud originals were copied, not moved.
	if n := count(t, a, "SELECT count(*) FROM uploads"); n != 0 {
		t.Errorf("%d upload sessions left", n)
	}
	if got := alice.download("me", "notes.txt").Body.String(); got != "from the cloud" {
		t.Errorf("the original after sending = %q", got)
	}

	// A stranger on the public listener, with no session.
	v := visitor(t, a)
	var info struct {
		Title, Message string
		Size           int64
		Files          []struct {
			ID, Name string
			Size     int64
		}
	}
	r := v.do("GET", ti.send(""), nil)
	if r.Code != 200 {
		t.Fatalf("public info = %d %s", r.Code, r.Body)
	}
	r.decode(t, &info)
	var names []string
	ids := map[string]string{}
	for _, f := range info.Files {
		names = append(names, f.Name)
		ids[f.Name] = f.ID
	}
	// The two "notes.txt" both made it, one renamed.
	if got := strings.Join(names, "|"); got != "Album/a.jpg|Album/sub/b.jpg|notes (1).txt|notes.txt|one.txt" || info.Title != "Holiday" || info.Size != ti.Size {
		t.Errorf("public info = %s, %+v", got, info)
	}
	if strings.Contains(r.Body.String(), "alice") || strings.Contains(r.Body.String(), ti.ID) {
		t.Errorf("public info says more than it should: %s", r.Body)
	}

	// One file: always a download, sandboxed like all user content.
	r = v.do("GET", ti.send("/files/"+ids["Album/sub/b.jpg"]), nil)
	if r.Code != 200 || r.Body.String() != "BB" {
		t.Fatalf("download = %d %q", r.Code, r.Body)
	}
	if cd := r.Header().Get("Content-Disposition"); cd != "attachment; filename=b.jpg" {
		t.Errorf("Content-Disposition = %q", cd)
	}
	if csp := r.Header().Get("Content-Security-Policy"); !strings.HasPrefix(csp, "sandbox;") || r.Header().Get("Content-Type") != "application/octet-stream" {
		t.Errorf("user content headers: %q %q", csp, r.Header().Get("Content-Type"))
	}
	// Changing the original afterwards does not change what the link offers.
	alice.upload("me", "notes.txt", "edited later", true)
	both := v.do("GET", ti.send("/files/"+ids["notes.txt"]), nil).Body.String() + "|" + v.do("GET", ti.send("/files/"+ids["notes (1).txt"]), nil).Body.String()
	if both != "dropped two|from the cloud" {
		t.Errorf("the two notes.txt = %q", both)
	}

	// Everything as a zip.
	r = v.do("GET", ti.send("/zip"), nil)
	if r.Code != 200 || !strings.Contains(r.Header().Get("Content-Disposition"), "Holiday.zip") {
		t.Fatalf("zip = %d %v", r.Code, r.Header())
	}
	zr, err := zip.NewReader(bytes.NewReader(r.Body.Bytes()), int64(r.Body.Len()))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, f := range zr.File {
		rc, _ := f.Open()
		b, _ := io.ReadAll(rc)
		rc.Close()
		got[f.Name] = string(b)
	}
	want := map[string]string{"Album/a.jpg": "AAAA", "Album/sub/b.jpg": "BB", "notes (1).txt": "from the cloud", "notes.txt": "dropped two", "one.txt": "dropped one"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("zip:\n got %v\nwant %v", got, want)
	}

	// Three files and a zip were downloaded, and audited under alice's name.
	if got := alice.transfer(ti.ID); got.DownloadCount != 4 {
		t.Errorf("download count = %d, want 4", got.DownloadCount)
	}
	if n := count(t, a, "SELECT count(*) FROM audit_log WHERE action = 'transfer_download' AND ip = '203.0.113.9' AND user_id = (SELECT id FROM users WHERE username = 'alice')"); n != 4 {
		t.Errorf("%d download audit rows, want 4", n)
	}
	// A counted download can be resumed by the same browser, and a HEAD is
	// free: both are served but not counted again.
	if r := v.do("GET", ti.send("/files/"+ids["one.txt"]), nil); r.Code != 200 || r.Body.String() != "dropped one" {
		t.Fatalf("download = %d %q", r.Code, r.Body)
	}
	if r := v.raw("GET", ti.send("/files/"+ids["one.txt"]), nil, map[string]string{"Range": "bytes=8-"}); r.Code != 206 || r.Body.String() != "one" {
		t.Errorf("range = %d %q", r.Code, r.Body)
	}
	v.do("HEAD", ti.send("/zip"), nil)
	if got := alice.transfer(ti.ID); got.DownloadCount != 5 {
		t.Errorf("download count after a resume and a HEAD = %d, want 5", got.DownloadCount)
	}
	// A Range that skips the first byte is no way around the limit: without
	// the resume cookie of that very file, it counts.
	for name, c := range map[string]*client{"a new visitor": visitor(t, a), "a visitor resuming another file": v} {
		if r := c.raw("GET", ti.send("/files/"+ids["Album/a.jpg"]), nil, map[string]string{"Range": "bytes=1-"}); r.Code != 206 || r.Body.String() != "AAA" {
			t.Errorf("%s: range = %d %q", name, r.Code, r.Body)
		}
	}
	if got := alice.transfer(ti.ID); got.DownloadCount != 7 {
		t.Errorf("download count after two uncovered ranges = %d, want 7", got.DownloadCount)
	}

	// The link works the same from the tailnet, and a wrong or foreign ID finds nothing.
	if r := newClient(t, a).do("GET", ti.send(""), nil); r.Code != 200 {
		t.Errorf("info on the private listener = %d", r.Code)
	}
	for _, path := range []string{ti.send("/files/nope"), ti.send("/files/" + strings.Repeat("A", 22)), ti.recv(""), "/api/public/t/" + strings.Repeat("x", 43), "/api/public/t/short"} {
		if r := v.do("GET", path, nil); r.Code != 404 || r.errorCode() != "gone" {
			t.Errorf("GET %s = %d %s", path, r.Code, r.errorCode())
		}
	}

	// The link survives a restart: the token is derived from the key on disk.
	b, err := New(a.cfg, a.db, a.log, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if again := loggedIn(t, b, "alice").transfer(ti.ID); again.URL != ti.URL {
		t.Errorf("after a restart the link is %q, was %q", again.URL, ti.URL)
	}
}

func TestSendLinkLifecycle(t *testing.T) {
	a := newTestApp(t)
	now := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	setClock(a, &now)
	mustCreateUser(t, a, "alice", false, false)
	mustCreateUser(t, a, "bob", false, false)
	alice, bob, v := loggedIn(t, a, "alice"), loggedIn(t, a, "bob"), visitor(t, a)
	one := func() []map[string]string {
		return []map[string]string{{"uploadId": alice.staged("payload"), "name": "f.bin"}}
	}
	fileOf := func(ti transferInfo) string {
		var id string
		a.db.R.QueryRow("SELECT id FROM transfer_files WHERE transfer_id = ?", ti.ID).Scan(&id)
		return ti.send("/files/" + id)
	}
	stored := func(ti transferInfo) bool {
		_, err := os.Stat(filepath.Join(a.cfg.DataDir, "transfers", ti.ID))
		return err == nil
	}
	unknown := v.do("GET", "/api/public/t/"+strings.Repeat("x", 43), nil).Body.String()
	gone := func(what string, ti transferInfo) {
		t.Helper()
		for _, path := range []string{ti.send(""), fileOf(ti), ti.send("/zip")} {
			if r := v.do("GET", path, nil); r.Code != 404 || r.Body.String() != unknown {
				t.Errorf("%s: GET %s = %d %s, want the same answer as an unknown link", what, path, r.Code, r.Body)
			}
		}
	}

	// Download limit.
	limited := alice.mustSend(map[string]any{"uploads": one(), "maxDownloads": 2})
	for i := range 2 {
		if r := v.do("GET", fileOf(limited), nil); r.Code != 200 {
			t.Fatalf("download %d = %d", i+1, r.Code)
		}
	}
	gone("used up", limited)
	if got := alice.transfer(limited.ID); got.Status != "exhausted" || got.DownloadCount != 2 {
		t.Errorf("used-up link = %+v", got)
	}

	// Revoke: dead at once, files erased at once, still listed.
	revoked := alice.mustSend(map[string]any{"uploads": one()})
	if !stored(revoked) {
		t.Fatal("no directory for a new send link")
	}
	if r := bob.do("POST", "/api/transfers/"+revoked.ID+"/revoke", nil); r.Code != 404 {
		t.Errorf("bob revoking alice's link = %d", r.Code)
	}
	if r := v.do("GET", fileOf(revoked), nil); r.Code != 200 {
		t.Errorf("the link after bob's attempt = %d", r.Code)
	}
	if r := alice.do("POST", "/api/transfers/"+revoked.ID+"/revoke", nil); r.Code != 200 {
		t.Fatalf("revoke = %d %s", r.Code, r.Body)
	}
	gone("revoked", revoked)
	if stored(revoked) {
		t.Error("the files of a revoked link are still on disk")
	}
	if got := alice.transfer(revoked.ID); got.Status != "revoked" {
		t.Errorf("status after revoke = %q", got.Status)
	}
	if r := alice.do("POST", "/api/transfers/"+revoked.ID+"/extend", map[string]any{"expiresIn": 3600}); r.Code != 409 {
		t.Errorf("extending a revoked link = %d", r.Code)
	}

	// Expiry and extension.
	short := alice.mustSend(map[string]any{"uploads": one(), "expiresIn": 3600})
	now = now.Add(59 * time.Minute)
	if r := v.do("GET", short.send(""), nil); r.Code != 200 {
		t.Errorf("a minute before expiry = %d", r.Code)
	}
	if r := alice.do("POST", "/api/transfers/"+short.ID+"/extend", map[string]any{"expiresIn": 7200}); r.Code != 200 {
		t.Fatalf("extend = %d %s", r.Code, r.Body)
	}
	if r := bob.do("POST", "/api/transfers/"+short.ID+"/extend", map[string]any{"expiresIn": 7200}); r.Code != 404 {
		t.Errorf("bob extending alice's link = %d", r.Code)
	}
	for _, in := range []int64{0, 59, 31 * 86400} {
		if r := alice.do("POST", "/api/transfers/"+short.ID+"/extend", map[string]any{"expiresIn": in}); r.Code != 400 {
			t.Errorf("extend by %d s = %d, want 400", in, r.Code)
		}
	}
	now = now.Add(119 * time.Minute)
	if r := v.do("GET", short.send(""), nil); r.Code != 200 {
		t.Errorf("extended link, before its new expiry = %d", r.Code)
	}
	now = now.Add(2 * time.Minute)
	gone("expired", short)
	if got := alice.transfer(short.ID); got.Status != "expired" {
		t.Errorf("status after expiry = %q", got.Status)
	}
	// The job removes it, row and files; the others stay.
	if err := a.xfers.PurgeExpired(t.Context()); err != nil {
		t.Fatal(err)
	}
	if stored(short) || count(t, a, "SELECT count(*) FROM transfers WHERE id = ?", short.ID) != 0 || count(t, a, "SELECT count(*) FROM transfer_files WHERE transfer_id = ?", short.ID) != 0 {
		t.Error("the expired link was not fully removed")
	}
	if !stored(limited) || count(t, a, "SELECT count(*) FROM transfers") != 2 {
		t.Error("the job removed more than the expired link")
	}
	// It also sweeps directories no row refers to, but not fresh ones.
	old, fresh := filepath.Join(a.cfg.DataDir, "transfers", strings.Repeat("B", 22)), filepath.Join(a.cfg.DataDir, "transfers", strings.Repeat("C", 22))
	os.Mkdir(old, 0o700)
	os.Mkdir(fresh, 0o700)
	os.Chtimes(old, now.Add(-48*time.Hour), now.Add(-48*time.Hour))
	os.Chtimes(fresh, now, now)
	a.xfers.PurgeExpired(t.Context())
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Error("an orphaned transfer directory was not swept")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Error("a fresh directory without a row was swept (it may be a link being created)")
	}

	// Somebody else's transfers do not exist.
	if r := bob.do("GET", "/api/transfers/"+limited.ID, nil); r.Code != 404 {
		t.Errorf("bob reading alice's transfer = %d", r.Code)
	}
	if r := bob.do("GET", "/api/transfers", nil); strings.Contains(r.Body.String(), limited.ID) {
		t.Error("bob's list shows alice's transfer")
	}
	for _, path := range []string{"/api/transfers", "/api/transfers/" + limited.ID} {
		if r := newClient(t, a).do("GET", path, nil); r.Code != 401 {
			t.Errorf("anonymous GET %s = %d", path, r.Code)
		}
	}

	// What cannot be sent.
	bobUpload := bob.staged("bob's")
	var unfinished struct{ ID string }
	alice.do("POST", "/api/uploads", map[string]any{"size": 10}).decode(t, &unfinished)
	bob.mustUpload("me", "secret.txt", "bob's secret")
	for name, tc := range map[string]struct {
		body map[string]any
		want int
	}{
		"nothing":               {map[string]any{}, 400},
		"no lifetime":           {map[string]any{"uploads": one(), "expiresIn": 0}, 400},
		"too long a lifetime":   {map[string]any{"uploads": one(), "expiresIn": 31 * 86400}, 400},
		"zero downloads":        {map[string]any{"uploads": one(), "maxDownloads": 0}, 400},
		"short password":        {map[string]any{"uploads": one(), "password": "abc"}, 400},
		"long title":            {map[string]any{"uploads": one(), "title": strings.Repeat("t", 121)}, 400},
		"traversal in the name": {map[string]any{"uploads": []map[string]string{{"uploadId": alice.staged("x"), "name": "../x"}}}, 400},
		"somebody's upload":     {map[string]any{"uploads": []map[string]string{{"uploadId": bobUpload, "name": "x"}}}, 404},
		"unfinished upload":     {map[string]any{"uploads": []map[string]string{{"uploadId": unfinished.ID, "name": "x"}}}, 409},
		"missing cloud file":    {map[string]any{"cloud": []map[string]string{{"vol": "me", "path": "secret.txt"}}}, 404},
		"somebody's volume":     {map[string]any{"cloud": []map[string]string{{"vol": "2", "path": "secret.txt"}}}, 404},
	} {
		if _, ok := tc.body["expiresIn"]; !ok {
			tc.body["expiresIn"] = 3600
		}
		if r := alice.do("POST", "/api/transfers/send", tc.body); r.Code != tc.want {
			t.Errorf("send with %s = %d %s, want %d", name, r.Code, r.Body, tc.want)
		}
	}
	if n := count(t, a, "SELECT count(*) FROM transfers"); n != 2 {
		t.Errorf("%d transfers after the rejected ones, want 2", n)
	}
	entries, _ := os.ReadDir(filepath.Join(a.cfg.DataDir, "transfers"))
	if len(entries) != 2 { // limited + the fresh directory above
		t.Errorf("%d transfer directories after the rejected ones, want 2", len(entries))
	}

	// The files of my links count toward my quota.
	a.db.W.Exec("UPDATE volumes SET quota_bytes = 40 WHERE id = (SELECT volume_id FROM users WHERE username = 'alice')")
	alice.mustUpload("me", "big.bin", strings.Repeat("x", 30))
	if r := alice.do("POST", "/api/transfers/send", map[string]any{"expiresIn": 3600, "cloud": []map[string]string{{"vol": "me", "path": "big.bin"}}}); r.Code != 413 || r.errorCode() != "quota_exceeded" {
		t.Errorf("sending past the quota = %d %s", r.Code, r.errorCode())
	}
}

func TestSendLinkPassword(t *testing.T) {
	a := newTestApp(t)
	now := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	setClock(a, &now)
	mustCreateUser(t, a, "alice", false, false)
	alice := loggedIn(t, a, "alice")
	newLink := func() transferInfo {
		return alice.mustSend(map[string]any{"title": "Secret plans", "password": "opensesame",
			"uploads": []map[string]string{{"uploadId": alice.staged("classified"), "name": "plan.txt"}}})
	}
	ti, other := newLink(), newLink()
	if !ti.HasPassword {
		t.Error("hasPassword is false")
	}
	var fileID string
	a.db.R.QueryRow("SELECT id FROM transfer_files WHERE transfer_id = ?", ti.ID).Scan(&fileID)

	// Locked: nothing about the content, not even its title.
	v := visitor(t, a)
	for _, path := range []string{ti.send(""), ti.send("/files/" + fileID), ti.send("/zip")} {
		r := v.do("GET", path, nil)
		if r.Code != 401 || r.errorCode() != "password_required" || strings.Contains(r.Body.String(), "Secret") || strings.Contains(r.Body.String(), "classified") {
			t.Errorf("locked GET %s = %d %s", path, r.Code, r.Body)
		}
	}
	// Alice's own session does not open it either: the password is the gate.
	if r := alice.do("GET", ti.send(""), nil); r.Code != 401 {
		t.Errorf("owner without the password = %d", r.Code)
	}

	// Five wrong guesses, then the address has to wait; another address does not.
	for i := range 5 {
		if r := v.do("POST", ti.send("/unlock"), map[string]string{"password": "guess"}); r.Code != 403 || r.errorCode() != "wrong_password" {
			t.Fatalf("wrong password %d = %d %s", i+1, r.Code, r.Body)
		}
	}
	if r := v.do("POST", ti.send("/unlock"), map[string]string{"password": "opensesame"}); r.Code != 429 || r.Header().Get("Retry-After") == "" {
		t.Errorf("after 5 failures = %d (Retry-After %q), want 429", r.Code, r.Header().Get("Retry-After"))
	}
	if r := v.do("POST", other.send("/unlock"), map[string]string{"password": "guess"}); r.Code != 403 {
		t.Errorf("another link from the blocked address = %d, want 403", r.Code)
	}
	v2 := visitor(t, a)
	v2.remote = "198.51.100.4:1000"
	r := v2.raw("POST", ti.send("/unlock"), []byte(`{"password":"opensesame"}`), nil)
	if r.Code != 204 {
		t.Fatalf("unlock = %d %s", r.Code, r.Body)
	}
	ck := r.Result().Cookies()
	if len(ck) != 1 || ck[0].Name != "nook_t_"+ti.ID[:8] || !ck[0].HttpOnly || ck[0].SameSite != http.SameSiteStrictMode || ck[0].MaxAge != 3600 || ck[0].Secure || ck[0].Path != "/" {
		t.Fatalf("unlock cookie = %+v", ck)
	}
	v2.cookies[ck[0].Name] = ck[0].Value
	if r := v2.do("GET", ti.send("/files/"+fileID), nil); r.Code != 200 || r.Body.String() != "classified" {
		t.Errorf("download after unlocking = %d %q", r.Code, r.Body)
	}

	// The cookie opens that link only, even renamed for the other one.
	v3 := visitor(t, a)
	v3.cookies["nook_t_"+other.ID[:8]] = ck[0].Value
	v3.cookies[ck[0].Name] = ck[0].Value
	if r := v3.do("GET", other.send(""), nil); r.Code != 401 {
		t.Errorf("link B with link A's cookie = %d, want 401", r.Code)
	}
	// Tampering with the expiry voids it.
	exp, mac, _ := strings.Cut(ck[0].Value, ".")
	v3.cookies[ck[0].Name] = exp + "9." + mac
	if r := v3.do("GET", ti.send(""), nil); r.Code != 401 {
		t.Errorf("forged expiry = %d, want 401", r.Code)
	}
	// And it lasts an hour.
	now = now.Add(61 * time.Minute)
	if r := v2.do("GET", ti.send(""), nil); r.Code != 401 {
		t.Errorf("an hour later = %d, want 401", r.Code)
	}
	// Over HTTPS (funnel in front) the cookie is Secure.
	a.cfg.TrustedProxies = nil
	v4 := visitor(t, a)
	v4.tls = true
	r = v4.do("POST", other.send("/unlock"), map[string]string{"password": "opensesame"})
	if c := r.Result().Cookies(); r.Code != 204 || len(c) != 1 || !c[0].Secure {
		t.Errorf("unlock over TLS = %d %+v", r.Code, c)
	}
	// The password is stored hashed.
	if n := count(t, a, "SELECT count(*) FROM transfers WHERE password_hash LIKE '$argon2id$%'"); n != 2 {
		t.Errorf("%d argon2 hashes, want 2", n)
	}
}

func TestReceiveLink(t *testing.T) {
	a := newTestApp(t)
	mustCreateUser(t, a, "alice", false, false)
	mustCreateUser(t, a, "bob", false, false)
	alice, bob := loggedIn(t, a, "alice"), loggedIn(t, a, "bob")
	alice.mustUpload("me", "private.txt", "alice's own")

	ti := alice.mustReceive(map[string]any{"title": "Tax docs 2026", "maxFiles": 6, "maxBytes": 100})
	if ti.Kind != "receive" || !ti.Inbox || ti.TargetVol != "" || ti.TargetDir != "" || !strings.Contains(ti.URL, "/r/") {
		t.Errorf("created = %+v", ti)
	}
	other := alice.mustReceive(map[string]any{"title": "Photos: 2026/27?"})
	// An inbox lives apart from the cloud: nothing appears in alice's files.
	if got := alice.names("me", ""); got != "private.txt" {
		t.Errorf("alice's root after making links = %q", got)
	}

	v := visitor(t, a)
	var info struct {
		Title                string
		FilesLeft, BytesLeft int64
	}
	r := v.do("GET", ti.recv(""), nil)
	r.decode(t, &info)
	if r.Code != 200 || info.Title != "Tax docs 2026" || info.FilesLeft != 6 || info.BytesLeft != 100 {
		t.Fatalf("public info = %d %s", r.Code, r.Body)
	}
	if strings.Contains(r.Body.String(), "report") || strings.Contains(r.Body.String(), "alice") {
		t.Errorf("public info says more than it should: %s", r.Body)
	}

	// Files land in the inbox; same names get a number; odd names are tamed.
	for _, f := range []struct{ name, content string }{
		{"report.pdf", "from a stranger"},
		{"REPORT.pdf", "same name, other capitals"},
		{`..\..\evil<>.txt`, "sneaky"},
		{"Scans/page 1.png", "in a folder"},
		{"../../../private.txt", "aimed at alice's file"},
	} {
		r := v.give(ti, f.name, f.content, "  Carol\n the accountant ")
		if r.Code != 204 || r.Body.Len() != 0 {
			t.Fatalf("give %q = %d %s", f.name, r.Code, r.Body)
		}
	}
	if got := alice.names("me", ""); got != "private.txt" {
		t.Errorf("alice's root after receiving = %q", got)
	}
	if got := alice.download("me", "private.txt").Body.String(); got != "alice's own" {
		t.Errorf("private.txt = %q", got)
	}

	// The owner sees what arrived, from whom, and the note.
	if r := v.do("POST", ti.recv("/note"), map[string]string{"uploader": "Carol", "note": "Page 2 is missing,\nsorry."}); r.Code != 204 {
		t.Errorf("note = %d %s", r.Code, r.Body)
	}
	if r := v.do("POST", ti.recv("/note"), map[string]string{"note": "  "}); r.Code != 400 {
		t.Errorf("empty note = %d", r.Code)
	}
	type fileInfo struct {
		ID, Name, Uploader string
		Size               int64
	}
	var detail struct {
		Transfer transferInfo
		Files    []fileInfo
		Notes    []struct{ Uploader, Note string }
	}
	alice.do("GET", "/api/transfers/"+ti.ID, nil).decode(t, &detail)
	if detail.Transfer.Files != 5 || detail.Transfer.Size != int64(len("from a strangersame name, other capitalssneakyin a folderaimed at alice's file")) {
		t.Errorf("received totals = %+v", detail.Transfer)
	}
	var got []string
	byName := map[string]fileInfo{}
	for _, f := range detail.Files {
		got = append(got, f.Name)
		byName[f.Name] = f
	}
	if strings.Join(got, "|") != "evil__.txt|private.txt|REPORT (1).pdf|report.pdf|Scans/page 1.png" || detail.Files[0].Uploader != "Carol the accountant" {
		t.Errorf("received files = %+v", detail.Files)
	}
	if len(detail.Notes) != 1 || detail.Notes[0].Note != "Page 2 is missing,\nsorry." || detail.Notes[0].Uploader != "Carol" {
		t.Errorf("notes = %+v", detail.Notes)
	}
	if n := count(t, a, "SELECT count(*) FROM audit_log WHERE action = 'transfer_received' AND ip = '203.0.113.9'"); n != 5 {
		t.Errorf("%d audit rows for received files, want 5", n)
	}
	// The owner downloads them, one by one or all at once; nobody else can.
	fileURL := func(name string) string { return "/api/transfers/" + ti.ID + "/files/" + byName[name].ID }
	if r := alice.do("GET", fileURL("REPORT (1).pdf"), nil); r.Code != 200 || r.Body.String() != "same name, other capitals" {
		t.Errorf("owner download = %d %q", r.Code, r.Body)
	}
	if r := alice.do("GET", "/api/transfers/"+ti.ID+"/zip", nil); r.Code != 200 || !strings.Contains(r.Body.String(), "Scans/page 1.png") {
		t.Errorf("owner zip = %d", r.Code)
	}
	for name, r := range map[string]response{
		"bob, file":   bob.do("GET", fileURL("report.pdf"), nil),
		"bob, zip":    bob.do("GET", "/api/transfers/"+ti.ID+"/zip", nil),
		"bob, save":   bob.do("POST", "/api/transfers/"+ti.ID+"/save", map[string]any{"vol": "me", "dir": ""}),
		"bob, delete": bob.do("DELETE", fileURL("report.pdf"), nil),
		"other link":  alice.do("GET", "/api/transfers/"+other.ID+"/files/"+byName["report.pdf"].ID, nil),
	} {
		if r.Code != 404 {
			t.Errorf("%s = %d, want 404", name, r.Code)
		}
	}
	// Senders learn nothing about each other.
	for _, path := range []string{ti.recv("/files"), ti.recv("/uploads"), ti.send(""), ti.send("/zip")} {
		if r := v.do("GET", path, nil); r.Code == 200 {
			t.Errorf("GET %s = 200: %s", path, r.Body)
		}
	}

	// Limits. 78 of 100 bytes are used, 5 of 6 files.
	if r := v.do("POST", ti.recv("/uploads"), map[string]any{"size": 23}); r.Code != 413 || r.errorCode() != "link_full" {
		t.Errorf("upload past the byte limit = %d %s", r.Code, r.errorCode())
	}
	// An upload in progress holds its place: a second one cannot take it too.
	var held struct{ ID string }
	v.do("POST", ti.recv("/uploads"), map[string]any{"size": 5}).decode(t, &held)
	if r := v.do("POST", ti.recv("/uploads"), map[string]any{"size": 1}); r.Code != 413 {
		t.Errorf("a seventh file while the sixth is uploading = %d", r.Code)
	}
	v.raw("PUT", ti.recv("/uploads/"+held.ID), []byte("ab"), map[string]string{"Upload-Offset": "0"})
	if r := v.raw("HEAD", ti.recv("/uploads/"+held.ID), nil, nil); r.Code != 204 || r.Header().Get("Upload-Offset") != "2" {
		t.Errorf("HEAD = %d, offset %q", r.Code, r.Header().Get("Upload-Offset"))
	}
	if r := v.do("POST", ti.recv("/files"), map[string]any{"uploadId": held.ID, "name": "half.bin"}); r.Code != 409 {
		t.Errorf("finishing a half-sent upload = %d", r.Code)
	}
	// An upload belongs to its link.
	bobUpload := bob.staged("bob's")
	for name, r := range map[string]response{
		"other link, chunk":   v.raw("PUT", other.recv("/uploads/"+held.ID), []byte("cde"), map[string]string{"Upload-Offset": "2"}),
		"other link, finish":  v.do("POST", other.recv("/files"), map[string]any{"uploadId": held.ID, "name": "x"}),
		"session, commit":     alice.do("POST", "/api/files/commit", map[string]any{"uploadId": held.ID, "vol": "me", "path": "x"}),
		"link, user's upload": v.do("POST", ti.recv("/files"), map[string]any{"uploadId": bobUpload, "name": "x"}),
	} {
		if r.Code != 404 {
			t.Errorf("%s = %d, want 404", name, r.Code)
		}
	}
	if r := v.do("DELETE", ti.recv("/uploads/"+held.ID), nil); r.Code != 204 {
		t.Errorf("cancel = %d", r.Code)
	}
	if r := v.give(ti, "last.txt", "12345", ""); r.Code != 204 {
		t.Errorf("the sixth file = %d %s", r.Code, r.Body)
	}
	if r := v.do("POST", ti.recv("/uploads"), map[string]any{"size": 1}); r.Code != 413 {
		t.Errorf("a seventh file = %d", r.Code)
	}

	// The owner's quota does not apply: the inbox is not the cloud.
	a.db.W.Exec("UPDATE volumes SET quota_bytes = 20 WHERE id = (SELECT volume_id FROM users WHERE username = 'alice')")
	if r := v.give(other, "big.bin", strings.Repeat("x", 150), ""); r.Code != 204 {
		t.Errorf("inbox upload past the owner's quota = %d %s", r.Code, r.Body)
	}
	// Saving into the cloud does count, and refuses what does not fit.
	if r := alice.do("POST", "/api/transfers/"+other.ID+"/save", map[string]any{"vol": "me", "dir": ""}); r.Code != 413 {
		t.Errorf("save past the quota = %d %s", r.Code, r.Body)
	}
	a.db.W.Exec("UPDATE volumes SET quota_bytes = NULL")

	// Revoking stops the link and drops what was still uploading, but what
	// arrived stays in the inbox.
	if r := alice.do("POST", "/api/transfers/"+ti.ID+"/revoke", nil); r.Code != 200 {
		t.Fatalf("revoke = %d", r.Code)
	}
	if r := v.do("GET", ti.recv(""), nil); r.Code != 404 || r.errorCode() != "gone" {
		t.Errorf("revoked receive link = %d %s", r.Code, r.errorCode())
	}
	if n := count(t, a, "SELECT count(*) FROM uploads WHERE owner_kind = 'receive'"); n != 0 {
		t.Errorf("%d receive uploads left after the revoke", n)
	}
	if r := alice.do("GET", fileURL("report.pdf"), nil); r.Code != 200 || r.Body.String() != "from a stranger" {
		t.Errorf("inbox file after the revoke = %d %q", r.Code, r.Body)
	}

	// Save some into a folder: they leave the inbox, nothing is replaced.
	alice.mustUpload("me", "Taxes/report.pdf", "already here")
	r = alice.do("POST", "/api/transfers/"+ti.ID+"/save", map[string]any{"vol": "me", "dir": "Taxes",
		"files": []string{byName["report.pdf"].ID, byName["Scans/page 1.png"].ID}})
	if r.Code != 200 {
		t.Fatalf("save = %d %s", r.Code, r.Body)
	}
	if got := alice.names("me", "Taxes"); got != "Scans/ report (1).pdf report.pdf" {
		t.Errorf("Taxes = %q", got)
	}
	for path, want := range map[string]string{"Taxes/report.pdf": "already here", "Taxes/report (1).pdf": "from a stranger", "Taxes/Scans/page 1.png": "in a folder"} {
		if got := alice.download("me", path).Body.String(); got != want {
			t.Errorf("%s = %q, want %q", path, got, want)
		}
	}
	if got := alice.transfer(ti.ID); got.Files != 4 {
		t.Errorf("inbox after saving two = %d files", got.Files)
	}
	if r := alice.do("GET", fileURL("report.pdf"), nil); r.Code != 404 {
		t.Errorf("a saved file is still in the inbox: %d", r.Code)
	}
	// Delete one, then save the rest (no list = all).
	if r := alice.do("DELETE", fileURL("evil__.txt"), nil); r.Code != 204 {
		t.Errorf("delete one = %d", r.Code)
	}
	if r := alice.do("POST", "/api/transfers/"+ti.ID+"/save", map[string]any{"vol": "me", "dir": "Inbox"}); r.Code != 200 {
		t.Errorf("save the rest = %d %s", r.Code, r.Body)
	}
	if got := alice.names("me", "Inbox"); got != "last.txt private.txt REPORT (1).pdf" {
		t.Errorf("Inbox = %q", got)
	}
	if r := alice.do("POST", "/api/transfers/"+ti.ID+"/save", map[string]any{"vol": "me", "dir": "Inbox"}); r.Code != 400 {
		t.Errorf("save from an empty inbox = %d", r.Code)
	}

	// Validation.
	for name, body := range map[string]map[string]any{
		"no title":        {"title": " "},
		"zero files":      {"title": "x", "maxFiles": 0},
		"zero bytes":      {"title": "x", "maxBytes": 0},
		"a target folder": {"title": "x", "vol": "me", "dir": "a"},
		"unknown field":   {"title": "x", "user": 1},
	} {
		body["expiresIn"] = 3600
		if r := alice.do("POST", "/api/transfers/receive", body); r.Code != 400 {
			t.Errorf("receive link with %s = %d %s, want 400", name, r.Code, r.Body)
		}
	}

	// Deleting a transfer takes its files with it.
	if r := alice.do("DELETE", "/api/transfers/"+other.ID, nil); r.Code != 204 {
		t.Errorf("delete transfer = %d", r.Code)
	}
	if r := alice.do("GET", "/api/transfers/"+other.ID, nil); r.Code != 404 {
		t.Errorf("deleted transfer = %d", r.Code)
	}
	if n := count(t, a, "SELECT count(*) FROM transfer_files WHERE transfer_id = ?", other.ID); n != 0 {
		t.Errorf("%d files of a deleted transfer left", n)
	}
}

// An inbox that received something outlives its link.
func TestReceiveInboxOutlivesExpiry(t *testing.T) {
	a := newTestApp(t)
	mustCreateUser(t, a, "alice", false, false)
	alice, v := loggedIn(t, a, "alice"), visitor(t, a)
	now := time.Now()
	setClock(a, &now)
	full := alice.mustReceive(map[string]any{"title": "Got some", "expiresIn": 3600})
	empty := alice.mustReceive(map[string]any{"title": "Got none", "expiresIn": 3600})
	if r := v.give(full, "a.txt", "aaa", ""); r.Code != 204 {
		t.Fatalf("give = %d", r.Code)
	}
	now = now.Add(2 * time.Hour)
	if err := a.xfers.PurgeExpired(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := alice.transfer(full.ID); got.Status != "expired" || got.Files != 1 {
		t.Errorf("expired inbox with a file = %+v", got)
	}
	if r := alice.do("GET", "/api/transfers/"+empty.ID, nil); r.Code != 404 {
		t.Errorf("expired empty inbox = %d, want 404 (purged)", r.Code)
	}
	if r := v.do("GET", full.recv(""), nil); r.Code != 404 {
		t.Errorf("expired link still open: %d", r.Code)
	}
}

func TestReceiveLinkPassword(t *testing.T) {
	a := newTestApp(t)
	mustCreateUser(t, a, "alice", false, false)
	alice, v := loggedIn(t, a, "alice"), visitor(t, a)
	ti := alice.mustReceive(map[string]any{"title": "Private drop", "password": "letmein"})
	if r := v.do("GET", ti.recv(""), nil); r.Code != 401 || strings.Contains(r.Body.String(), "Private") {
		t.Errorf("locked info = %d %s", r.Code, r.Body)
	}
	if r := v.give(ti, "x.txt", "x", ""); r.Code != 401 {
		t.Errorf("upload without the password = %d", r.Code)
	}
	if r := v.do("POST", ti.recv("/note"), map[string]string{"note": "hi"}); r.Code != 401 {
		t.Errorf("note without the password = %d", r.Code)
	}
	// The wrong kind of unlock route does not know this link.
	if r := v.do("POST", ti.send("/unlock"), map[string]string{"password": "letmein"}); r.Code != 404 {
		t.Errorf("unlocking a receive link as a send link = %d", r.Code)
	}
	if r := v.do("POST", ti.recv("/unlock"), map[string]string{"password": "letmein"}); r.Code != 204 {
		t.Fatalf("unlock = %d %s", r.Code, r.Body)
	}
	if r := v.give(ti, "x.txt", "x", ""); r.Code != 204 {
		t.Errorf("upload after unlocking = %d %s", r.Code, r.Body)
	}
}

// A receive link is only as good as its owner's access, checked on every request.
func TestReceiveLinkFollowsOwnerAccess(t *testing.T) {
	a := newTestApp(t)
	mustCreateUser(t, a, "root", true, false)
	ann := mustCreateUser(t, a, "ann", false, false)
	ben := mustCreateUser(t, a, "ben", false, false)
	root, annC, benC, v := loggedIn(t, a, "root"), loggedIn(t, a, "ann"), loggedIn(t, a, "ben"), visitor(t, a)
	var sp spaceInfo
	root.do("POST", "/api/admin/spaces", map[string]any{"name": "Team", "members": []map[string]any{
		{"userId": ann, "canWrite": true}, {"userId": ben, "canWrite": false},
	}}).decode(t, &sp)
	space := fmt.Sprint(sp.ID)
	member := fmt.Sprintf("/api/admin/spaces/%d/members/%d", sp.ID, ann)

	// Sending only needs read access: a view-only member may share what they can open.
	annC.mustUpload(space, "shared.txt", "team file")
	if ti := benC.mustSend(map[string]any{"cloud": []map[string]string{{"vol": space, "path": "shared.txt"}}}); ti.Files != 1 {
		t.Errorf("view-only member sending a file they can read: %+v", ti)
	}
	if r := root.do("POST", "/api/transfers/send", map[string]any{"expiresIn": 3600, "cloud": []map[string]string{{"vol": space, "path": "shared.txt"}}}); r.Code != 404 {
		t.Errorf("non-member sending a file of the space = %d", r.Code)
	}

	// A link from before the inbox: it lands in a folder of the space.
	ti := annC.mustReceive(map[string]any{"title": "Inbox"})
	a.db.W.Exec("UPDATE transfers SET inbox = 0, target_volume = ?, target_dir = 'Incoming' WHERE id = ?", sp.ID, ti.ID)
	ti = annC.transfer(ti.ID)
	if ti.TargetVol != space || ti.Inbox {
		t.Errorf("target = %+v", ti)
	}
	works := func(want bool, when string) {
		t.Helper()
		code := v.do("GET", ti.recv(""), nil).Code
		give := v.give(ti, "f.txt", "x", "").Code
		if want && (code != 200 || give != 204) || !want && (code != 404 || give != 404) {
			t.Errorf("%s: info = %d, upload = %d", when, code, give)
		}
	}
	works(true, "at first")
	if got := benC.names(space, "Incoming"); got != "f.txt" {
		t.Errorf("the space's folder = %q", got)
	}
	root.do("PUT", member, map[string]any{"canWrite": false})
	works(false, "owner made view-only")
	root.do("PUT", member, map[string]any{"canWrite": true})
	works(true, "owner can edit again")
	a.db.W.Exec("UPDATE users SET disabled = 1 WHERE id = ?", ann)
	works(false, "owner's account disabled")
	a.db.W.Exec("UPDATE users SET disabled = 0 WHERE id = ?", ann)
	works(true, "owner's account enabled again")
	root.do("DELETE", member, nil)
	works(false, "owner removed from the space")
	if got := annC.transfer(ti.ID); got.TargetVol != "" || got.Status != "active" {
		t.Errorf("ann's view of the link after losing access = %+v", got)
	}
	root.do("PUT", member, map[string]any{"canWrite": true})
	works(true, "owner added back")
	if r := root.do("DELETE", "/api/admin/spaces/"+space, map[string]string{"confirm": "Team"}); r.Code != 204 {
		t.Fatalf("delete space = %d", r.Code)
	}
	works(false, "space deleted")
	if got := annC.transfer(ti.ID); got.TargetVol != "" {
		t.Errorf("ann's view of the link after the space is gone = %+v", got)
	}
}

// Receive links cap how much one address can start.
func TestReceiveLinkRateLimit(t *testing.T) {
	a := newTestApp(t)
	mustCreateUser(t, a, "alice", false, false)
	alice, v := loggedIn(t, a, "alice"), visitor(t, a)
	ti := alice.mustReceive(map[string]any{"title": "Flood", "maxFiles": 10000})
	last := 0
	for i := 0; i < 601; i++ {
		var up struct{ ID string }
		r := v.do("POST", ti.recv("/uploads"), map[string]any{"size": 0})
		if last = r.Code; last != 201 {
			break
		}
		r.decode(t, &up)
		v.do("DELETE", ti.recv("/uploads/"+up.ID), nil)
	}
	if last != 429 {
		t.Errorf("the 601st upload from one address = %d, want 429", last)
	}
	v2 := visitor(t, a)
	v2.remote = "198.51.100.4:1000"
	if r := v2.do("POST", ti.recv("/uploads"), map[string]any{"size": 0}); r.Code != 201 {
		t.Errorf("another address = %d, want 201", r.Code)
	}
}
