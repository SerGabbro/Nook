package server

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"nook/internal/config"
	"nook/internal/db"
)

func newTestApp(t *testing.T) *App {
	t.Helper()
	cfg, err := config.Load(nil, func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	cfg.DataDir = t.TempDir()
	database, err := db.Open(context.Background(), filepath.Join(cfg.DataDir, "nook.db"), "test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	a, err := New(cfg, database, slog.New(slog.DiscardHandler), "test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close() })
	return a
}

const tailnetPeer = "100.64.0.7:40000"

func do(h http.Handler, method, target, remote string, hdr map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, nil)
	r.RemoteAddr = remote
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

var wildcard = regexp.MustCompile(`\{[^}]*\}`)

// requestFor turns a mux pattern into a concrete request that matches it.
func requestFor(pattern string) (method, path string) {
	method, path = "GET", pattern
	if m, p, ok := strings.Cut(pattern, " "); ok {
		method, path = m, p
	}
	return method, wildcard.ReplaceAllString(path, "x")
}

// The security property of the public listener: nothing but the public
// transfer routes is reachable through it. Every private route, present and
// future, is walked against the public handler and must be a 404.
func TestPrivateRoutesAreNotExposedOnPublicListener(t *testing.T) {
	a := newTestApp(t)
	public := a.PublicHandler()

	publicPatterns := map[string]bool{}
	for _, r := range a.publicRoutes() {
		publicPatterns[r.Pattern] = true
	}
	checked := 0
	for _, r := range a.privateRoutes() {
		if publicPatterns[r.Pattern] {
			t.Errorf("route %q is listed as both private and public", r.Pattern)
			continue
		}
		method, path := requestFor(r.Pattern)
		// Try with and without a trailing path, since "/api/" style patterns match subtrees.
		for _, p := range []string{path, strings.TrimSuffix(path, "/") + "/extra"} {
			if w := do(public, method, p, "203.0.113.9:1234", nil); w.Code != http.StatusNotFound {
				t.Errorf("private route %q answered %d on the public listener (%s %s)", r.Pattern, w.Code, method, p)
			}
		}
		checked++
	}
	if checked == 0 {
		t.Fatal("no private routes checked")
	}

	// Sanity: the test would notice a leak (the same requests succeed privately).
	private := a.PrivateHandler()
	for _, target := range []string{"/healthz", "/", "/files/some/folder"} {
		if w := do(private, "GET", target, tailnetPeer, nil); w.Code != http.StatusOK {
			t.Errorf("GET %s on the private listener = %d, want 200", target, w.Code)
		}
	}
}

func TestPublicRoutesWorkOnBothListeners(t *testing.T) {
	a := newTestApp(t)
	for name, h := range map[string]http.Handler{"private": a.PrivateHandler(), "public": a.PublicHandler()} {
		for _, target := range []string{"/t/sometoken", "/r/sometoken", "/theme.js"} {
			w := do(h, "GET", target, tailnetPeer, nil)
			if w.Code != http.StatusOK {
				t.Errorf("%s: GET %s = %d, want 200", name, target, w.Code)
			}
			if w.Header().Get("Content-Security-Policy") == "" || w.Header().Get("X-Content-Type-Options") != "nosniff" {
				t.Errorf("%s: GET %s lacks security headers", name, target)
			}
		}
		if w := do(h, "GET", "/t/sometoken", tailnetPeer, nil); !strings.Contains(w.Body.String(), "/p-assets/") || strings.Contains(w.Body.String(), `"/assets/`) {
			t.Errorf("%s: public page does not use the public asset prefix only", name)
		}
	}
}

