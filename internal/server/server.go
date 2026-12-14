package server

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"time"

	"nook/internal/admin"
	"nook/internal/audit"
	"nook/internal/auth"
	"nook/internal/config"
	"nook/internal/db"
	"nook/internal/files"
	"nook/internal/httpx"
	"nook/internal/index"
	"nook/internal/jobs"
	"nook/internal/search"
	"nook/internal/storage"
	"nook/internal/syncapi"
	"nook/internal/transfers"
	"nook/internal/trash"
	"nook/internal/volumes"
	"nook/internal/webui"
)

// App is the running server: configuration, database and handlers.
type App struct {
	cfg     *config.Config
	db      *db.DB
	log     *slog.Logger
	version string
	audit   *audit.Log
	auth    *auth.Service
	store   *storage.Store
	uploads *storage.Uploads
	files   *files.Service
	trash   *trash.Service
	search  *search.Service
	admin   *admin.Service
	xfers   *transfers.Service
	sync    *syncapi.Service
}

// New builds an App: it opens the data directory but does not listen yet.
func New(cfg *config.Config, database *db.DB, log *slog.Logger, version string) (*App, error) {
	store, err := storage.Open(cfg.DataDir)
	if err != nil {
		return nil, err
	}
	auditLog := audit.New(database, log)
	uploads := storage.NewUploads(store, database, cfg.MaxUploadBytes)
	resolver := volumes.NewResolver(database, store)
	fileSvc := files.New(database, log, store, uploads, resolver)
	xfers, err := transfers.New(cfg, database, log, store, uploads, fileSvc, resolver, auditLog)
	if err != nil {
		store.Close()
		return nil, err
	}
	syncSvc := syncapi.New(cfg, database, log, store, uploads, fileSvc, resolver, auditLog)
	a := &App{
		cfg: cfg, db: database, log: log, version: version,
		audit:   auditLog,
		auth:    auth.New(database, log, auditLog, httpx.Proxies{Trusted: cfg.TrustedProxies}),
		store:   store,
		uploads: uploads,
		files:   fileSvc,
		xfers:   xfers,
		sync:    syncSvc,
		trash:   trash.New(database, log, store, resolver, cfg.TrashDays),
		search:  search.New(database, log, resolver),
	}
	a.admin = admin.New(database, log, store, uploads, auditLog, syncSvc.WakeConfig,
		admin.System{Version: version, DataDir: cfg.DataDir, Rescan: a.Rescan})
	return a, nil
}

// Rescan reconciles the index of every volume with the files on disk. It
// runs at start-up, every 6 hours, and on demand from the admin page.
func (a *App) Rescan(ctx context.Context) error {
	return index.ReconcileAll(ctx, a.db, a.store, a.log)
}

// Close releases the data directory handles.
func (a *App) Close() error { return a.store.Close() }

// Route is one entry of a mux: a net/http pattern and its handler.
type Route struct {
	Pattern string
	Handler http.Handler
}

// publicRoutes are the only routes the public listener serves: the transfer
// pages and /api/public/*. They are also mounted on the private mux so
// tailnet users can open links.
//
// Adding a route here exposes it to the internet once Funnel is enabled.
// None of them looks at the session cookie: the token in the URL (plus the
// link's own password cookie) is the whole authorization.
func (a *App) publicRoutes() []Route {
	page := webui.PublicIndex()
	x := a.xfers
	fn := func(h http.HandlerFunc) http.Handler { return h }
	return []Route{
		{"GET /t/{token}", page},
		{"GET /r/{token}", page},
		{"GET /api/public/t/{token}", fn(x.HandleSendInfo)},
		{"POST /api/public/t/{token}/unlock", x.HandleUnlock("send")},
		{"GET /api/public/t/{token}/files/{fileId}", fn(x.HandleSendFile)},
		{"GET /api/public/t/{token}/zip", fn(x.HandleSendZip)},
		{"GET /api/public/r/{token}", fn(x.HandleReceiveInfo)},
		{"POST /api/public/r/{token}/unlock", x.HandleUnlock("receive")},
		{"POST /api/public/r/{token}/uploads", fn(x.HandleReceiveCreateUpload)},
		{"PUT /api/public/r/{token}/uploads/{id}", fn(x.HandleReceiveChunk)},
		{"HEAD /api/public/r/{token}/uploads/{id}", fn(x.HandleReceiveUploadStatus)},
		{"DELETE /api/public/r/{token}/uploads/{id}", fn(x.HandleReceiveCancelUpload)},
		{"POST /api/public/r/{token}/files", fn(x.HandleReceiveFinish)},
		{"POST /api/public/r/{token}/note", fn(x.HandleReceiveNote)},
		{"GET " + webui.PublicAssetsPrefix, webui.PublicAssets()},
		{"GET /theme.js", webui.ThemeScript()},
	}
}

