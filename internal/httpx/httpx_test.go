package httpx

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"
)

var discard = slog.New(slog.DiscardHandler)

func ok(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) }

func prefixes(ss ...string) []netip.Prefix {
	var out []netip.Prefix
	for _, s := range ss {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}

func TestAllowlist(t *testing.T) {
	tailscale := prefixes("100.64.0.0/10", "fd7a:115c:a1e0::/48")
	withLAN := append(prefixes("192.168.1.0/24"), tailscale...)
	cases := []struct {
		remote string
		nets   []netip.Prefix
		want   int
	}{
		{"100.64.0.1:5000", tailscale, 200},
		{"100.127.255.254:5000", tailscale, 200},
		{"[fd7a:115c:a1e0::1]:5000", tailscale, 200},
		{"[fd7a:115c:a1e0:ab12:4843:cd96:6258:b240]:5000", tailscale, 200},
		{"[::ffff:100.100.100.100]:5000", tailscale, 200}, // IPv4-mapped on a dual-stack socket
		{"127.0.0.1:5000", tailscale, 200},
		{"[::1]:5000", tailscale, 200},
		{"127.0.0.1:5000", nil, 200}, // loopback even with an empty list
		{"100.63.255.255:5000", tailscale, 403},
		{"100.128.0.0:5000", tailscale, 403},
		{"8.8.8.8:5000", tailscale, 403},
		{"192.168.1.20:5000", tailscale, 403},
		{"10.0.0.5:5000", tailscale, 403},
		{"[2001:db8::1]:5000", tailscale, 403},
		{"[fd7a:115c:a1e1::1]:5000", tailscale, 403},
		{"[::ffff:8.8.8.8]:5000", tailscale, 403},
		{"[fe80::1%eth0]:5000", tailscale, 403},
		{"192.168.1.20:5000", withLAN, 200}, // LAN only when configured
		{"192.168.2.20:5000", withLAN, 403},
		{"garbage", tailscale, 403},
		{"", tailscale, 403},
	}
	for _, c := range cases {
		h := Allowlist(c.nets, discard)(http.HandlerFunc(ok))
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = c.remote
		// Forwarding headers must not influence the decision.
		r.Header.Set("X-Forwarded-For", "100.64.0.1")
		r.Header.Set("X-Real-IP", "100.64.0.1")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != c.want {
			t.Errorf("remote %q nets %v: status %d, want %d", c.remote, c.nets, w.Code, c.want)
		}
		if c.want == 403 && strings.Contains(w.Body.String(), "ok") {
			t.Errorf("remote %q: handler ran despite rejection", c.remote)
		}
	}
}

func TestSecurityHeaders(t *testing.T) {
	h := SecurityHeaders(Proxies{Trusted: prefixes("127.0.0.1/32")})(http.HandlerFunc(ok))
	get := func(remote string, mod func(*http.Request)) http.Header {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = remote
		if mod != nil {
			mod(r)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Header()
	}

	hd := get("100.64.0.1:1", nil)
	want := map[string]string{
		"Content-Security-Policy":    "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data: blob:; connect-src 'self'; font-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'",
		"X-Content-Type-Options":     "nosniff",
		"Referrer-Policy":            "no-referrer",
		"Permissions-Policy":         "camera=(), microphone=(), geolocation=()",
		"Cross-Origin-Opener-Policy": "same-origin",
	}
	for k, v := range want {
		if hd.Get(k) != v {
			t.Errorf("%s = %q, want %q", k, hd.Get(k), v)
		}
	}
	if hd.Get("Strict-Transport-Security") != "" {
		t.Error("HSTS sent over plain HTTP")
	}

	xfp := func(r *http.Request) { r.Header.Set("X-Forwarded-Proto", "https") }
	if get("100.64.0.1:1", xfp).Get("Strict-Transport-Security") != "" {
		t.Error("X-Forwarded-Proto trusted from a non-proxy peer")
	}
	if get("127.0.0.1:1", xfp).Get("Strict-Transport-Security") == "" {
		t.Error("no HSTS behind a trusted HTTPS proxy")
	}
	if get("100.64.0.1:1", func(r *http.Request) { r.TLS = &tls.ConnectionState{} }).Get("Strict-Transport-Security") == "" {
		t.Error("no HSTS over direct TLS")
	}
}

func TestLoggingNeverLogsPathOrQuery(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&buf, nil))
	mux := http.NewServeMux()
	mux.HandleFunc("GET /t/{token}", ok)
	h := Chain(mux, WithRequestID, Logging(log, "private"))

	for _, target := range []string{"/t/SECRETTOKEN?pw=SECRETQUERY", "/nope/SECRETTOKEN"} {
		r := httptest.NewRequest("GET", target, nil)
		r.RemoteAddr = "100.64.0.9:1234"
		h.ServeHTTP(httptest.NewRecorder(), r)
	}
	out := buf.String()
	if strings.Contains(out, "SECRET") {
		t.Fatalf("log leaks request path or query: %s", out)
	}
	var line map[string]any
	if err := json.Unmarshal([]byte(strings.SplitN(out, "\n", 2)[0]), &line); err != nil {
		t.Fatal(err)
	}
	if line["route"] != "GET /t/{token}" || line["status"] != float64(200) || line["ip"] != "100.64.0.9" || line["id"] == "" {
		t.Errorf("unexpected log line: %v", line)
	}
	if !strings.Contains(out, `"route":"unmatched"`) || !strings.Contains(out, `"status":404`) {
		t.Errorf("unmatched request not logged as such: %s", out)
	}
}

