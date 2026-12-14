package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/fsnotify/fsnotify"

	"nook/internal/names"
)

// Settings is what `nook-sync up` saves (config.json, mode 0600): where the
// server is, who this device is, and where its files live. Nothing in it is
// edited by hand; what to sync comes from the server.
type Settings struct {
	ServerURL string `json:"serverUrl"`
	Token     string `json:"token"`
	Root      string `json:"root"`
	DeviceID  int64  `json:"deviceId"`
	Name      string `json:"name"`
	User      string `json:"user"`
}

// ErrNoSettings means this device has not been connected with `nook-sync up`.
var ErrNoSettings = errors.New("this device is not connected; run: nook-sync up <server address>")

// DefaultConfigDir is where the settings and the state database live.
func DefaultConfigDir() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "nook-sync"), nil
}

// DefaultRoot is the device root: ~/Nook, or %USERPROFILE%\Nook.
func DefaultRoot() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "Nook"), nil
}

// LoadSettings reads config.json from dir.
func LoadSettings(dir string) (Settings, error) {
	var s Settings
	data, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return s, ErrNoSettings
	}
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(data, &s); err != nil || s.ServerURL == "" || s.Token == "" || s.Root == "" {
		return s, fmt.Errorf("%s is damaged; run nook-sync down, then nook-sync up again", filepath.Join(dir, "config.json"))
	}
	return s, nil
}

// SaveSettings writes config.json into dir, readable by the user only: it
// holds the device token.
func SaveSettings(dir string, s Settings) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, "config.json.tmp")
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, "config.json"))
}

