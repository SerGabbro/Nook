package httpx

import (
	"sync"
	"time"
)

// Backoff slows down repeated failures per key (an IP, a username): the
// first few are free, then every further failure blocks the key for a
// period that doubles each time, up to a ceiling. It lives in memory only;
// a restart forgets it, which is fine for a rate limiter.
type Backoff struct {
	mu      sync.Mutex
	entries map[string]*backoffEntry
	free    int           // failures allowed before blocking starts
	base    time.Duration // first block duration
	max     time.Duration // longest block duration; also how long failures are remembered
	now     func() time.Time
}

type backoffEntry struct {
	failures int
	last     time.Time
	until    time.Time
}

// maxBackoffKeys bounds memory: keys come from attacker-controlled input.
const maxBackoffKeys = 10000

// NewBackoff returns the login policy from the plan: 5 failures, then
// exponential backoff (30 s, 1 min, 2 min, …) capped at 15 minutes.
func NewBackoff(now func() time.Time) *Backoff {
	return &Backoff{entries: map[string]*backoffEntry{}, free: 5, base: 30 * time.Second, max: 15 * time.Minute, now: now}
}

// RetryAfter returns how long key is still blocked, or 0 if it may try.
func (b *Backoff) RetryAfter(key string) time.Duration {
	b.mu.Lock()
	defer b.mu.Unlock()
	e := b.entries[key]
	if e == nil {
		return 0
	}
	now := b.now()
	if now.Sub(e.last) > b.max {
		delete(b.entries, key) // old failures are forgiven
		return 0
	}
	if d := e.until.Sub(now); d > 0 {
		return d
	}
	return 0
}

// Fail records one failure for key.
func (b *Backoff) Fail(key string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	e := b.entries[key]
	if e != nil && now.Sub(e.last) > b.max {
		e = nil
	}
	if e == nil {
		if len(b.entries) >= maxBackoffKeys {
			b.prune(now)
		}
		e = &backoffEntry{}
		b.entries[key] = e
	}
	e.failures++
	e.last = now
	if over := e.failures - b.free; over >= 0 {
		block := b.max
		if over < 16 { // avoid shifting into overflow
			if d := b.base << over; d < b.max {
				block = d
			}
		}
		e.until = now.Add(block)
	}
}

// Reset forgets the failures of key (after a success).
func (b *Backoff) Reset(key string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.entries, key)
}

// prune drops forgiven entries; if the table is still full it drops the
// entries that are not currently blocking anyone.
func (b *Backoff) prune(now time.Time) {
	for k, e := range b.entries {
		if now.Sub(e.last) > b.max {
			delete(b.entries, k)
		}
	}
	if len(b.entries) < maxBackoffKeys {
		return
	}
	for k, e := range b.entries {
		if !e.until.After(now) {
			delete(b.entries, k)
		}
	}
}