func TestPrivateListenerRejectsOutsideAddresses(t *testing.T) {
	a := newTestApp(t)
	private := a.PrivateHandler()
	for _, target := range []string{"/", "/healthz", "/api/x", "/t/sometoken", "/assets/x.js"} {
		if w := do(private, "GET", target, "192.168.1.50:1234", nil); w.Code != http.StatusForbidden {
			t.Errorf("GET %s from a LAN address = %d, want 403", target, w.Code)
		}
	}
	if w := do(private, "GET", "/healthz", "127.0.0.1:1234", nil); w.Code != http.StatusOK {
		t.Errorf("health check from loopback = %d", w.Code)
	}
}

func TestSPAAndAPIFallbacks(t *testing.T) {
	a := newTestApp(t)
	private := a.PrivateHandler()

	w := do(private, "GET", "/settings", tailnetPeer, nil)
	body := w.Body.String()
	if w.Code != 200 || !strings.Contains(w.Header().Get("Content-Type"), "text/html") || !strings.Contains(body, `src="/theme.js"`) {
		t.Errorf("SPA shell: %d %s", w.Code, w.Header().Get("Content-Type"))
	}
	if strings.Contains(body, "<style") || regexp.MustCompile(`<script(?:[^>]*)>[^<]`).MatchString(body) || strings.Contains(body, "style=") {
		t.Error("SPA shell contains inline script or style, which the CSP forbids")
	}

	w = do(private, "GET", "/api/does-not-exist", tailnetPeer, nil)
	if w.Code != 404 || !strings.Contains(w.Body.String(), `"code":"not_found"`) {
		t.Errorf("unknown API path: %d %s", w.Code, w.Body)
	}
	if w := do(private, "GET", "/assets/", tailnetPeer, nil); w.Code != 404 {
		t.Errorf("asset directory listing = %d, want 404", w.Code)
	}
	if w := do(private, "GET", "/assets/missing.js", tailnetPeer, nil); w.Code != 404 {
		t.Errorf("missing asset = %d, want 404", w.Code)
	}
}

func TestEmbeddedAssetsAreServed(t *testing.T) {
	a := newTestApp(t)
	private := a.PrivateHandler()
	shell := do(private, "GET", "/", tailnetPeer, nil).Body.String()
	m := regexp.MustCompile(`"(/assets/[^"]+\.js)"`).FindStringSubmatch(shell)
	if m == nil {
		t.Fatalf("no script asset referenced in the SPA shell:\n%s", shell)
	}
	w := do(private, "GET", m[1], tailnetPeer, nil)
	if w.Code != 200 || !strings.Contains(w.Header().Get("Content-Type"), "javascript") || !strings.Contains(w.Header().Get("Cache-Control"), "immutable") {
		t.Errorf("GET %s = %d %v", m[1], w.Code, w.Header())
	}
	// Private assets are not available on the public listener.
	if w := do(a.PublicHandler(), "GET", m[1], tailnetPeer, nil); w.Code != 404 {
		t.Errorf("private asset on the public listener = %d, want 404", w.Code)
	}
}

func TestCrossOriginWritesAreRejected(t *testing.T) {
	a := newTestApp(t)
	for name, h := range map[string]http.Handler{"private": a.PrivateHandler(), "public": a.PublicHandler()} {
		w := do(h, "POST", "/api/anything", tailnetPeer, map[string]string{"Sec-Fetch-Site": "cross-site"})
		if w.Code != http.StatusForbidden {
			t.Errorf("%s: cross-site POST = %d, want 403", name, w.Code)
		}
		w = do(h, "POST", "/api/anything", tailnetPeer, map[string]string{"Origin": "http://evil.example"})
		if w.Code != http.StatusForbidden {
			t.Errorf("%s: POST with foreign Origin = %d, want 403", name, w.Code)
		}
	}
	// Same-origin writes pass the CSRF check (and then hit the JSON 404).
	w := do(a.PrivateHandler(), "POST", "/api/anything", tailnetPeer, map[string]string{"Sec-Fetch-Site": "same-origin"})
	if w.Code != http.StatusNotFound {
		t.Errorf("same-origin POST = %d, want 404", w.Code)
	}
}
