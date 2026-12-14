package httpx

import (
	"fmt"
	"testing"
	"time"
)

func TestBackoff(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	b := NewBackoff(func() time.Time { return now })

	for i := 0; i < 4; i++ {
		b.Fail("k")
		if d := b.RetryAfter("k"); d != 0 {
			t.Fatalf("blocked after %d failures (%v)", i+1, d)
		}
	}
	// 5th failure starts the backoff; it doubles up to the 15 minute cap.
	want := []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 15 * time.Minute, 15 * time.Minute}
	for i, w := range want {
		b.Fail("k")
		if d := b.RetryAfter("k"); d != w {
			t.Fatalf("failure %d: blocked for %v, want %v", 5+i, d, w)
		}
		now = now.Add(w) // wait it out
		if d := b.RetryAfter("k"); d != 0 {
			t.Fatalf("still blocked after waiting: %v", d)
		}
	}
	if b.RetryAfter("other") != 0 {
		t.Error("unrelated key blocked")
	}

	// A success resets; so does 15 minutes of silence.
	b.Fail("k")
	b.Reset("k")
	if b.RetryAfter("k") != 0 {
		t.Error("blocked after reset")
	}
	for i := 0; i < 4; i++ {
		b.Fail("q")
	}
	now = now.Add(16 * time.Minute)
	b.Fail("q")
	if b.RetryAfter("q") != 0 {
		t.Error("old failures were not forgiven")
	}
}

func TestBackoffIsBounded(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	b := NewBackoff(func() time.Time { return now })
	for i := 0; i < 6; i++ {
		b.Fail("blocked")
	}
	for i := 0; i < 3*maxBackoffKeys; i++ {
		b.Fail(fmt.Sprint("user", i))
	}
	if len(b.entries) > maxBackoffKeys {
		t.Errorf("table grew to %d entries", len(b.entries))
	}
	if b.RetryAfter("blocked") == 0 {
		t.Error("flooding the table unblocked a blocked key")
	}
}
