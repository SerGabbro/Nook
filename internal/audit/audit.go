package audit

import (
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
	"time"

	"nook/internal/db"
)

// Entry is one row of the log.
type Entry struct {
	ID     int64           `json:"id"`
	Time   int64           `json:"time"` // unix seconds
	UserID *int64          `json:"userId"`
	IP     string          `json:"ip"`
	Action string          `json:"action"`
	Detail json.RawMessage `json:"detail"`
}

// Log is the audit log on top of the database.
type Log struct {
	db  *db.DB
	log *slog.Logger
	now func() time.Time
}

// New returns the audit log.
func New(database *db.DB, log *slog.Logger) *Log {
	return &Log{db: database, log: log, now: time.Now}
}

// Record appends an entry. userID 0 means "no known user" (e.g. a failed
// login for an unknown name). detail must never contain secrets.
//
// A failure to write is logged but does not fail the caller: the action has
// already happened, and refusing to report its result would not undo it.
func (l *Log) Record(ctx context.Context, userID int64, ip, action string, detail map[string]any) {
	if detail == nil {
		detail = map[string]any{}
	}
	js, err := json.Marshal(detail)
	if err != nil {
		js = []byte("{}")
	}
	var uid any
	if userID != 0 {
		uid = userID
	}
	// The request may already be cancelled (client went away); still record it.
	ctx = context.WithoutCancel(ctx)
	if _, err := l.db.W.ExecContext(ctx,
		"INSERT INTO audit_log(ts, user_id, ip, action, detail) VALUES (?, ?, ?, ?, ?)",
		l.now().Unix(), uid, ip, action, string(js)); err != nil {
		l.log.Error("audit: write failed", "action", action, "err", err)
	}
}

// List returns entries newest first. userID 0 lists everyone's (admin view);
// beforeID > 0 pages backwards from that entry.
func (l *Log) List(ctx context.Context, userID, beforeID int64, limit int) ([]Entry, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	q := "SELECT id, ts, user_id, ip, action, detail FROM audit_log WHERE (?1 = 0 OR user_id = ?1) AND (?2 = 0 OR id < ?2) ORDER BY id DESC LIMIT ?3"
	rows, err := l.db.R.QueryContext(ctx, q, userID, beforeID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Entry{}
	for rows.Next() {
		var e Entry
		var uid sql.NullInt64
		var detail string
		if err := rows.Scan(&e.ID, &e.Time, &uid, &e.IP, &e.Action, &detail); err != nil {
			return nil, err
		}
		if uid.Valid {
			e.UserID = &uid.Int64
		}
		e.Detail = json.RawMessage(detail)
		out = append(out, e)
	}
	return out, rows.Err()
}
