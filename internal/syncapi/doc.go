// Package syncapi is the server side of folder sync: enrolling devices,
// the pages that configure them (Sync page API, session cookie), and the
// protocol the nook-sync daemon speaks (/api/sync/v1/, device token only).
// The server is the source of truth; the daemon is told what to sync and
// every change it makes is checked against what the server has now.
package syncapi
