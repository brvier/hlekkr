package node

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/engine"
	"hlekkr/core/fsys"
	"hlekkr/core/identity"
	"hlekkr/core/index"
	"hlekkr/core/model"
	"hlekkr/core/vault"
)

// runner owns one folder: it serializes scans and pulls and reacts to file
// change notifications, remote changes and timers. For a vault (untrusted
// node), vf and store replace eng and db, and there is nothing to scan.
type runner struct {
	n     *Node
	cfg   config.Folder
	eng   *engine.Folder
	db    *index.DB
	vf    *vault.Folder
	store *vault.Store
	path  string

	scanCh chan struct{}
	pullCh chan struct{}

	progMu       sync.Mutex
	lastProgress time.Time // last pull that applied something or found nothing to do, or start
	lastPull     time.Time
	lastStats    engine.PullStats
	ctx          context.Context
	cancel       context.CancelFunc
	done         chan struct{}
	watch        *watcher
}

// Debounce of file change notifications: wait for a quiet period, but never
// longer than the maximum, so that a long copy is still picked up.
const (
	debounceQuiet = 500 * time.Millisecond
	debounceMax   = 5 * time.Second
	retryMin      = 10 * time.Second
	retryMax      = 5 * time.Minute
	busyRetry     = 2 * time.Second
	cleanupEvery  = 6 * time.Hour
)

func (n *Node) dbPath(folderID string) string {
	return filepath.Join(n.paths.StateDir, "index", folderID+".db")
}

// openFolder opens a folder's database and engine and registers it with the
// model. A missing root is not fatal: the folder shows the error and is
// retried by its runner.
func (n *Node) openFolder(fc config.Folder) (*runner, error) {
	if ft, _ := engine.ParseFolderType(fc.Type); ft == engine.Vault {
		return n.openVault(fc)
	}
	path, err := config.ExpandPath(fc.Path)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(n.dbPath(fc.ID)), 0o700); err != nil {
		return nil, err
	}
	db, err := index.Open(n.dbPath(fc.ID), index.Options{})
	if err != nil {
		return nil, fmt.Errorf("folder %s: index: %w", fc.ID, err)
	}
	if db.Sequence() == 0 {
		// A new folder: create its directory. An existing folder whose
		// directory is gone is never recreated (unmounted disk).
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			if err := os.MkdirAll(path, 0o755); err != nil {
				db.Close()
				return nil, err
			}
		}
	}
	fs, err := fsys.NewBasicFS(path)
	if err != nil {
		db.Close()
		return nil, err
	}
	ft, _ := engine.ParseFolderType(fc.Type)
	syncPerm := true
	if fc.SyncPermissions != nil {
		syncPerm = *fc.SyncPermissions
	}
	ecfg := engine.Config{
		ID:              fc.ID,
		Label:           fc.Label,
		Type:            ft,
		Ignores:         fc.Ignore,
		SyncPermissions: syncPerm,
		MassDeleteMax:   fc.MassDeleteMax,
		TrashRetention:  time.Duration(n.Config().Options.TrashRetentionDays) * 24 * time.Hour,
	}.WithDefaults()
	eng := engine.New(ecfg, fs, db, n.model.ID(), n.now, n.model.EngineEvent)
	if err := eng.Init(); err != nil && !errors.Is(err, engine.ErrRootMissing) {
		db.Close()
		return nil, err
	}
	var devs []identity.DeviceID
	for _, d := range fc.Devices {
		if id, err := identity.ParseDeviceID(d); err == nil {
			devs = append(devs, id)
		}
	}
	ctx, cancel := context.WithCancel(n.ctx)
	r := &runner{
		n: n, cfg: fc, eng: eng, db: db, path: path,
		scanCh: make(chan struct{}, 1), pullCh: make(chan struct{}, 1),
		ctx: ctx, cancel: cancel, done: make(chan struct{}),
		lastProgress: n.now(),
	}
	held, limit := n.networkPolicy(fc)
	eng.SetSourceFilter(n.model.SourceFilter(fc.ID))
	n.model.AddFolder(model.FolderSpec{Engine: ecfg, Devices: devs, Held: held, Limit: limit}, eng)
	return r, nil
}