func TestRecover(t *testing.T) {
	h := Chain(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") }), Recover(discard))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if w.Code != 500 || !strings.Contains(w.Body.String(), `"code":"internal"`) || strings.Contains(w.Body.String(), "boom") {
		t.Errorf("got %d %s", w.Code, w.Body)
	}
}

func TestDecodeJSON(t *testing.T) {
	type in struct {
		Name string `json:"name"`
	}
	try := func(body string) (int, in) {
		var v in
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/", strings.NewReader(body))
		if DecodeJSON(w, r, &v) {
			return 200, v
		}
		return w.Code, v
	}
	if code, v := try(`{"name":"a"}`); code != 200 || v.Name != "a" {
		t.Errorf("valid body: %d %+v", code, v)
	}
	for _, body := range []string{``, `{`, `{"name":"a","extra":1}`, `{"name":"a"}{"name":"b"}`, `[]`} {
		if code, _ := try(body); code != 400 {
			t.Errorf("body %q: status %d, want 400", body, code)
		}
	}
	if code, _ := try(`{"name":"` + strings.Repeat("a", MaxJSONBody) + `"}`); code != 413 {
		t.Errorf("oversized body: status %d, want 413", code)
	}
}

func TestErrorFormat(t *testing.T) {
	w := httptest.NewRecorder()
	Error(w, 409, "conflict", "Already exists.")
	if w.Code != 409 || strings.TrimSpace(w.Body.String()) != `{"error":{"code":"conflict","message":"Already exists."}}` {
		t.Errorf("got %d %s", w.Code, w.Body)
	}
}

// X-Forwarded-For is believed in exactly one situation: on the public
// listener, from a trusted proxy.
func TestClientIP(t *testing.T) {
	p := Proxies{Trusted: []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}}
	ip := func(public bool, remote string, xff ...string) string {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = remote
		for _, v := range xff {
			r.Header.Add("X-Forwarded-For", v)
		}
		var got string
		var h http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got = p.ClientIP(r) })
		if public {
			h = MarkPublic(h)
		}
		h.ServeHTTP(httptest.NewRecorder(), r)
		return got
	}
	for _, tc := range []struct {
		name   string
		public bool
		remote string
		xff    []string
		want   string
	}{
		{"public, trusted proxy", true, "127.0.0.1:5000", []string{"203.0.113.9"}, "203.0.113.9"},
		{"public, trusted proxy, client-supplied values first", true, "127.0.0.1:5000", []string{"1.2.3.4, 5.6.7.8", "9.9.9.9, 203.0.113.9"}, "203.0.113.9"},
		{"public, trusted proxy, IPv6", true, "127.0.0.1:5000", []string{"2001:db8::1"}, "2001:db8::1"},
		{"public, trusted proxy, garbage", true, "127.0.0.1:5000", []string{"not an address"}, "127.0.0.1"},
		{"public, trusted proxy, no header", true, "127.0.0.1:5000", nil, "127.0.0.1"},
		{"public, untrusted peer", true, "198.51.100.7:5000", []string{"203.0.113.9"}, "198.51.100.7"},
		{"private, even from the proxy", false, "127.0.0.1:5000", []string{"203.0.113.9"}, "127.0.0.1"},
		{"private, tailnet peer", false, "100.64.0.7:5000", []string{"203.0.113.9"}, "100.64.0.7"},
	} {
		if got := ip(tc.public, tc.remote, tc.xff...); got != tc.want {
			t.Errorf("%s: ClientIP = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestLimiter(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	l := NewLimiter(3, time.Minute, func() time.Time { return now })
	for i := range 3 {
		if !l.Allow("a") {
			t.Fatalf("event %d refused", i+1)
		}
	}
	if l.Allow("a") {
		t.Error("the fourth event in a window was allowed")
	}
	if !l.Allow("b") {
		t.Error("another key was refused")
	}
	now = now.Add(61 * time.Second)
	if !l.Allow("a") {
		t.Error("refused in the next window")
	}
}
