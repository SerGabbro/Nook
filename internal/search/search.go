package search

import (
	"log/slog"
	"net/http"
	"strings"

	"nook/internal/db"
	"nook/internal/httpx"
	"nook/internal/names"
	"nook/internal/volumes"
)

// MaxResults is how many matches one search returns.
const MaxResults = 200

// Service holds what the search handler needs.
type Service struct {
	db      *db.DB
	log     *slog.Logger
	volumes *volumes.Resolver
}

// New returns the search service.
func New(database *db.DB, log *slog.Logger, resolver *volumes.Resolver) *Service {
	return &Service{db: database, log: log, volumes: resolver}
}

type resultJSON struct {
	Vol     string `json:"vol"`     // "me" or the space ID
	VolName string `json:"volName"` // for display
	Path    string `json:"path"`
	Name    string `json:"name"`
	IsDir   bool   `json:"isDir"`
	Size    int64  `json:"size"`
	Mtime   int64  `json:"mtime"`
}

// HandleSearch is GET /api/search?q=: names containing q, ignoring letter
// case, in the user's own volume and the spaces they belong to.
func (s *Service) HandleSearch(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	q := names.Fold(strings.TrimSpace(r.URL.Query().Get("q")))
	if q == "" || len(q) > 200 {
		httpx.Error(w, http.StatusBadRequest, "bad_request", "Type something to search for.")
		return
	}
	// The volume list is the permission check: only volumes the user can
	// open are ever queried.
	vols, err := s.volumes.List(ctx)
	if err != nil {
		s.log.Error("search: internal error", "err", err)
		httpx.Error(w, http.StatusInternalServerError, "internal", "Internal server error.")
		return
	}
	results := []resultJSON{}
	truncated := false
volumes:
	for _, v := range vols {
		// instr on the folded path narrows the rows in SQL (no LIKE: names
		// may contain % and _); the name itself is checked below.
		rows, err := s.db.R.QueryContext(ctx, `
			SELECT path, path_fold, is_dir, size, mtime FROM entries
			WHERE volume_id = ? AND deleted = 0 AND instr(path_fold, ?) > 0
			ORDER BY path_fold`, v.ID, q)
		if err != nil {
			s.log.Error("search: internal error", "err", err)
			httpx.Error(w, http.StatusInternalServerError, "internal", "Internal server error.")
			return
		}
		for rows.Next() {
			var res resultJSON
			var fold string
			if err := rows.Scan(&res.Path, &fold, &res.IsDir, &res.Size, &res.Mtime); err != nil {
				rows.Close()
				httpx.Error(w, http.StatusInternalServerError, "internal", "Internal server error.")
				return
			}
			// Search is by name: a match in a parent folder's name does not count.
			if _, nameFold := names.Split(fold); !strings.Contains(nameFold, q) {
				continue
			}
			if len(results) == MaxResults {
				truncated = true
				rows.Close()
				break volumes
			}
			_, res.Name = names.Split(res.Path)
			res.Vol, res.VolName = v.Param, v.Name
			results = append(results, res)
		}
		rows.Close()
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"results": results, "truncated": truncated})
}
