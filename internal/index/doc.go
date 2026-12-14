// Package index maintains the entries table: one row per file or directory
// of every volume, with a per-volume sequence number that grows with each
// change. Listings, search, quotas and the sync protocol all read it; the
// disk stays the source of truth for file contents.
package index
