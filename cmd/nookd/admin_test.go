package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"nook/internal/auth"
	"nook/internal/db"
)

func TestAdminCLI(t *testing.T) {
	auth.HashParams = auth.Params{MemoryKiB: 64, Time: 1, Threads: 1}
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "data")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	env := func(k string) string {
		if k == "NOOK_DATA_DIR" {
			return dir
		}
		return ""
	}
	run := func(stdin string, args ...string) (string, error) {
		var out, errw bytes.Buffer
		err := admin(ctx, args, strings.NewReader(stdin), &out, &errw, env)
		return out.String(), err
	}

	if out, err := run("", "list"); err != nil || !strings.Contains(out, "No accounts yet") {
		t.Fatalf("empty list: %q %v", out, err)
	}

	// Policy is enforced; nothing is created on failure.
	for _, bad := range []string{"short\n", "password1234\n", "alice-is-my-name\n", ""} {
		if _, err := run(bad, "create", "--username", "alice", "--admin"); err == nil {
			t.Errorf("password %q accepted", bad)
		}
	}
	if _, err := run("a-fine-long-passphrase\n", "create", "--username", "Bad Name"); err == nil {
		t.Error("invalid username accepted")
	}
	if _, err := run("x\n", "create"); err == nil {
		t.Error("create without --username accepted")
	}

	out, err := run("a-fine-long-passphrase\n", "create", "--username", "Alice", "--admin")
	if err != nil || !strings.Contains(out, `administrator "alice"`) {
		t.Fatalf("create: %q %v", out, err)
	}
	if _, err := run("another-long-passphrase\n", "create", "--username", "ALICE"); err == nil {
		t.Error("duplicate username (different case) accepted")
	}
	if _, err := run("another-long-passphrase\n", "create", "--username", "bob"); err != nil {
		t.Fatal(err)
	}

	out, err = run("", "list")
	if err != nil || !regexp.MustCompile(`alice\s+admin\s+active`).MatchString(out) || !regexp.MustCompile(`bob\s+user\s+active`).MatchString(out) {
		t.Fatalf("list: %q %v", out, err)
	}

	// The CLI-created admin has a real (non-temporary) password that verifies.
	database, err := db.Open(ctx, filepath.Join(dir, "nook.db"), "test")
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	var hash string
	var mustChange bool
	database.R.QueryRow("SELECT password_hash, must_change_password FROM users WHERE username = 'alice'").Scan(&hash, &mustChange)
	if ok, _ := auth.VerifyPassword("a-fine-long-passphrase", hash); !ok || mustChange {
		t.Errorf("stored password does not verify (ok=%v mustChange=%v)", ok, mustChange)
	}
	if strings.Contains(hash, "a-fine-long-passphrase") || !strings.HasPrefix(hash, "$argon2id$") {
		t.Errorf("password not stored as an argon2id hash: %q", hash)
	}

	// Reset: temporary password printed once, must change, notice set, sessions gone.
	database.W.Exec("INSERT INTO sessions VALUES ('h', (SELECT id FROM users WHERE username='bob'), 0, 0, 9999999999, '', '')")
	out, err = run("", "reset-password", "bob")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`\n\s+([a-z0-9]{4}(?:-[a-z0-9]{4}){3})\n`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("no temporary password in output: %q", out)
	}
	var notice string
	var sessions int
	database.R.QueryRow("SELECT password_hash, must_change_password, admin_reset_notice FROM users WHERE username = 'bob'").Scan(&hash, &mustChange, &notice)
	database.R.QueryRow("SELECT count(*) FROM sessions").Scan(&sessions)
	if ok, _ := auth.VerifyPassword(m[1], hash); !ok || !mustChange || notice == "" || sessions != 0 {
		t.Errorf("after reset: verifies=%v mustChange=%v notice=%q sessions=%d", ok, mustChange, notice, sessions)
	}
	if out, _ := run("", "list"); !regexp.MustCompile(`bob\s+user\s+temporary password`).MatchString(out) {
		t.Errorf("list after reset: %q", out)
	}
	if _, err := run("", "reset-password", "nobody"); err == nil {
		t.Error("reset of unknown user succeeded")
	}

	var audits int
	database.R.QueryRow("SELECT count(*) FROM audit_log WHERE action IN ('user_create', 'password_reset')").Scan(&audits)
	if audits != 3 {
		t.Errorf("audit entries = %d, want 3", audits)
	}
	if _, err := run("", "frobnicate"); err == nil {
		t.Error("unknown subcommand accepted")
	}
}

// The backup is a whole database of its own, taken while another handle has
// the original open, and it never overwrites a file.
func TestAdminBackup(t *testing.T) {
	auth.HashParams = auth.Params{MemoryKiB: 64, Time: 1, Threads: 1}
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "data")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	env := func(k string) string {
		if k == "NOOK_DATA_DIR" {
			return dir
		}
		return ""
	}
	run := func(stdin string, args ...string) error {
		var out, errw bytes.Buffer
		return admin(ctx, args, strings.NewReader(stdin), &out, &errw, env)
	}
	if err := run("a-fine-long-passphrase\n", "create", "--username", "alice", "--admin"); err != nil {
		t.Fatal(err)
	}
	// The server, still running.
	live, err := db.Open(ctx, filepath.Join(dir, "nook.db"), "test")
	if err != nil {
		t.Fatal(err)
	}
	defer live.Close()

	copyPath := filepath.Join(t.TempDir(), "copy.db")
	if err := run("", "backup", copyPath); err != nil {
		t.Fatalf("backup: %v", err)
	}
	if fi, err := os.Stat(copyPath); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("backup file: %v %v", fi, err)
	}
	if err := run("", "backup", copyPath); err == nil {
		t.Error("a second backup overwrote the first")
	}
	if err := run("", "backup"); err == nil {
		t.Error("backup without a file name accepted")
	}
	// Changes after the backup are not in it; what was there is.
	if _, err := auth.CreateUser(ctx, live, "later", "another-fine-passphrase", false, false); err != nil {
		t.Fatal(err)
	}
	restored, err := db.Open(ctx, copyPath, "test")
	if err != nil {
		t.Fatalf("the backup does not open: %v", err)
	}
	defer restored.Close()
	users, err := auth.ListUsers(ctx, restored)
	if err != nil || len(users) != 1 || users[0].Username != "alice" || !users[0].IsAdmin {
		t.Errorf("users in the backup = %+v, %v", users, err)
	}
	// The copy is marked as a different history, and leaves no -wal behind.
	was, _ := live.Epoch(ctx)
	now, err := restored.Epoch(ctx)
	if err != nil || len(now) != 32 || now == was {
		t.Errorf("epoch of the backup = %q (live %q), %v", now, was, err)
	}
}
