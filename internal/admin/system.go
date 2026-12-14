package admin

import (
	"context"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"nook/internal/audit"
	"nook/internal/auth"
	"nook/internal/httpx"
)

// DiskWarnPercent is how full the data disk may get before every user sees
// a warning.
const DiskWarnPercent = 90

// System is what the system card shows and the one action it offers.
type System struct {
	Version string
	DataDir string
	// Rescan reconciles the index with the files on disk (all volumes).
	Rescan func(context.Context) error
}

// rescanState is the "Rescan storage" button's memory: one run at a time,
// and how the last one ended.
type rescanState struct {
	mu         sync.Mutex
	running    bool
	finishedAt int64
	lastError  string
}

// disk returns the size of the file system holding the data directory and
// what an unprivileged process can still write to it.
func (s *Service) disk() (total, free int64, err error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(s.sys.DataDir, &st); err != nil {
		return 0, 0, err
	}
	return int64(st.Blocks) * int64(st.Bsize), int64(st.Bavail) * int64(st.Bsize), nil
}

// DiskAlmostFull reports whether more than DiskWarnPercent of the disk is used.
func DiskAlmostFull(total, free int64) bool {
	return total > 0 && (total-free)*100 > total*DiskWarnPercent
}

// memory is nookd's resident set size; if /proc cannot be read, what the Go
// runtime has obtained from the system, which is close enough for a card.
func memory() int64 {
	if data, err := os.ReadFile("/proc/self/statm"); err == nil {
		if f := strings.Fields(string(data)); len(f) > 1 {
			if pages, err := strconv.ParseInt(f[1], 10, 64); err == nil {
				return pages * int64(os.Getpagesize())
			}
		}
	}
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return int64(m.Sys)
}

// HandleStatus is GET /api/status, for every signed-in user: only whether
// the disk is nearly full, so the app can warn before uploads start failing.
func (s *Service) HandleStatus(w http.ResponseWriter, r *http.Request) {
	total, free, err := s.disk()
	if err != nil {
		s.log.Warn("admin: could not read disk usage", "err", err)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"diskAlmostFull": err == nil && DiskAlmostFull(total, free)})
}

// HandleSystem is GET /api/admin/system.
func (s *Service) HandleSystem(w http.ResponseWriter, r *http.Request) {
	total, free, err := s.disk()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.rescan.mu.Lock()
	rescan := map[string]any{"running": s.rescan.running, "finishedAt": s.rescan.finishedAt, "error": s.rescan.lastError}
	s.rescan.mu.Unlock()
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"version":        s.sys.Version,
		"uptimeSeconds":  int64(s.now().Sub(s.started).Seconds()),
		"memoryBytes":    memory(),
		"diskTotal":      total,
		"diskFree":       free,
		"diskAlmostFull": DiskAlmostFull(total, free),
		"diskWarnAt":     DiskWarnPercent,
		"rescan":         rescan,
	})
}

// HandleRescan is POST /api/admin/rescan. A rescan of a large disk takes
// minutes, so it runs in the background; the system card shows how it went.
// Asking again while one is running changes nothing.
func (s *Service) HandleRescan(w http.ResponseWriter, r *http.Request) {
	s.rescan.mu.Lock()
	start := !s.rescan.running
	s.rescan.running = true
	s.rescan.mu.Unlock()
	if start {
		s.record(r, "rescan", nil)
		go func() {
			// Not the request's context: the scan outlives the request.
			err := s.sys.Rescan(context.Background())
			s.rescan.mu.Lock()
			s.rescan.running, s.rescan.finishedAt, s.rescan.lastError = false, s.now().Unix(), ""
			if err != nil {
				s.rescan.lastError = "The rescan stopped with an error; the server log has the details."
				s.log.Error("admin: rescan failed", "err", err)
			}
			s.rescan.mu.Unlock()
		}()
	}
	httpx.WriteJSON(w, http.StatusAccepted, map[string]any{"started": start})
}

type auditJSON struct {
	audit.Entry
	// Username is empty for entries without a user, and for accounts that
	// no longer exist (the entries outlive them).
	Username string `json:"username"`
}

// auditPage is how many entries one request returns.
const auditPage = 100

// listAudit answers both audit endpoints. userID 0 means everybody's.
func (s *Service) listAudit(w http.ResponseWriter, r *http.Request, userID int64) {
	ctx := r.Context()
	before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
	if before < 0 {
		before = 0
	}
	// One more than a page, to know whether there is a next one.
	entries, err := s.audit.List(ctx, userID, before, auditPage+1)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	more := len(entries) > auditPage
	if more {
		entries = entries[:auditPage]
	}
	users, err := auth.ListUsers(ctx, s.db)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	names := map[int64]string{}
	for _, u := range users {
		names[u.ID] = u.Username
	}
	out := make([]auditJSON, 0, len(entries))
	for _, e := range entries {
		a := auditJSON{Entry: e}
		if e.UserID != nil {
			a.Username = names[*e.UserID]
		}
		out = append(out, a)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"entries": out, "more": more})
}

// HandleMyAudit is GET /api/me/audit?before=: the caller's own entries,
// newest first. It lives here, not in package audit, because auth already
// imports audit.
func (s *Service) HandleMyAudit(w http.ResponseWriter, r *http.Request) {
	s.listAudit(w, r, auth.FromContext(r.Context()).User.ID)
}

// HandleAudit is GET /api/admin/audit?before=&user=: everybody's entries,
// or one user's.
func (s *Service) HandleAudit(w http.ResponseWriter, r *http.Request) {
	user, err := strconv.ParseInt(r.URL.Query().Get("user"), 10, 64)
	if err != nil || user < 0 {
		user = 0
	}
	s.listAudit(w, r, user)
}
