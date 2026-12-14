package server

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"nook/internal/auth"
)

const goodPassword = "a-fine-long-passphrase"

func init() {
	// Real Argon2 parameters (64 MiB) would make the suite crawl.
	auth.HashParams = auth.Params{MemoryKiB: 64, Time: 1, Threads: 1}
}

// client is a minimal browser: one peer address, one cookie jar.
type client struct {
	t       *testing.T
	h       http.Handler
	remote  string
	cookies map[string]string
	tls     bool
}

func newClient(t *testing.T, a *App) *client {
	return &client{t: t, h: a.PrivateHandler(), remote: tailnetPeer, cookies: map[string]string{}}
}

type response struct {
	*httptest.ResponseRecorder
}

func (r response) errorCode() string {
	var body struct {
		Error struct{ Code string } `json:"error"`
	}
	json.Unmarshal(r.Body.Bytes(), &body)
	return body.Error.Code
}

func (r response) decode(t *testing.T, v any) {
	t.Helper()
	if err := json.Unmarshal(r.Body.Bytes(), v); err != nil {
		t.Fatalf("bad JSON %q: %v", r.Body.String(), err)
	}
}

func (c *client) do(method, path string, body any) response {
	c.t.Helper()
	var rd *strings.Reader
	if body != nil {
		js, _ := json.Marshal(body)
		rd = strings.NewReader(string(js))
	} else {
		rd = strings.NewReader("")
	}
	r := httptest.NewRequest(method, path, rd)
	r.RemoteAddr = c.remote
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	r.Header.Set("User-Agent", "test-browser")
	if c.tls {
		r.TLS = &tls.ConnectionState{}
	}
	for k, v := range c.cookies {
		r.AddCookie(&http.Cookie{Name: k, Value: v})
	}
	w := httptest.NewRecorder()
	c.h.ServeHTTP(w, r)
	for _, ck := range w.Result().Cookies() {
		if ck.MaxAge < 0 || ck.Value == "" {
			delete(c.cookies, ck.Name)
		} else {
			c.cookies[ck.Name] = ck.Value
		}
	}
	return response{w}
}

func (c *client) login(username, password string) response {
	c.t.Helper()
	return c.do("POST", "/api/auth/login", map[string]string{"username": username, "password": password})
}

