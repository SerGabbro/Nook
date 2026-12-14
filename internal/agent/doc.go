// Package agent is the inside of nook-sync, the daemon that keeps folders
// on a computer the same as folders on the Nook server.
//
// The server decides what is synced; the daemon has no settings of its own.
// For each synced folder it compares three things: the files on disk now
// (local), the files on the server as of the last answer it got (remote),
// and what both sides had the last time they agreed (base). What changed on
// one side only is copied to the other; what changed on both is kept twice.
// Nothing is ever overwritten or deleted on the strength of a guess: every
// write to the server names the version it replaces, and every write to the
// disk re-checks the file just before.
//
// Everything the daemon touches lives under one directory, the device root,
// opened as an os.Root. Whatever the server sends, it cannot make the daemon
// read or write outside it.
package agent