// Forget removes the settings and the state from dir. Synced files are not
// touched.
func Forget(dir string) error {
	for _, name := range []string{"config.json", "state.db", "state.db-wal", "state.db-shm"} {
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	os.Remove(dir) // only succeeds when nothing else is left in it
	return nil
}

// Options configure an Agent.
type Options struct {
	Settings  Settings
	ConfigDir string           // where state.db lives
	HTTP      *http.Client     // nil: the default client
	Log       *slog.Logger     // nil: discard
	Now       func() time.Time // nil: time.Now
	// Debounce is how long file events must be quiet before a cycle starts
	// (0: two seconds). Tests shorten it.
	Debounce time.Duration
}

// Agent syncs the folders the server assigns to this device.
type Agent struct {
	settings Settings
	client   *Client
	st       *state
	root     *os.Root // the device root: nothing outside it is ever opened
	log      *slog.Logger
	now      func() time.Time
	debounce time.Duration
	// watcher is set while Run is running; see Run.
	watcher *fsnotify.Watcher

	config   Config
	statuses []FolderStatus // result of the last cycle
}

// Open prepares an agent: the device root (created if missing), the temp
// directory inside it, and the state database.
func Open(opt Options) (*Agent, error) {
	s := opt.Settings
	if s.ServerURL == "" || s.Token == "" || s.Root == "" {
		return nil, ErrNoSettings
	}
	if err := os.MkdirAll(s.Root, 0o700); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(s.Root)
	if err != nil {
		return nil, err
	}
	// Downloads that were cut off are of no use: every one starts from zero.
	root.RemoveAll(filepath.FromSlash(tmpDir))
	if err := root.MkdirAll(filepath.FromSlash(tmpDir), 0o700); err != nil {
		root.Close()
		return nil, err
	}
	if err := os.MkdirAll(opt.ConfigDir, 0o700); err != nil {
		root.Close()
		return nil, err
	}
	st, err := openState(filepath.Join(opt.ConfigDir, "state.db"))
	if err != nil {
		root.Close()
		return nil, err
	}
	a := &Agent{
		settings: s, client: NewClient(strings.TrimRight(s.ServerURL, "/"), s.Token, opt.HTTP),
		st: st, root: root, log: opt.Log, now: opt.Now,
	}
	if a.log == nil {
		a.log = slog.New(slog.DiscardHandler)
	}
	if a.now == nil {
		a.now = time.Now
	}
	if a.debounce = opt.Debounce; a.debounce <= 0 {
		a.debounce = debounce
	}
	return a, nil
}

// Close releases the device root and the state database.
func (a *Agent) Close() error {
	a.root.Close()
	return a.st.close()
}

// Statuses returns what the last cycle found, per folder.
func (a *Agent) Statuses() []FolderStatus { return a.statuses }

// deviceLabel is this device's name as it may appear in a file name.
func (a *Agent) deviceLabel() string {
	name := a.config.DeviceName
	if name == "" {
		name = a.settings.Name
	}
	name = strings.TrimSpace(names.SanitizeName(name))
	if runes := []rune(name); len(runes) > 40 {
		name = strings.TrimSpace(string(runes[:40]))
	}
	return name
}

// cancelUpload frees an upload on the server that will not be used. Best
// effort: the server drops abandoned uploads by itself after a day.
func (a *Agent) cancelUpload(id string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	a.client.call(ctx, shortCall, "DELETE", "/api/sync/v1/uploads/"+id, nil, nil)
}

// reportProgress tells the server that a folder has work in hand, so the
// Sync page shows "Syncing" while a long transfer runs. Best effort.
func (a *Agent) reportProgress(ctx context.Context, folder int64, pending int, cursor int64) {
	a.client.Status(ctx, []FolderStatus{{ID: folder, State: "syncing", Pending: pending, LastSeq: cursor}})
}

// maxPasses bounds how often one SyncOnce looks again at a folder that
// keeps changing under it; the rest waits for the next cycle.
const maxPasses = 4

// SyncOnce runs one full cycle: read the configuration, sync every folder
// that is not paused, report. It returns an error only for what concerns
// the whole device (no connection, disconnected, shutdown); per-folder
// trouble is in Statuses and on the Sync page.
func (a *Agent) SyncOnce(ctx context.Context) error {
	cfg, err := a.client.Config(ctx, -1)
	if err != nil {
		return err
	}
	return a.syncWith(ctx, cfg)
}

func (a *Agent) syncWith(ctx context.Context, cfg Config) error {
	a.config = cfg
	// Folders the server no longer lists: forget them. Their files stay.
	known, err := a.st.folderIDs(ctx)
	if err != nil {
		return err
	}
	listed := map[int64]bool{}
	for _, f := range cfg.Folders {
		listed[f.ID] = true
	}
	// A server restored from a backup has gone back in time. What this
	// device remembers as "synced" may no longer exist there, and treating
	// that as "deleted on the server" would delete it here too. So forget
	// everything: each folder is then merged like a newly added one, which
	// copies what is missing on either side and never deletes.
	newEpoch := false
	if cfg.Epoch != "" {
		seen, err := a.st.epoch(ctx)
		if err != nil {
			return err
		}
		if seen != cfg.Epoch {
			if seen != "" {
				a.log.Warn("the server was restored from a backup; merging every folder again")
				listed = map[int64]bool{}
			}
			newEpoch = true
		}
	}
	for _, id := range known {
		if !listed[id] {
			if err := a.st.forget(ctx, id); err != nil {
				return err
			}
		}
	}
	// Stored only now: had forgetting failed half-way, the next cycle would
	// have to start over.
	if newEpoch {
		if err := a.st.setEpoch(ctx, cfg.Epoch); err != nil {
			return err
		}
	}

	var statuses []FolderStatus
	var failure error
	for _, cf := range cfg.Folders {
		if cf.Paused {
			statuses = append(statuses, FolderStatus{ID: cf.ID, State: "paused"})
			continue
		}
		var st FolderStatus
		for pass := 0; pass < maxPasses; pass++ {
			var again bool
			st, again, err = a.syncFolder(ctx, cf)
			if err != nil || !again {
				break
			}
			if pass == maxPasses-1 {
				st.Pending++ // still moving: the next cycle continues
			}
		}
		if err != nil {
			if errors.Is(err, ErrNotConnected) || ctx.Err() != nil {
				return err
			}
			// No connection, most likely. Remember it for this folder, stop
			// the cycle, and let the caller retry.
			st.State, st.LastError = "error", "The server cannot be reached."
			failure = err
		}
		statuses = append(statuses, st)
		a.remember(ctx, cf, st)
		if failure != nil {
			break
		}
	}
	a.statuses = statuses
	if failure != nil {
		return failure
	}
	return a.client.Status(ctx, statuses)
}

// remember stores a folder's status locally, for `nook-sync status`.
func (a *Agent) remember(ctx context.Context, cf ConfigFolder, st FolderStatus) {
	var synced any
	if st.State == "idle" && st.Pending == 0 {
		synced = a.now().Unix()
	}
	a.st.db.ExecContext(ctx, `UPDATE folders SET state = ?, pending = ?, last_error = ?,
		last_sync_at = COALESCE(?, last_sync_at) WHERE id = ?`, st.State, st.Pending, st.LastError, synced, cf.ID)
}

// LocalStatus is one folder as `nook-sync status` shows it.
type LocalStatus struct {
	LocalDir   string
	State      string
	Pending    int
	LastError  string
	LastSyncAt int64 // unix seconds; 0 = never
}

// ReadStatus reads what the running daemon last recorded, without talking
// to the server or the daemon.
func ReadStatus(configDir string) ([]LocalStatus, error) {
	path := filepath.Join(configDir, "state.db")
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	st, err := openState(path)
	if err != nil {
		return nil, err
	}
	defer st.close()
	rows, err := st.db.Query("SELECT local_dir, state, pending, last_error, COALESCE(last_sync_at, 0) FROM folders ORDER BY local_dir")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LocalStatus
	for rows.Next() {
		var s LocalStatus
		if err := rows.Scan(&s.LocalDir, &s.State, &s.Pending, &s.LastError, &s.LastSyncAt); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}
