package audit

import (
	"context"
	"log/slog"
	"path/filepath"
	"testing"

	"nook/internal/db"
)

func TestRecordAndList(t *testing.T) {
	ctx := context.Background()
	d, err := db.Open(ctx, filepath.Join(t.TempDir(), "nook.db"), "test")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	l := New(d, slog.New(slog.DiscardHandler))

	l.Record(ctx, 1, "100.64.0.1", "login", nil)
	l.Record(ctx, 2, "100.64.0.2", "login", nil)
	l.Record(ctx, 0, "100.64.0.3", "login_failed", map[string]any{"username": "ghost"})
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	l.Record(cancelled, 1, "100.64.0.1", "logout", nil) // still written after the client went away

	all, err := l.List(ctx, 0, 0, 0)
	if err != nil || len(all) != 4 {
		t.Fatalf("all = %d entries, %v", len(all), err)
	}
	if all[0].Action != "logout" || all[1].Action != "login_failed" || all[1].UserID != nil || string(all[1].Detail) != `{"username":"ghost"}` {
		t.Errorf("unexpected order or content: %+v", all[:2])
	}
	mine, _ := l.List(ctx, 1, 0, 0)
	if len(mine) != 2 || *mine[0].UserID != 1 || *mine[1].UserID != 1 {
		t.Errorf("user 1 sees %+v", mine)
	}
	page, _ := l.List(ctx, 0, all[1].ID, 1)
	if len(page) != 1 || page[0].ID != all[2].ID {
		t.Errorf("paging: %+v", page)
	}

	// Append-only is a property of the code (no UPDATE/DELETE anywhere);
	// at least make sure ids only grow.
	if all[0].ID <= all[3].ID {
		t.Error("ids not increasing")
	}
}