func mustCreateUser(t *testing.T, a *App, name string, admin, mustChange bool) int64 {
	t.Helper()
	id, err := auth.CreateUser(context.Background(), a.db, name, goodPassword, admin, mustChange)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func count(t *testing.T, a *App, query string, args ...any) int {
	t.Helper()
	var n int
	if err := a.db.R.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestLoginLogout(t *testing.T) {
	a := newTestApp(t)
	mustCreateUser(t, a, "alice", true, false)
	c := newClient(t, a)

	if r := c.do("GET", "/api/me", nil); r.Code != 401 || r.errorCode() != "unauthenticated" {
		t.Fatalf("anonymous /api/me = %d %s", r.Code, r.Body)
	}

	// Unknown user and wrong password are indistinguishable.
	r1 := c.login("nobody", goodPassword)
	r2 := c.login("alice", "not-the-right-password")
	if r1.Code != 401 || r2.Code != 401 || r1.Body.String() != r2.Body.String() || r1.errorCode() != "invalid_credentials" {
		t.Fatalf("unknown user: %d %s; wrong password: %d %s", r1.Code, r1.Body, r2.Code, r2.Body)
	}
	if len(c.cookies) != 0 {
		t.Fatal("cookie set by a failed login")
	}

	r := c.login("  Alice ", goodPassword) // names are case-insensitive
	if r.Code != 200 {
		t.Fatalf("login = %d %s", r.Code, r.Body)
	}
	var me struct {
		User struct {
			Username           string
			IsAdmin            bool
			MustChangePassword bool
			Theme              string
		}
	}
	r.decode(t, &me)
	if me.User.Username != "alice" || !me.User.IsAdmin || me.User.MustChangePassword || me.User.Theme != "system" {
		t.Errorf("login response: %+v", me)
	}
	if strings.Contains(r.Body.String(), "argon2") || strings.Contains(strings.ToLower(r.Body.String()), "hash") {
		t.Errorf("login response leaks the password hash: %s", r.Body)
	}

	// Cookie attributes.
	var cookie *http.Cookie
	for _, ck := range r.Result().Cookies() {
		if ck.Name == "nook_session" {
			cookie = ck
		}
	}
	if cookie == nil || !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode || cookie.Path != "/" || cookie.Secure || cookie.MaxAge != 30*24*3600 {
		t.Fatalf("session cookie: %+v", cookie)
	}
	if len(cookie.Value) != 43 { // 32 bytes, base64url
		t.Errorf("token length %d, want 43", len(cookie.Value))
	}
	// Only the hash of the token is stored.
	sum := sha256.Sum256([]byte(cookie.Value))
	if count(t, a, "SELECT count(*) FROM sessions WHERE token_hash = ?", hex.EncodeToString(sum[:])) != 1 {
		t.Error("session not stored under sha256(token)")
	}
	if count(t, a, "SELECT count(*) FROM sessions WHERE token_hash = ?", cookie.Value) != 0 {
		t.Error("raw token stored in the database")
	}

	if r := c.do("GET", "/api/me", nil); r.Code != 200 || r.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("/api/me = %d %s", r.Code, r.Body)
	}

	// Logging in again rotates the session instead of keeping the old one.
	old := c.cookies["nook_session"]
	if r := c.login("alice", goodPassword); r.Code != 200 || c.cookies["nook_session"] == old {
		t.Fatal("second login did not issue a new session")
	}
	if n := count(t, a, "SELECT count(*) FROM sessions"); n != 1 {
		t.Errorf("%d sessions after re-login, want 1 (old one revoked)", n)
	}

	token := c.cookies["nook_session"]
	if r := c.do("POST", "/api/auth/logout", nil); r.Code != 204 || len(c.cookies) != 0 {
		t.Fatalf("logout = %d, cookies %v", r.Code, c.cookies)
	}
	// The old token is dead server-side, not just forgotten by the browser.
	c.cookies["nook_session"] = token
	if r := c.do("GET", "/api/me", nil); r.Code != 401 {
		t.Errorf("token still valid after logout: %d", r.Code)
	}

	for _, action := range []string{"login", "login_failed", "logout"} {
		if count(t, a, "SELECT count(*) FROM audit_log WHERE action = ?", action) == 0 {
			t.Errorf("no audit entry for %s", action)
		}
	}
	if n := count(t, a, "SELECT count(*) FROM audit_log WHERE detail LIKE '%passphrase%' OR detail LIKE '%not-the-right%'"); n != 0 {
		t.Error("a password ended up in the audit log")
	}
}

func TestCookieIsSecureOverTLS(t *testing.T) {
	a := newTestApp(t)
	mustCreateUser(t, a, "alice", false, false)
	c := newClient(t, a)
	c.tls = true
	r := c.login("alice", goodPassword)
	for _, ck := range r.Result().Cookies() {
		if ck.Name == "nook_session" && !ck.Secure {
			t.Error("cookie without Secure over TLS")
		}
	}
	if r.Header().Get("Strict-Transport-Security") == "" {
		t.Error("no HSTS over TLS")
	}
}

func TestLoginRateLimit(t *testing.T) {
	a := newTestApp(t)
	mustCreateUser(t, a, "alice", false, false)
	mustCreateUser(t, a, "bob", false, false)
	now := time.Now()
	a.auth.SetClock(func() time.Time { return now })

	attacker := newClient(t, a)
	attacker.remote = "100.64.0.66:1000"
	for i := 0; i < 5; i++ {
		if r := attacker.login("alice", "wrong-password-number-x"); r.Code != 401 {
			t.Fatalf("attempt %d = %d", i+1, r.Code)
		}
	}
	// Blocked now, even with the right password, and told for how long.
	r := attacker.login("alice", goodPassword)
	if r.Code != 429 || r.errorCode() != "too_many_attempts" || r.Header().Get("Retry-After") != "30" {
		t.Fatalf("6th attempt = %d %s (Retry-After %q)", r.Code, r.Body, r.Header().Get("Retry-After"))
	}
	// Per IP: the attacker cannot move on to another account either.
	if r := attacker.login("bob", goodPassword); r.Code != 429 {
		t.Errorf("same IP, other user = %d, want 429", r.Code)
	}
	// Per username: alice is protected from other addresses too…
	other := newClient(t, a)
	other.remote = "100.64.0.77:1000"
	if r := other.login("alice", goodPassword); r.Code != 429 {
		t.Errorf("other IP, attacked user = %d, want 429", r.Code)
	}
	// …while unrelated users on unrelated addresses are unaffected.
	if r := other.login("bob", goodPassword); r.Code != 200 {
		t.Errorf("other IP, other user = %d, want 200", r.Code)
	}

	now = now.Add(31 * time.Second)
	if r := other.login("alice", goodPassword); r.Code != 200 {
		t.Errorf("after the backoff = %d, want 200", r.Code)
	}
	// One more failure doubles the wait.
	now = now.Add(time.Second)
	attacker.login("alice", "wrong-password-number-x")
	if r := attacker.login("alice", goodPassword); r.Code != 429 || r.Header().Get("Retry-After") != "60" {
		t.Errorf("after 6 failures: %d, Retry-After %q, want 429/60", r.Code, r.Header().Get("Retry-After"))
	}
}

func TestForcedPasswordChange(t *testing.T) {
	a := newTestApp(t)
	mustCreateUser(t, a, "carol", false, true) // temporary password
	c := newClient(t, a)
	second := newClient(t, a) // another browser of the same user
	second.login("carol", goodPassword)

	r := c.login("carol", goodPassword)
	var me struct {
		User struct{ MustChangePassword bool }
	}
	r.decode(t, &me)
	if r.Code != 200 || !me.User.MustChangePassword {
		t.Fatalf("login = %d %s", r.Code, r.Body)
	}
	// Allowed while pending: who am I. Everything else is blocked.
	if r := c.do("GET", "/api/me", nil); r.Code != 200 {
		t.Errorf("/api/me while pending = %d", r.Code)
	}
	for _, req := range [][2]string{{"GET", "/api/me/sessions"}, {"PUT", "/api/me/theme"}, {"POST", "/api/me/sessions/revoke-others"}} {
		if r := c.do(req[0], req[1], map[string]string{"theme": "dark"}); r.Code != 403 || r.errorCode() != "password_change_required" {
			t.Errorf("%s %s while pending = %d %s", req[0], req[1], r.Code, r.errorCode())
		}
	}

	change := func(current, next string) response {
		return c.do("POST", "/api/me/password", map[string]string{"currentPassword": current, "newPassword": next})
	}
	if r := change("wrong-current-password", "brand-new-passphrase-1"); r.Code != 403 || r.errorCode() != "wrong_password" {
		t.Errorf("wrong current password = %d %s", r.Code, r.errorCode())
	}
	for _, weak := range []string{"short", goodPassword, "password1234", "carol-carol-carol-x"} {
		if r := change(goodPassword, weak); r.Code != 400 || r.errorCode() != "weak_password" {
			t.Errorf("new password %q = %d %s", weak, r.Code, r.errorCode())
		}
	}

	oldToken := c.cookies["nook_session"]
	r = change(goodPassword, "brand-new-passphrase-1")
	r.decode(t, &me)
	if r.Code != 200 || me.User.MustChangePassword {
		t.Fatalf("change = %d %s", r.Code, r.Body)
	}
	if c.cookies["nook_session"] == oldToken || c.cookies["nook_session"] == "" {
		t.Error("session not rotated on password change")
	}
	if r := c.do("GET", "/api/me/sessions", nil); r.Code != 200 {
		t.Errorf("still gated after the change: %d", r.Code)
	}
	// Every other session of the user is gone.
	if r := second.do("GET", "/api/me", nil); r.Code != 401 {
		t.Errorf("other browser still signed in after password change: %d", r.Code)
	}
	if n := count(t, a, "SELECT count(*) FROM sessions"); n != 1 {
		t.Errorf("%d sessions left, want 1", n)
	}
	fresh := newClient(t, a)
	if r := fresh.login("carol", goodPassword); r.Code != 401 {
		t.Errorf("old password still works: %d", r.Code)
	}
	if r := fresh.login("carol", "brand-new-passphrase-1"); r.Code != 200 {
		t.Errorf("new password rejected: %d", r.Code)
	}
	if count(t, a, "SELECT count(*) FROM audit_log WHERE action = 'password_change'") != 1 {
		t.Error("password change not audited")
	}
}

func TestResetNoticeIsShownOnce(t *testing.T) {
	a := newTestApp(t)
	id := mustCreateUser(t, a, "dave", false, false)
	if err := auth.SetPassword(context.Background(), a.db, id, "dave", "temporary-pass-1234x", true, "Your password was reset."); err != nil {
		t.Fatal(err)
	}
	c := newClient(t, a)
	var out struct{ Notice string }
	c.login("dave", "temporary-pass-1234x").decode(t, &out)
	if out.Notice != "Your password was reset." {
		t.Errorf("first login notice = %q", out.Notice)
	}
	out.Notice = ""
	newClient(t, a).login("dave", "temporary-pass-1234x").decode(t, &out)
	if out.Notice != "" {
		t.Errorf("notice shown twice: %q", out.Notice)
	}
}

func TestSessionListAndRevoke(t *testing.T) {
	a := newTestApp(t)
	mustCreateUser(t, a, "alice", false, false)
	mustCreateUser(t, a, "bob", false, false)
	laptop, phone, bob := newClient(t, a), newClient(t, a), newClient(t, a)
	laptop.login("alice", goodPassword)
	phone.login("alice", goodPassword)
	bob.login("bob", goodPassword)

	type sess struct {
		ID        string
		Current   bool
		IP        string
		UserAgent string
	}
	list := func(c *client) []sess {
		var out struct{ Sessions []sess }
		r := c.do("GET", "/api/me/sessions", nil)
		if r.Code != 200 {
			t.Fatalf("list = %d", r.Code)
		}
		r.decode(t, &out)
		return out.Sessions
	}
	ss := list(laptop)
	if len(ss) != 2 {
		t.Fatalf("alice sees %d sessions, want 2 (and none of bob's)", len(ss))
	}
	var phoneID string
	current := 0
	for _, s := range ss {
		if s.Current {
			current++
		} else {
			phoneID = s.ID
		}
		if len(s.ID) != 16 || s.IP != "100.64.0.7" || s.UserAgent != "test-browser" {
			t.Errorf("session info: %+v", s)
		}
	}
	if current != 1 {
		t.Fatalf("%d sessions marked current", current)
	}

	// Bob cannot revoke Alice's session.
	if r := bob.do("DELETE", "/api/me/sessions/"+phoneID, nil); r.Code != 404 {
		t.Errorf("revoking someone else's session = %d, want 404", r.Code)
	}
	if r := phone.do("GET", "/api/me", nil); r.Code != 200 {
		t.Fatal("bob revoked alice's session")
	}
	for _, bad := range []string{"zzzzzzzzzzzzzzzz", "abc", "%25%25%25%25%25%25%25%25%25%25%25%25%25%25%25%25"} {
		if r := laptop.do("DELETE", "/api/me/sessions/"+bad, nil); r.Code != 404 {
			t.Errorf("revoke %q = %d, want 404", bad, r.Code)
		}
	}

	if r := laptop.do("DELETE", "/api/me/sessions/"+phoneID, nil); r.Code != 204 {
		t.Fatalf("revoke = %d", r.Code)
	}
	if r := phone.do("GET", "/api/me", nil); r.Code != 401 {
		t.Errorf("revoked session still works: %d", r.Code)
	}

	// "Sign out everywhere else" keeps only the current session.
	phone.login("alice", goodPassword)
	newClient(t, a).login("alice", goodPassword)
	var out struct{ Revoked int }
	laptop.do("POST", "/api/me/sessions/revoke-others", nil).decode(t, &out)
	if out.Revoked != 2 || len(list(laptop)) != 1 {
		t.Errorf("revoked %d, %d left", out.Revoked, len(list(laptop)))
	}
	if r := bob.do("GET", "/api/me", nil); r.Code != 200 {
		t.Error("revoke-others signed out another user")
	}
}

func TestSessionExpiry(t *testing.T) {
	a := newTestApp(t)
	mustCreateUser(t, a, "alice", false, false)
	now := time.Now()
	a.auth.SetClock(func() time.Time { return now })
	day := 24 * time.Hour

	// Idle timeout: 7 days without a request.
	idle := newClient(t, a)
	idle.login("alice", goodPassword)
	now = now.Add(6 * day)
	if r := idle.do("GET", "/api/me", nil); r.Code != 200 {
		t.Fatalf("after 6 idle days = %d", r.Code)
	}
	now = now.Add(7*day + time.Second)
	if r := idle.do("GET", "/api/me", nil); r.Code != 401 {
		t.Errorf("after 7 idle days = %d, want 401", r.Code)
	}

	// Absolute timeout: 30 days, however active.
	active := newClient(t, a)
	active.login("alice", goodPassword)
	for i := 0; i < 29; i++ {
		now = now.Add(day)
		if r := active.do("GET", "/api/me", nil); r.Code != 200 {
			t.Fatalf("day %d = %d", i+1, r.Code)
		}
	}
	now = now.Add(day + time.Second)
	if r := active.do("GET", "/api/me", nil); r.Code != 401 {
		t.Errorf("after 30 days = %d, want 401", r.Code)
	}

	if err := a.auth.PurgeExpiredSessions(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := count(t, a, "SELECT count(*) FROM sessions"); n != 0 {
		t.Errorf("%d expired sessions survived the purge", n)
	}
}

func TestDisabledUser(t *testing.T) {
	a := newTestApp(t)
	mustCreateUser(t, a, "alice", false, false)
	c := newClient(t, a)
	c.login("alice", goodPassword)
	if _, err := a.db.W.Exec("UPDATE users SET disabled = 1 WHERE username = 'alice'"); err != nil {
		t.Fatal(err)
	}
	if r := c.do("GET", "/api/me", nil); r.Code != 401 {
		t.Errorf("disabled user's session still works: %d", r.Code)
	}
	wrong := newClient(t, a).login("alice", "not-the-right-password")
	right := newClient(t, a).login("alice", goodPassword)
	if right.Code != 401 || right.Body.String() != wrong.Body.String() {
		t.Errorf("disabled account is distinguishable: %d %s", right.Code, right.Body)
	}
}

func TestPasswordHashIsUpgradedOnLogin(t *testing.T) {
	a := newTestApp(t)
	mustCreateUser(t, a, "alice", false, false)
	old := auth.HashParams
	auth.HashParams = auth.Params{MemoryKiB: 128, Time: 2, Threads: 1}
	defer func() { auth.HashParams = old }()

	if r := newClient(t, a).login("alice", goodPassword); r.Code != 200 {
		t.Fatalf("login = %d", r.Code)
	}
	var hash string
	a.db.R.QueryRow("SELECT password_hash FROM users WHERE username = 'alice'").Scan(&hash)
	if !strings.Contains(hash, "m=128,t=2,p=1") {
		t.Errorf("hash not upgraded: %s", hash)
	}
	if r := newClient(t, a).login("alice", goodPassword); r.Code != 200 {
		t.Errorf("login after upgrade = %d", r.Code)
	}
}

func TestRequireAdmin(t *testing.T) {
	a := newTestApp(t)
	mustCreateUser(t, a, "root", true, false)
	mustCreateUser(t, a, "user", false, false)
	mustCreateUser(t, a, "newadmin", true, true) // admin with a temporary password
	h := a.auth.RequireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(auth.FromContext(r.Context()).User.Username))
	}))
	try := func(name string) int {
		c := newClient(t, a)
		if name != "" {
			c.login(name, goodPassword)
		}
		c.h = h
		return c.do("GET", "/api/admin/anything", nil).Code
	}
	for name, want := range map[string]int{"": 401, "user": 403, "newadmin": 403, "root": 200} {
		if got := try(name); got != want {
			t.Errorf("%q on an admin route = %d, want %d", name, got, want)
		}
	}
}

func TestCrossSiteLoginIsRejected(t *testing.T) {
	a := newTestApp(t)
	mustCreateUser(t, a, "alice", false, false)
	r := httptest.NewRequest("POST", "/api/auth/login", strings.NewReader(`{"username":"alice","password":"`+goodPassword+`"}`))
	r.RemoteAddr = tailnetPeer
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	w := httptest.NewRecorder()
	a.PrivateHandler().ServeHTTP(w, r)
	if w.Code != 403 || len(w.Result().Cookies()) != 0 {
		t.Errorf("cross-site login = %d, cookies %v", w.Code, w.Result().Cookies())
	}
}
