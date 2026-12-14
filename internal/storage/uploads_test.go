package storage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func sha(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func TestUploadOffsetsAndResume(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	u := f.uploads
	content := "0123456789abcdefghij" // 20 bytes

	up, err := u.Create(ctx, "user", 1, int64(len(content)))
	if err != nil || !ValidID(up.ID) {
		t.Fatal(err)
	}
	if n, err := u.Append(ctx, up, 0, strings.NewReader(content[:8])); err != nil || n != 8 {
		t.Fatalf("first chunk: %d, %v", n, err)
	}
	// Wrong offsets write nothing and report where the upload really is.
	for _, wrong := range []int64{0, 7, 9, 20, 1000} {
		var oe *OffsetError
		if n, err := u.Append(ctx, up, wrong, strings.NewReader("XXXX")); !errors.As(err, &oe) || oe.Current != 8 || n != 8 {
			t.Errorf("offset %d: n=%d err=%v", wrong, n, err)
		}
	}
	if _, err := u.Finish(ctx, up); !errors.Is(err, ErrIncomplete) {
		t.Errorf("finish of a partial upload = %v", err)
	}

	// A chunk cut short by a dropped connection keeps what arrived.
	broken := io.MultiReader(strings.NewReader(content[8:12]), errReader{})
	if n, err := u.Append(ctx, up, 8, broken); err == nil || n != 12 {
		t.Errorf("interrupted chunk: n=%d err=%v", n, err)
	}
	if got, _ := u.Get(ctx, up.ID, "user", 1); got.Received != 12 {
		t.Errorf("received after interruption = %d, want 12", got.Received)
	}

	// More bytes than announced: the whole chunk is refused.
	if n, err := u.Append(ctx, up, 12, strings.NewReader(content[12:]+"EXTRA")); !errors.Is(err, ErrTooLarge) || n != 12 {
		t.Errorf("oversized chunk: n=%d err=%v", n, err)
	}
	if n, err := u.Append(ctx, up, 12, strings.NewReader(content[12:])); err != nil || n != 20 {
		t.Fatalf("last chunk: %d, %v", n, err)
	}
	got, err := u.Finish(ctx, up)
	if err != nil || got != sha(content) {
		t.Errorf("sha = %s, %v; want %s", got, err, sha(content))
	}
	if _, err := f.vol.PlaceUpload(up.ID, "out.txt", time.Unix(1_600_000_000, 0)); err != nil {
		t.Fatal(err)
	}
	info, _ := f.vol.Stat("out.txt")
	if f.read(t, "out.txt") != content || !info.Mtime.Equal(time.Unix(1_600_000_000, 0)) {
		t.Errorf("placed file: %q, mtime %v", f.read(t, "out.txt"), info.Mtime)
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("connection reset") }

func TestUploadSurvivesRestart(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	content := strings.Repeat("restart!", 1000)
	up, _ := f.uploads.Create(ctx, "user", 1, int64(len(content)))
	f.uploads.Append(ctx, up, 0, strings.NewReader(content[:3000]))

	// A new process has no in-memory hash state.
	restarted := NewUploads(f.store, f.db, 1<<30)
	if n, err := restarted.Append(ctx, up, 3000, strings.NewReader(content[3000:])); err != nil || n != int64(len(content)) {
		t.Fatalf("resume after restart: %d, %v", n, err)
	}
	if got, err := restarted.Finish(ctx, up); err != nil || got != sha(content) {
		t.Errorf("sha after restart = %s, %v", got, err)
	}

	// A crash that left more bytes on disk than the database knows about:
	// the extra bytes are discarded, not trusted.
	up2, _ := f.uploads.Create(ctx, "user", 1, 10)
	f.uploads.Append(ctx, up2, 0, strings.NewReader("12345"))
	tmp := filepath.Join(f.dir, "tmp", up2.ID)
	file, _ := os.OpenFile(tmp, os.O_WRONLY|os.O_APPEND, 0)
	file.WriteString("GARBAGE")
	file.Close()
	if n, err := restarted.Append(ctx, up2, 5, strings.NewReader("67890")); err != nil || n != 10 {
		t.Fatalf("append after torn write: %d, %v", n, err)
	}
	if got, _ := restarted.Finish(ctx, up2); got != sha("1234567890") {
		t.Error("garbage bytes ended up in the upload")
	}
	// And the reverse: the database is ahead of the disk.
	up3, _ := f.uploads.Create(ctx, "user", 1, 10)
	f.uploads.Append(ctx, up3, 0, strings.NewReader("12345"))
	os.Truncate(filepath.Join(f.dir, "tmp", up3.ID), 2)
	var oe *OffsetError
	if _, err := restarted.Append(ctx, up3, 5, strings.NewReader("67890")); !errors.As(err, &oe) || oe.Current != 2 {
		t.Errorf("append past the bytes on disk = %v, want offset 2", err)
	}
}

func TestUploadOwnershipLimitsAndExpiry(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	u := NewUploads(f.store, f.db, 100)
	now := time.Now()
	u.SetClock(func() time.Time { return now })

	if _, err := u.Create(ctx, "user", 1, 101); !errors.Is(err, ErrTooLarge) {
		t.Errorf("oversized create = %v", err)
	}
	if _, err := u.Create(ctx, "user", 1, -1); !errors.Is(err, ErrTooLarge) {
		t.Errorf("negative size = %v", err)
	}
	up, _ := u.Create(ctx, "user", 1, 3)
	// Another user, or another kind of owner with the same number, sees nothing.
	for _, o := range []struct {
		kind string
		id   int64
	}{{"user", 2}, {"receive", 1}} {
		if _, err := u.Get(ctx, up.ID, o.kind, o.id); !errors.Is(err, ErrNoUpload) {
			t.Errorf("Get as %s/%d = %v", o.kind, o.id, err)
		}
		if _, err := u.Append(ctx, Upload{ID: up.ID, OwnerKind: o.kind, OwnerID: o.id}, 0, strings.NewReader("abc")); !errors.Is(err, ErrNoUpload) {
			t.Errorf("Append as %s/%d = %v", o.kind, o.id, err)
		}
	}
	for _, id := range []string{"", "nope", "../../nook.db", strings.Repeat("a", 22)} {
		if _, err := u.Get(ctx, id, "user", 1); !errors.Is(err, ErrNoUpload) {
			t.Errorf("Get(%q) = %v", id, err)
		}
	}

	// Empty files are legitimate.
	empty, _ := u.Create(ctx, "user", 1, 0)
	if got, err := u.Finish(ctx, empty); err != nil || got != sha("") {
		t.Errorf("empty upload: %s, %v", got, err)
	}

	// Expiry after 24 hours; the purge removes row and temporary file,
	// and orphaned temporary files, but not young ones.
	orphan := filepath.Join(f.dir, "tmp", NewID())
	os.WriteFile(orphan, []byte("orphan"), 0o600)
	now = now.Add(23 * time.Hour)
	if _, err := u.Get(ctx, up.ID, "user", 1); err != nil {
		t.Errorf("expired too early: %v", err)
	}
	if err := u.PurgeExpired(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(f.dir, "tmp", up.ID)); err != nil {
		t.Error("live upload purged")
	}
	now = now.Add(2 * time.Hour)
	if _, err := u.Get(ctx, up.ID, "user", 1); !errors.Is(err, ErrNoUpload) {
		t.Errorf("Get after 25h = %v", err)
	}
	if err := u.PurgeExpired(ctx); err != nil {
		t.Fatal(err)
	}
	left, _ := os.ReadDir(filepath.Join(f.dir, "tmp"))
	var rows int
	f.db.R.QueryRow("SELECT count(*) FROM uploads").Scan(&rows)
	if len(left) != 0 || rows != 0 {
		t.Errorf("after purge: %d temp files, %d rows", len(left), rows)
	}

	// Cancel.
	up4, _ := u.Create(ctx, "user", 1, 3)
	if err := u.Remove(ctx, up4.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := u.Append(ctx, up4, 0, bytes.NewReader([]byte("abc"))); !errors.Is(err, ErrNoUpload) {
		t.Errorf("append to a cancelled upload = %v", err)
	}
}
