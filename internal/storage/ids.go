package storage

import (
	"crypto/rand"
	"encoding/base64"
)

// NewID returns a random identifier (16 bytes, base64url, 22 characters)
// for anything that appears in a URL or names a file on disk.
func NewID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// ValidID reports whether s has the shape of a NewID value. IDs name files
// under tmp/ and trash/, so anything else must never reach the disk.
func ValidID(s string) bool {
	if len(s) != 22 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}
