// Package volumes answers one question: may this user use this volume, and
// for what? Resolve is the only way handlers obtain a volume's file system,
// so the permission check cannot be forgotten.
package volumes
