// Package db opens the SQLite database, applies the pragmas Nook relies on
// and runs the embedded schema migrations. It exposes one writer connection
// and a small read-only pool; all queries elsewhere are plain SQL.
package db