// privateRoutes are served on the private listener only.
func (a *App) privateRoutes() []Route {
	spa := webui.AppIndex()
	// Route groups. open: no login. session: signed-in user. pending: signed
	// in, even with a temporary password. admin: signed-in administrator.
	open := func(h http.HandlerFunc) http.Handler { return h }
	session := func(h http.HandlerFunc) http.Handler { return a.auth.RequireSession(h) }
	pending := func(h http.HandlerFunc) http.Handler { return a.auth.RequireSessionPending(h) }
	adm := func(h http.HandlerFunc) http.Handler { return a.auth.RequireAdmin(h) }
	// device: the nook-sync daemon, by its bearer token. Cookies are ignored.
	device := a.sync.RequireDevice

	return []Route{
		{"GET /healthz", open(a.handleHealthz)},

		{"POST /api/auth/login", open(a.auth.HandleLogin)},
		{"POST /api/auth/logout", pending(a.auth.HandleLogout)},
		{"GET /api/me", pending(a.auth.HandleMe)},
		{"POST /api/me/password", pending(a.auth.HandleChangePassword)},
		{"PUT /api/me/theme", session(a.auth.HandleSetTheme)},
		{"GET /api/me/sessions", session(a.auth.HandleListSessions)},
		{"DELETE /api/me/sessions/{id}", session(a.auth.HandleRevokeSession)},
		{"POST /api/me/sessions/revoke-others", session(a.auth.HandleRevokeOtherSessions)},

		{"GET /api/me/audit", session(a.admin.HandleMyAudit)},
		{"GET /api/status", session(a.admin.HandleStatus)},

		{"GET /api/volumes", session(a.files.HandleVolumes)},
		{"GET /api/me/usage", session(a.files.HandleUsage)},
		{"GET /api/files", session(a.files.HandleList)},
		{"POST /api/files/mkdir", session(a.files.HandleMkdir)},
		{"POST /api/files/commit", session(a.files.HandleCommit)},
		{"POST /api/files/move", session(a.files.HandleMove)},
		{"POST /api/files/delete", session(a.files.HandleDelete)},
		{"GET /api/files/download", session(a.files.HandleDownload)},
		{"GET /api/files/zip", session(a.files.HandleZip)},
		{"POST /api/uploads", session(a.files.HandleCreateUpload)},
		{"PUT /api/uploads/{id}", session(a.files.HandleUploadChunk)},
		{"HEAD /api/uploads/{id}", session(a.files.HandleUploadStatus)},
		{"DELETE /api/uploads/{id}", session(a.files.HandleCancelUpload)},

		{"GET /api/trash", session(a.trash.HandleList)},
		{"POST /api/trash/restore", session(a.trash.HandleRestore)},
		{"POST /api/trash/delete", session(a.trash.HandleDelete)},
		{"POST /api/trash/empty", session(a.trash.HandleEmpty)},
		{"GET /api/search", session(a.search.HandleSearch)},

		{"GET /api/transfers", session(a.xfers.HandleList)},
		{"GET /api/transfers/{id}", session(a.xfers.HandleGet)},
		{"POST /api/transfers/send", session(a.xfers.HandleCreateSend)},
		{"POST /api/transfers/receive", session(a.xfers.HandleCreateReceive)},
		{"POST /api/transfers/{id}/revoke", session(a.xfers.HandleRevoke)},
		{"POST /api/transfers/{id}/extend", session(a.xfers.HandleExtend)},
		{"DELETE /api/transfers/{id}", session(a.xfers.HandleDelete)},
		{"GET /api/transfers/{id}/files/{fileId}", session(a.xfers.HandleOwnerFile)},
		{"DELETE /api/transfers/{id}/files/{fileId}", session(a.xfers.HandleDeleteFile)},
		{"GET /api/transfers/{id}/zip", session(a.xfers.HandleOwnerZip)},
		{"POST /api/transfers/{id}/save", session(a.xfers.HandleSaveToCloud)},

		// Sync, as configured from the browser.
		{"GET /api/sync/enrollments/{code}", session(a.sync.HandleEnrollmentInfo)},
		{"POST /api/sync/enrollments/{code}/approve", session(a.sync.HandleEnrollmentApprove)},
		{"DELETE /api/sync/enrollments/{code}", session(a.sync.HandleEnrollmentCancel)},
		{"GET /api/sync/devices", session(a.sync.HandleDevices)},
		{"PUT /api/sync/devices/{id}", session(a.sync.HandleRenameDevice)},
		{"DELETE /api/sync/devices/{id}", session(a.sync.HandleRevokeDevice)},
		{"POST /api/sync/devices/{id}/folders", session(a.sync.HandleAddFolder)},
		{"POST /api/sync/folders/{id}/pause", session(a.sync.HandlePauseFolder)},
		{"POST /api/sync/folders/{id}/resume", session(a.sync.HandleResumeFolder)},
		{"DELETE /api/sync/folders/{id}", session(a.sync.HandleRemoveFolder)},
		{"GET /api/sync/conflicts", session(a.sync.HandleConflicts)},
		{"POST /api/sync/conflicts/{id}/resolve", session(a.sync.HandleResolveConflict)},

		// Sync, as spoken by the daemon. Enrollment is open (rate limited):
		// a device has no token until someone approves it in a browser.
		{"POST /api/sync/v1/enroll", open(a.sync.HandleEnroll)},
		{"POST /api/sync/v1/enroll/{enrollId}/poll", open(a.sync.HandleEnrollPoll)},
		{"GET /api/sync/v1/config", device(a.sync.HandleConfig)},
		{"POST /api/sync/v1/status", device(a.sync.HandleStatus)},
		{"GET /api/sync/v1/folders/{id}/changes", device(a.sync.HandleChanges)},
		{"GET /api/sync/v1/folders/{id}/wait", device(a.sync.HandleWait)},
		{"GET /api/sync/v1/folders/{id}/file", device(a.sync.HandleFile)},
		{"POST /api/sync/v1/folders/{id}/uploads", device(a.sync.HandleCreateUpload)},
		{"POST /api/sync/v1/folders/{id}/commit", device(a.sync.HandleCommit)},
		{"POST /api/sync/v1/folders/{id}/delete", device(a.sync.HandleDelete)},
		{"POST /api/sync/v1/folders/{id}/mkdir", device(a.sync.HandleMkdir)},
		{"POST /api/sync/v1/folders/{id}/brake", device(a.sync.HandleBrake)},
		{"PUT /api/sync/v1/uploads/{id}", device(a.sync.HandleUploadChunk)},
		{"HEAD /api/sync/v1/uploads/{id}", device(a.sync.HandleUploadStatus)},
		{"DELETE /api/sync/v1/uploads/{id}", device(a.sync.HandleCancelUpload)},

		{"GET /api/admin/users", adm(a.admin.HandleListUsers)},
		{"POST /api/admin/users", adm(a.admin.HandleCreateUser)},
		{"PUT /api/admin/users/{id}", adm(a.admin.HandleUpdateUser)},
		{"DELETE /api/admin/users/{id}", adm(a.admin.HandleDeleteUser)},
		{"POST /api/admin/users/{id}/reset-password", adm(a.admin.HandleResetPassword)},
		{"GET /api/admin/audit", adm(a.admin.HandleAudit)},
		{"GET /api/admin/system", adm(a.admin.HandleSystem)},
		{"POST /api/admin/rescan", adm(a.admin.HandleRescan)},
		{"GET /api/admin/spaces", adm(a.admin.HandleListSpaces)},
		{"POST /api/admin/spaces", adm(a.admin.HandleCreateSpace(true))},
		{"PUT /api/admin/spaces/{id}", adm(a.admin.HandleUpdateSpace(true))},
		{"DELETE /api/admin/spaces/{id}", adm(a.admin.HandleDeleteSpace(true))},
		{"PUT /api/admin/spaces/{id}/members/{userId}", adm(a.admin.HandleSetMember(true))},
		{"DELETE /api/admin/spaces/{id}/members/{userId}", adm(a.admin.HandleRemoveMember(true))},

		// Shared spaces as their members see them: anyone can make one and
		// manages it; managers rename, choose members, delete; anyone leaves.
		{"GET /api/users", session(a.admin.HandleDirectory)},
		{"POST /api/spaces", session(a.admin.HandleCreateSpace(false))},
		{"GET /api/spaces/{id}", session(a.admin.HandleGetSpace)},
		{"PUT /api/spaces/{id}", session(a.admin.HandleUpdateSpace(false))},
		{"DELETE /api/spaces/{id}", session(a.admin.HandleDeleteSpace(false))},
		{"PUT /api/spaces/{id}/members/{userId}", session(a.admin.HandleSetMember(false))},
		{"DELETE /api/spaces/{id}/members/{userId}", session(a.admin.HandleRemoveMember(false))},

		{"GET " + webui.AppAssetsPrefix, webui.AppAssets()},
		// Unknown API paths get a JSON 404 instead of the SPA shell.
		{"/api/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			httpx.Error(w, http.StatusNotFound, "not_found", "Unknown API endpoint.")
		})},
		// Everything else is a client-side route of the SPA. The pattern has
		// no method (a "GET /" would conflict with "/api/"), so check it here.
		{"/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				httpx.Error(w, http.StatusMethodNotAllowed, "method_not_allowed", "Method not allowed.")
				return
			}
			spa.ServeHTTP(w, r)
		})},
	}
}

