package storage

import (
	"strings"
	"testing"
)

func TestIDs(t *testing.T) {
	id := NewID()
	if !ValidID(id) || ValidID(id+"x") || ValidID("../../../etc/passwd0000") || ValidID("") || ValidID(strings.Repeat("/", 22)) || NewID() == id {
		t.Error("NewID/ValidID")
	}
}
