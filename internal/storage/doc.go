// Package storage is the only code that touches user files on disk. It
// validates names (rules shared with the sync daemon), confines every
// operation to one volume through os.Root, and implements the resumable
// upload sessions whose finished files are moved into place atomically.
package storage