func signal(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (r *runner) requestScan() { signal(r.scanCh) }
func (r *runner) requestPull() { signal(r.pullCh) }

func (r *runner) startWatch() {
	if r.watch != nil {
		return
	}
	w, err := startWatcher(r.path, r.requestScan, func(err error) {
		r.n.publish(model.Event{Type: "watch-error", Folder: r.cfg.ID, Message: err.Error()})
	})
	if err != nil {
		r.n.log.Warn("file change notification unavailable", "folder", r.cfg.ID, "err", err)
		r.n.publish(model.Event{Type: "watch-error", Folder: r.cfg.ID, Message: err.Error()})
		return
	}
	r.watch = w
}

// stop ends the runner and closes the database.
func (r *runner) stop() {
	r.cancel()
	<-r.done
	r.closeResources()
}

// closeUnstarted closes a runner whose run goroutine was never started. It is
// used when opening a folder races with Stop; unlike stop it must not wait on
// done, since no goroutine will close that channel.
func (r *runner) closeUnstarted() {
	r.cancel()
	r.closeResources()
}

func (r *runner) closeResources() {
	if r.watch != nil {
		r.watch.Close()
	}
	if r.store != nil {
		r.store.Close()
		return
	}
	r.db.Close()
}

func (r *runner) run() {
	defer close(r.done)
	interval := r.n.Config().Options.RescanInterval.Duration
	if r.cfg.RescanInterval.Duration > 0 {
		interval = r.cfg.RescanInterval.Duration
	}
	rescan := time.NewTicker(interval)
	defer rescan.Stop()
	cleanup := time.NewTicker(cleanupEvery)
	defer cleanup.Stop()
	retry := time.NewTimer(time.Hour)
	retry.Stop()
	backoff := retryMin

	if r.cfg.Paused {
		<-r.ctx.Done()
		return
	}
	if r.vf != nil {
		r.runVault()
		return
	}
	r.startWatch()
	r.eng.CleanReserved()
	next := r.cycle(true)
	for {
		switch {
		case next.retryAfter > 0:
			retry.Reset(next.retryAfter)
		case next.backoff:
			retry.Reset(backoff)
			backoff = min(2*backoff, retryMax)
		default:
			backoff = retryMin
		}
		select {
		case <-r.ctx.Done():
			return
		case <-r.scanCh:
			r.debounce()
			next = r.cycle(true)
		case <-r.pullCh:
			next = r.cycle(false)
		case <-rescan.C:
			next = r.cycle(true)
		case <-retry.C:
			next = r.cycle(next.scanOnRetry)
		case <-cleanup.C:
			if err := r.eng.CleanReserved(); err != nil {
				r.n.log.Warn("cleanup", "folder", r.cfg.ID, "err", err)
			}
		}
	}
}

func (r *runner) debounce() {
	deadline := time.NewTimer(debounceMax)
	defer deadline.Stop()
	for {
		quiet := time.NewTimer(debounceQuiet)
		select {
		case <-r.ctx.Done():
			quiet.Stop()
			return
		case <-deadline.C:
			quiet.Stop()
			return
		case <-quiet.C:
			return
		case <-r.scanCh:
			quiet.Stop()
		}
	}
}

type cycleResult struct {
	retryAfter  time.Duration
	backoff     bool
	scanOnRetry bool
}

// cycle scans (if asked) and pulls until nothing more can be done now.
func (r *runner) cycle(scan bool) cycleResult {
	if r.ctx.Err() != nil {
		return cycleResult{}
	}
	if err := r.eng.Init(); err != nil {
		// Root or marker missing: retried with backoff, never scanned.
		return cycleResult{backoff: true, scanOnRetry: true}
	}
	if r.watch == nil {
		r.startWatch()
	}
	var res cycleResult
	for round := 0; round < 4; round++ {
		if scan || r.eng.RescanNeeded() {
			st, err := r.eng.Scan(r.ctx)
			if err != nil {
				if r.ctx.Err() == nil {
					r.n.log.Warn("scan failed", "folder", r.cfg.ID, "err", err)
				}
				return cycleResult{backoff: true, scanOnRetry: true}
			}
			if st.Busy > 0 {
				res.retryAfter = busyRetry
				res.scanOnRetry = true
			}
		}
		scan = false
		st, err := r.eng.Pull(r.ctx, r.n.model)
		r.recordPull(st)
		// Untrusted nodes may forget other keys once everything is here.
		r.n.model.CheckPurges(r.cfg.ID)
		if err != nil {
			if r.ctx.Err() == nil {
				r.n.log.Warn("pull failed", "folder", r.cfg.ID, "err", err)
			}
			return cycleResult{backoff: true}
		}
		if st.Deferred > 0 || st.Failed > 0 {
			res.backoff = res.retryAfter == 0
		}
		if !r.eng.RescanNeeded() {
			break
		}
		scan = true
	}
	return res
}

func (r *runner) recordPull(st engine.PullStats) {
	r.progMu.Lock()
	defer r.progMu.Unlock()
	now := r.n.now()
	r.lastPull, r.lastStats = now, st
	if st.Applied > 0 || st.Deferred+st.Failed == 0 {
		r.lastProgress = now
	}
}

// progress returns when the folder last made progress and the result of
// its last pull.
func (r *runner) progress() (last, lastPull time.Time, st engine.PullStats) {
	r.progMu.Lock()
	last, lastPull, st = r.lastProgress, r.lastPull, r.lastStats
	r.progMu.Unlock()
	// A pull records its statistics at its end: the folder tells what moved
	// meanwhile, and since when what the pull works on has been waiting.
	var moved time.Time
	switch {
	case r.vf != nil:
		moved = r.vf.LastProgress()
	case r.eng != nil:
		moved = r.eng.LastProgress()
	}
	if moved.After(last) {
		last = moved
	}
	return last, lastPull, st
}
