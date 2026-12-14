package httpx

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"net/http"
	"net/netip"
	"runtime/debug"
	"strings"
	"time"
)

// Middleware wraps a handler.
type Middleware func(http.Handler) http.Handler

// Chain applies middleware so that the first one listed runs first.
func Chain(h http.Handler, mws ...Middleware) http.Handler {
	for i := len(mws) - 1; i >= 0; i-- {
		h = mws[i](h)
	}
	return h
}

// PeerAddr returns the IP of the TCP peer. Forwarding headers are never
// consulted here: with no reverse proxy in front, they are attacker input.
func PeerAddr(r *http.Request) (netip.Addr, bool) {
	ap, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return netip.Addr{}, false
	}
	// Unmap so that ::ffff:100.64.0.1 on a dual-stack socket is matched
	// against IPv4 prefixes; drop the zone so prefixes can match at all.
	return ap.Addr().Unmap().WithZone(""), true
}

// InNets reports whether addr is inside any of the prefixes.
func InNets(addr netip.Addr, nets []netip.Prefix) bool {
	for _, p := range nets {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

// Recover turns a handler panic into a logged 500 instead of a dropped
// connection with a stack trace on stderr.
func Recover(log *slog.Logger) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() {
				v := recover()
				if v == nil {
					return
				}
				if v == http.ErrAbortHandler {
					panic(v) // the documented way to abort a response; let net/http handle it
				}
				log.Error("panic in handler", "id", RequestID(r.Context()), "panic", v, "stack", string(debug.Stack()))
				Error(w, http.StatusInternalServerError, "internal", "Internal server error.")
			}()
			next.ServeHTTP(w, r)
		})
	}
}

type requestIDKey struct{}

// WithRequestID tags each request with a short random ID, echoed in the
// X-Request-Id response header and in the logs.
func WithRequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b [8]byte
		rand.Read(b[:])
		id := hex.EncodeToString(b[:])
		w.Header().Set("X-Request-Id", id)
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), requestIDKey{}, id)))
	})
}

// RequestID returns the ID set by WithRequestID, or "".
func RequestID(ctx context.Context) string {
	id, _ := ctx.Value(requestIDKey{}).(string)
	return id
}

// Allowlist rejects every request whose TCP peer is outside nets. Loopback
// is always allowed (health check, tailscale serve). This is what makes
// plain HTTP acceptable on the private listener: only tailnet devices, whose
// traffic WireGuard already encrypts, can talk to it.
func Allowlist(nets []netip.Prefix, log *slog.Logger) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			addr, ok := PeerAddr(r)
			if !ok || !(addr.IsLoopback() || InNets(addr, nets)) {
				log.Warn("request from address outside NOOK_ALLOWED_NETS rejected", "ip", addr.String())
				w.Header().Set("Connection", "close")
				Error(w, http.StatusForbidden, "forbidden_network", "This address is not allowed to reach this server.")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// Proxies knows which peers are trusted reverse proxies (NOOK_TRUSTED_PROXY).
type Proxies struct {
	Trusted []netip.Prefix
}

// IsHTTPS reports whether the client reached us over TLS, either directly or
// through a trusted proxy (tailscale serve/funnel) that says so.
func (p Proxies) IsHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	if r.Header.Get("X-Forwarded-Proto") != "https" {
		return false
	}
	addr, ok := PeerAddr(r)
	return ok && InNets(addr, p.Trusted)
}

type publicKey struct{}

// MarkPublic tags every request that arrives on the public listener.
func MarkPublic(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), publicKey{}, true)))
	})
}

// ClientIP is the address rate limits and the audit log use. It is the TCP
// peer, with one exception: on the public listener, behind a trusted proxy
// (tailscale funnel), it is the address the proxy reports. Tailscale's
// reverse proxy overwrites X-Forwarded-For with the connection's source
// address, so the last value is the proxy's own and cannot be forged by the
// client. On the private listener the header is never trusted.
func (p Proxies) ClientIP(r *http.Request) string {
	addr, ok := PeerAddr(r)
	if !ok {
		return ""
	}
	if public, _ := r.Context().Value(publicKey{}).(bool); public && InNets(addr, p.Trusted) {
		values := r.Header.Values("X-Forwarded-For")
		if len(values) > 0 {
			parts := strings.Split(values[len(values)-1], ",")
			if fwd, err := netip.ParseAddr(strings.TrimSpace(parts[len(parts)-1])); err == nil {
				return fwd.Unmap().String()
			}
		}
	}
	return addr.String()
}

// ContentSecurityPolicy is sent with every response. No inline scripts or
// styles are allowed, so the frontend must not use any.
const ContentSecurityPolicy = "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data: blob:; " +
	"connect-src 'self'; font-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'"

// SecurityHeaders sets the baseline headers on every response. Handlers
// serving user content override the CSP with a stricter sandbox.
func SecurityHeaders(p Proxies) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h := w.Header()
			h.Set("Content-Security-Policy", ContentSecurityPolicy)
			h.Set("X-Content-Type-Options", "nosniff")
			h.Set("Referrer-Policy", "no-referrer")
			h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
			h.Set("Cross-Origin-Opener-Policy", "same-origin")
			if p.IsHTTPS(r) {
				// Never over plain HTTP: browsers ignore it there, and the
				// beta is plain HTTP by design.
				h.Set("Strict-Transport-Security", "max-age=31536000")
			}
			next.ServeHTTP(w, r)
		})
	}
}

// statusWriter records the status code and body size for the access log.
type statusWriter struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(b)
	w.bytes += int64(n)
	return n, err
}

// Unwrap lets http.ResponseController reach the real writer (deadlines, flush).
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// Logging writes one structured line per request. It logs the matched route
// pattern, never the raw path or query: those carry transfer tokens and
// enrollment codes, which must not end up in logs.
func Logging(log *slog.Logger, listener string) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			sw := &statusWriter{ResponseWriter: w}
			next.ServeHTTP(sw, r)
			route := r.Pattern // filled in by ServeMux on this same *Request
			if route == "" {
				route = "unmatched"
			}
			addr, _ := PeerAddr(r)
			log.Info("request",
				"id", RequestID(r.Context()),
				"listener", listener,
				"method", r.Method,
				"route", route,
				"status", sw.status,
				"bytes", sw.bytes,
				"ms", time.Since(start).Milliseconds(),
				"ip", addr.String(),
			)
		})
	}
}
