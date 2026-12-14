package httpx

import (
	"sync"
	"time"
)

// Limiter allows each key a fixed number of events per time window. It is
// for capping the volume of legitimate-looking requests (uploads through a
// receive link); Backoff is the tool for punishing failures.
type Limiter struct {
	mu      sync.Mutex
	windows map[string]*window
	limit   int
	every   time.Duration
	now     func() time.Time
}

type window struct {
	start time.Time
	count int
}

// NewLimiter allows limit events per key every period.
func NewLimiter(limit int, every time.Duration, now func() time.Time) *Limiter {
	return &Limiter{windows: map[string]*window{}, limit: limit, every: every, now: now}
}

// Allow counts one event for key and reports whether it is within the limit.
func (l *Limiter) Allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	w := l.windows[key]
	if w == nil || now.Sub(w.start) >= l.every {
		if len(l.windows) >= maxBackoffKeys { // keys come from the network: bound the table
			for k, old := range l.windows {
				if now.Sub(old.start) >= l.every {
					delete(l.windows, k)
				}
			}
			if len(l.windows) >= maxBackoffKeys {
				return false
			}
		}
		w = &window{start: now}
		l.windows[key] = w
	}
	w.count++
	return w.count <= l.limit
}
