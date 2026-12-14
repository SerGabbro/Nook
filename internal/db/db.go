package db

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"

	_ "modernc.org/sqlite" // registers the "sqlite" driver
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

// DB holds the two handles onto the same SQLite file.
//
// SQLite allows a single writer at a time. Funnelling every write through
// one connection (W) makes that explicit and avoids SQLITE_BUSY between our
// own goroutines; readers use R and never block the writer thanks to WAL.
type DB struct {
	W *sql.DB // single connection, read/write
	R *sql.DB // small pool, read-only
}

// Open opens (creating if needed) the database at path and migrates it to
// the latest schema. appVersion only names the pre-migration backup file.
func Open(ctx context.Context, path, appVersion string) (*DB, error) {
	return open(ctx, path, appVersion, migrationFiles)
}

func open(ctx context.Context, path, appVersion string, migrations fs.FS) (*DB, error) {
	// Create the file ourselves so it gets 0600 regardless of the umask.
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("db: %w", err)
	}
	f.Close()

	w, err := sql.Open("sqlite", dsn(path, "_txlock=immediate"))
	if err != nil {
		return nil, fmt.Errorf("db: %w", err)
	}
	w.SetMaxOpenConns(1)
	if err := w.PingContext(ctx); err != nil {
		w.Close()
		return nil, fmt.Errorf("db: %w", err)
	}
	if err := migrate(ctx, w, path, appVersion, migrations); err != nil {
		w.Close()
		return nil, err
	}

	r, err := sql.Open("sqlite", dsn(path, "_pragma=query_only(1)"))
	if err != nil {
		w.Close()
		return nil, fmt.Errorf("db: %w", err)
	}
	r.SetMaxOpenConns(4)
	if err := r.PingContext(ctx); err != nil {
		w.Close()
		r.Close()
		return nil, fmt.Errorf("db: %w", err)
	}
	return &DB{W: w, R: r}, nil
}

// BackupTo writes a consistent copy of the database to path, which must not
// exist yet. It is safe while the server is running (also from another
// process): readers and the writer carry on, and the copy is the database as
// of one moment, which copying nook.db and its -wal file by hand is not.
func (d *DB) BackupTo(ctx context.Context, path string) error {
	if _, err := os.Lstat(path); err == nil {
		return fmt.Errorf("db: %s already exists", path)
	}
	if _, err := d.W.ExecContext(ctx, "VACUUM INTO ?", path); err != nil {
		return fmt.Errorf("db: backup: %w", err)
	}
	// It holds password and token hashes: readable by the owner only.
	if err := os.Chmod(path, 0o600); err != nil {
		return err
	}
	// The copy is a fork of this database's history: give it its own epoch,
	// so that sync daemons notice if the server is ever started from it.
	c, err := sql.Open("sqlite", "file:"+(&url.URL{Path: path}).EscapedPath()+"?_pragma=busy_timeout(5000)")
	if err != nil {
		return fmt.Errorf("db: backup: %w", err)
	}
	defer c.Close()
	// (A copy made before a migration may be of a schema that has no meta
	// table yet; then there is nothing to mark.)
	var hasMeta int
	if err := c.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'meta'").Scan(&hasMeta); err != nil {
		return fmt.Errorf("db: backup: %w", err)
	}
	if hasMeta == 0 {
		return nil
	}
	if _, err := c.ExecContext(ctx, "UPDATE meta SET value = lower(hex(randomblob(16))) WHERE key = 'epoch'"); err != nil {
		return fmt.Errorf("db: backup: %w", err)
	}
	return nil
}

// Epoch names this database's history; see the meta table.
func (d *DB) Epoch(ctx context.Context) (string, error) {
	var epoch string
	err := d.R.QueryRowContext(ctx, "SELECT value FROM meta WHERE key = 'epoch'").Scan(&epoch)
	return epoch, err
}

// InTx runs fn in a transaction on the write connection: committed if fn
// returns nil, rolled back otherwise.
func (d *DB) InTx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	tx, err := d.W.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// Close closes both handles.
func (d *DB) Close() error {
	rerr := d.R.Close()
	if err := d.W.Close(); err != nil {
		return err
	}
	return rerr
}

func dsn(path, extra string) string {
	return "file:" + (&url.URL{Path: path}).EscapedPath() +
		"?_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)&" + extra
}

// migrate applies every embedded NNN_name.sql whose number is greater than
// PRAGMA user_version, each in its own transaction. Before touching an
// existing database it writes a consistent copy next to it, so a bad upgrade
// can be undone by restoring nook.db.bak-<version>.
func migrate(ctx context.Context, w *sql.DB, path, appVersion string, migrations fs.FS) error {
	names, err := fs.Glob(migrations, "migrations/*.sql")
	if err != nil {
		return fmt.Errorf("db: %w", err)
	}
	sort.Strings(names)

	var current int
	if err := w.QueryRowContext(ctx, "PRAGMA user_version").Scan(&current); err != nil {
		return fmt.Errorf("db: read schema version: %w", err)
	}

	type migration struct {
		n    int
		name string
	}
	var pending []migration
	latest := 0
	for _, name := range names {
		base := name[strings.LastIndex(name, "/")+1:]
		num, _, _ := strings.Cut(base, "_")
		n, err := strconv.Atoi(num)
		if err != nil || n <= latest {
			return fmt.Errorf("db: bad migration file name %q", base)
		}
		latest = n
		if n > current {
			pending = append(pending, migration{n, name})
		}
	}
	if current > latest {
		return fmt.Errorf("db: database schema version %d is newer than this binary (%d); refusing to start", current, latest)
	}
	if len(pending) == 0 {
		return nil
	}

	if current > 0 {
		backup := fmt.Sprintf("%s.bak-%s", path, safeName(appVersion))
		if err := os.Remove(backup); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("db: backup before migration: %w", err)
		}
		if err := (&DB{W: w}).BackupTo(ctx, backup); err != nil {
			return fmt.Errorf("db: backup before migration: %w", err)
		}
	}

	for _, m := range pending {
		script, err := fs.ReadFile(migrations, m.name)
		if err != nil {
			return fmt.Errorf("db: %w", err)
		}
		tx, err := w.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("db: %w", err)
		}
		if _, err := tx.ExecContext(ctx, string(script)); err != nil {
			tx.Rollback()
			return fmt.Errorf("db: migration %s: %w", m.name, err)
		}
		// user_version is part of the database header and is transactional,
		// so schema and version always change together.
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", m.n)); err != nil {
			tx.Rollback()
			return fmt.Errorf("db: migration %s: %w", m.name, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("db: migration %s: %w", m.name, err)
		}
	}
	return nil
}

// safeName keeps a version string usable as a file name suffix.
func safeName(s string) string {
	if s == "" {
		return "unknown"
	}
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '-', r == '_', r == '+':
			return r
		}
		return '_'
	}, s)
}
