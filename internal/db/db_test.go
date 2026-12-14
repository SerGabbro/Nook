package db

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"
)

func TestOpenAppliesSchemaAndPragmas(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "nook.db")
	d, err := Open(ctx, path, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	var mode string
	var fk, version int
	if err := d.W.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil || mode != "wal" {
		t.Errorf("journal_mode = %q, %v", mode, err)
	}
	if err := d.W.QueryRow("PRAGMA foreign_keys").Scan(&fk); err != nil || fk != 1 {
		t.Errorf("writer foreign_keys = %d, %v", fk, err)
	}
	if err := d.R.QueryRow("PRAGMA foreign_keys").Scan(&fk); err != nil || fk != 1 {
		t.Errorf("reader foreign_keys = %d, %v", fk, err)
	}
	if err := d.W.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version < 1 {
		t.Errorf("user_version = %d, %v", version, err)
	}

	// Every table of the plan exists.
	for _, table := range []string{"users", "volumes", "space_members", "sessions", "entries", "trash", "uploads",
		"transfers", "transfer_files", "devices", "device_enrollments", "device_folders", "conflicts", "audit_log"} {
		var n int
		if err := d.R.QueryRow("SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?", table).Scan(&n); err != nil || n != 1 {
			t.Errorf("table %s missing (%v)", table, err)
		}
	}

	// The read pool cannot write.
	if _, err := d.R.Exec("INSERT INTO volumes(kind, name, created_at) VALUES ('user', 'x', 0)"); err == nil {
		t.Error("write through the read-only pool succeeded")
	}
	// Foreign keys are enforced.
	if _, err := d.W.Exec("INSERT INTO sessions VALUES ('h', 999, 0, 0, 0, '', '')"); err == nil {
		t.Error("foreign key violation accepted")
	}

	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("db file mode = %v, %v", fi.Mode().Perm(), err)
	}
}

func TestMigrateUpgradeBacksUpAndIsIdempotent(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "nook.db")
	v1 := fstest.MapFS{
		"migrations/001_init.sql": {Data: []byte("CREATE TABLE a(x INTEGER) STRICT; INSERT INTO a VALUES (1);")},
	}
	v2 := fstest.MapFS{
		"migrations/001_init.sql": v1["migrations/001_init.sql"],
		"migrations/002_more.sql": {Data: []byte("ALTER TABLE a ADD COLUMN y INTEGER; UPDATE a SET y = 2;")},
	}

	d, err := open(ctx, path, "1.0", v1)
	if err != nil {
		t.Fatal(err)
	}
	d.Close()
	if _, err := os.Stat(path + ".bak-1.0"); !os.IsNotExist(err) {
		t.Error("backup written for a brand-new database")
	}

	d, err = open(ctx, path, "2.0/x", v2)
	if err != nil {
		t.Fatal(err)
	}
	var y, version int
	if err := d.R.QueryRow("SELECT y FROM a").Scan(&y); err != nil || y != 2 {
		t.Errorf("y = %d, %v", y, err)
	}
	d.W.QueryRow("PRAGMA user_version").Scan(&version)
	if version != 2 {
		t.Errorf("user_version = %d", version)
	}
	d.Close()

	// The backup holds the pre-migration state.
	bak, err := open(ctx, path+".bak-2.0_x", "x", v1)
	if err != nil {
		t.Fatalf("backup not usable: %v", err)
	}
	if _, err := bak.R.Exec("SELECT y FROM a"); err == nil {
		t.Error("backup already has the migrated column")
	}
	bak.Close()

	// Re-opening applies nothing; an older binary refuses a newer database.
	d, err = open(ctx, path, "2.0", v2)
	if err != nil {
		t.Fatal(err)
	}
	d.Close()
	if _, err := open(ctx, path, "1.0", v1); err == nil {
		t.Error("older binary opened a newer database")
	}
}

func TestFailedMigrationRollsBack(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "nook.db")
	bad := fstest.MapFS{
		"migrations/001_init.sql": {Data: []byte("CREATE TABLE a(x INTEGER) STRICT; CREATE TABLE a(x INTEGER);")},
	}
	if _, err := open(ctx, path, "1", bad); err == nil {
		t.Fatal("bad migration accepted")
	}
	good := fstest.MapFS{
		"migrations/001_init.sql": {Data: []byte("CREATE TABLE a(x INTEGER) STRICT;")},
	}
	d, err := open(ctx, path, "1", good)
	if err != nil {
		t.Fatalf("half-applied migration left behind: %v", err)
	}
	d.Close()
}
