package agent

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"strings"
	"time"

	"github.com/fsnotify/fsnotify"
)

const (
	// debounce: a burst of file events (a save, an unzip) is one trigger.
	debounce = 2 * time.Second
	// rescanEvery is the safety net for anything the watcher missed.
	rescanEvery = 10 * time.Minute
	// heartbeat keeps "Connected" true on the Sync page while nothing changes.
	heartbeat = 30 * time.Second
)

// Run syncs until ctx is cancelled: a cycle, then a wait for any reason to
// run another (a file changed here, something changed on the server, the
// configuration changed, or ten minutes passed). It returns ErrNotConnected
// if the device was disconnected from the Sync page.
func (a *Agent) Run(ctx context.Context) error {
	// One watcher for the whole run, listening during the cycles too: a
	// file saved while a cycle is busy (a long download, say) is queued and
	// triggers the next cycle. A watcher per wait would miss it until the
	// ten-minute rescan. Without a watcher (the system's limit reached)
	// only promptness is lost.
	if w, err := fsnotify.NewWatcher(); err == nil {
		a.watcher = w
		defer func() {
			w.Close()
			a.watcher = nil
		}()
	} else {
		a.log.Warn("cannot watch folders for changes; relying on the periodic rescan", "err", err)
	}

	retry := 5 * time.Second
	cfgVersion := int64(-1)
	for {
		var err error
		if cfgVersion < 0 {
			var cfg Config
			if cfg, err = a.client.Config(ctx, -1); err == nil {
				a.config = cfg
			}
		}
		if err == nil {
			// Before the scan, so nothing falls between scan and watch.
			a.watch()
			err = a.syncWith(ctx, a.config)
		}
		switch {
		case ctx.Err() != nil:
			return nil // asked to stop; the file in hand was finished
		case errors.Is(err, ErrNotConnected):
			return err
		case err != nil:
			a.log.Warn("sync cycle failed; will retry", "err", err, "in", retry.String())
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(retry):
			}
			retry = min(retry*2, time.Minute)
			cfgVersion = -1 // read the configuration afresh
			continue
		}
		retry = 5 * time.Second
		cfgVersion = a.config.Version

		cfg, err := a.idle(ctx, cfgVersion)
		if ctx.Err() != nil {
			return nil
		}
		if errors.Is(err, ErrNotConnected) {
			return err
		}
		if cfg != nil {
			a.config = *cfg
		} else {
			cfgVersion = -1 // woken for another reason: fetch the config with the next cycle
		}
	}
}

// idle waits for a reason to sync again. If the reason is a new
// configuration, it is returned.
func (a *Agent) idle(ctx context.Context, cfgVersion int64) (*Config, error) {
	round, stop := context.WithCancel(ctx)
	defer stop()
	wake := make(chan struct{}, 8)
	poke := func() {
		select {
		case wake <- struct{}{}:
		default:
		}
	}

	// The configuration changed.
	type cfgResult struct {
		cfg Config
		err error
	}
	newConfig := make(chan cfgResult, 1)
	go func() {
		for round.Err() == nil {
			cfg, err := a.client.Config(round, cfgVersion)
			if err == nil && cfg.Version == cfgVersion {
				continue // the long-poll timed out: ask again
			}
			if err != nil && !errors.Is(err, ErrNotConnected) {
				// Offline: do not spin; the cycle after the pause finds out.
				select {
				case <-round.Done():
				case <-time.After(heartbeat):
					poke()
				}
				return
			}
			newConfig <- cfgResult{cfg, err}
			return
		}
	}()

	// Something changed on the server, or on disk. (Watched again here for
	// the folders the cycle has just created.)
	a.watch()
	watcher := a.watcher
	for _, cf := range a.config.Folders {
		if cf.Paused || validLocalDir(cf.LocalDir) != nil {
			continue
		}
		var cursor int64
		a.st.db.QueryRowContext(ctx, "SELECT cursor FROM folders WHERE id = ?", cf.ID).Scan(&cursor)
		go func() {
			for round.Err() == nil {
				changed, err := a.client.Wait(round, cf.ID, cursor)
				if err != nil {
					return // paused, removed, offline: other paths notice
				}
				if changed {
					poke()
					return
				}
			}
		}()
	}

	var events <-chan fsnotify.Event
	if watcher != nil {
		events = watcher.Events
	}
	rescan := time.NewTimer(rescanEvery)
	defer rescan.Stop()
	beat := time.NewTicker(heartbeat)
	defer beat.Stop()
	var settle <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case res := <-newConfig:
			if res.err != nil {
				return nil, res.err
			}
			return &res.cfg, nil
		case <-wake:
			return nil, nil
		case <-rescan.C:
			return nil, nil
		case <-settle:
			return nil, nil
		case ev := <-events:
			// A new folder must be watched too; its content is picked up by
			// the scan that follows.
			if ev.Op&fsnotify.Create != 0 && watcher != nil {
				watchTree(watcher, ev.Name)
			}
			settle = time.After(a.debounce)
		case <-beat.C:
			if err := a.client.Status(round, a.statuses); errors.Is(err, ErrNotConnected) {
				return nil, err
			}
		}
	}
}

// watch brings the watcher in line with the configuration: every synced
// folder that is not paused is watched, with everything below it, and
// folders that are no longer synced are let go.
func (a *Agent) watch() {
	if a.watcher == nil {
		return
	}
	var roots []string
	for _, cf := range a.config.Folders {
		if cf.Paused || validLocalDir(cf.LocalDir) != nil {
			continue
		}
		root := filepath.Join(a.settings.Root, cf.LocalDir)
		roots = append(roots, root)
		watchTree(a.watcher, root)
	}
	for _, p := range a.watcher.WatchList() {
		keep := false
		for _, root := range roots {
			if p == root || strings.HasPrefix(p, root+string(filepath.Separator)) {
				keep = true
				break
			}
		}
		if !keep {
			a.watcher.Remove(p)
		}
	}
}

// watchTree watches dir and every folder below it. Errors (a folder that
// vanished, the system's watch limit) only cost promptness: the periodic
// rescan still finds every change.
func watchTree(w *fsnotify.Watcher, dir string) {
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return nil
		}
		if d.Name() == ".nook" {
			return filepath.SkipDir
		}
		w.Add(p)
		return nil
	})
}
