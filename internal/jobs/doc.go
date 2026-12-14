// Package jobs is a tiny ticker-based scheduler for background maintenance
// (purging sessions, trash, expired transfers, …). No cron syntax, no
// persistence: every job simply runs at start-up and then at a fixed interval.
package jobs
