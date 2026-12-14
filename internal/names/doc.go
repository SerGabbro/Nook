// Package names holds the rules for file names and volume-relative paths.
// The server and the sync daemon share them, so a name accepted on one side
// is accepted on the other. The package depends on nothing else in Nook:
// the daemon must not link the server's storage or database code.
package names