// PrivateHandler is the full application behind the IP allowlist.
func (a *App) PrivateHandler() http.Handler {
	mux := http.NewServeMux()
	for _, r := range append(a.publicRoutes(), a.privateRoutes()...) {
		mux.Handle(r.Pattern, r.Handler)
	}
	proxies := httpx.Proxies{Trusted: a.cfg.TrustedProxies}
	return httpx.Chain(mux,
		httpx.Recover(a.log),
		httpx.WithRequestID,
		httpx.Allowlist(a.cfg.AllowedNets, a.log),
		httpx.SecurityHeaders(proxies),
		httpx.Logging(a.log, "private"),
		http.NewCrossOriginProtection().Handler,
	)
}

// PublicHandler serves the public transfer routes and nothing else. It uses
// its own mux, so a private route can never leak through a shared one.
func (a *App) PublicHandler() http.Handler {
	mux := http.NewServeMux()
	for _, r := range a.publicRoutes() {
		mux.Handle(r.Pattern, r.Handler)
	}
	proxies := httpx.Proxies{Trusted: a.cfg.TrustedProxies}
	return httpx.Chain(mux,
		httpx.Recover(a.log),
		httpx.WithRequestID,
		httpx.MarkPublic,
		httpx.SecurityHeaders(proxies),
		httpx.Logging(a.log, "public"),
		http.NewCrossOriginProtection().Handler,
	)
}

func (a *App) handleHealthz(w http.ResponseWriter, r *http.Request) {
	if err := a.db.R.PingContext(r.Context()); err != nil {
		a.log.Error("health check: database unreachable", "err", err)
		httpx.Error(w, http.StatusServiceUnavailable, "unhealthy", "Database is not reachable.")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// Run listens on the private address (and the public one if configured)
// and serves until ctx is cancelled, then shuts down gracefully.
func (a *App) Run(ctx context.Context) error {
	type listener struct {
		name    string
		addr    string
		handler http.Handler
	}
	listeners := []listener{{"private", a.cfg.PrivateAddr, a.PrivateHandler()}}
	if a.cfg.PublicAddr != "" {
		listeners = append(listeners, listener{"public", a.cfg.PublicAddr, a.PublicHandler()})
	}

	errc := make(chan error, len(listeners))
	var servers []*http.Server
	for _, l := range listeners {
		ln, err := net.Listen("tcp", l.addr)
		if err != nil {
			for _, s := range servers {
				s.Close()
			}
			return err
		}
		srv := &http.Server{
			Handler: l.handler,
			// No ReadTimeout/WriteTimeout: uploads, downloads and long-polls
			// are legitimately slow and set their own deadlines.
			ReadHeaderTimeout: 10 * time.Second,
			IdleTimeout:       120 * time.Second,
			ErrorLog:          slog.NewLogLogger(a.log.Handler(), slog.LevelWarn),
		}
		servers = append(servers, srv)
		a.log.Info("listening", "listener", l.name, "addr", ln.Addr().String())
		go func() { errc <- srv.Serve(ln) }()
	}

	jobCtx, stopJobs := context.WithCancel(ctx)
	defer stopJobs()
	go jobs.Every(jobCtx, a.log, "purge-sessions", time.Hour, a.auth.PurgeExpiredSessions)
	go jobs.Every(jobCtx, a.log, "cleanup-uploads", time.Hour, a.uploads.PurgeExpired)
	go jobs.Every(jobCtx, a.log, "purge-trash", time.Hour, a.trash.PurgeExpired)
	go jobs.Every(jobCtx, a.log, "expire-transfers", 10*time.Minute, a.xfers.PurgeExpired)
	go jobs.Every(jobCtx, a.log, "purge-sync", time.Hour, a.sync.Purge)
	go jobs.Every(jobCtx, a.log, "purge-deleted-volumes", 6*time.Hour, a.admin.PurgeHeld)
	go jobs.Every(jobCtx, a.log, "reconcile", 6*time.Hour, a.Rescan)

	var err error
	select {
	case <-ctx.Done():
		a.log.Info("shutting down")
	case err = <-errc:
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, s := range servers {
		if serr := s.Shutdown(shutdownCtx); serr != nil {
			s.Close()
		}
	}
	if errors.Is(err, http.ErrServerClosed) {
		err = nil
	}
	return err
}
