package node

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/engine"
	"hlekkr/core/fsys"
	"hlekkr/core/identity"
	"hlekkr/core/index"
	"hlekkr/core/model"
)

// keeper runs one folder, from the start of the node, or its addition, until
// the stop or its removal. It opens it with its present settings, starts it
// again when they change, and tries again later what could not be opened.
//
// Nothing else opens a folder, and a keeper never does before the engine it had
// has ended: two engines at work on the same files can lose some. That lasts
// for as long as the storage of the folder does not answer. So nobody waits
// for a keeper with a lock held, nor for ever (settle).
type keeper struct {
	n     *Node
	id    string
	vault bool
	ctx   context.Context // ends with the node
	disk  *storage
	kick  chan struct{} // wakes it up: something is asked of it
	done  chan struct{} // closed once nothing uses the folder any more
	// placed is called, and looked closed, once it is known where the folder
	// lies on the disk (takePlace).
	placed func()
	looked chan struct{}

	// The rest is guarded by Node.mu. open is the folder while it runs, err why
	// it could not be opened the last time.
	open *runner
	err  error
	// asked counts what was asked of the keeper; pending is closed once all of
	// it is done, or could not be. It is nil when nothing is left to do.
	asked   int
	pending chan struct{}
	// place is where the folder lies on the disk. It keeps it until it ends:
	// no other folder may have it.
	place *config.Place
	// last is the state of the folder as last read, shown while it is not open.
	last *FolderStatus
}

// ErrNotReady is wrapped by the refusal of what an open folder is needed for,
// while the folder is being opened, or started again after a change of its
// settings: the same request may succeed in a moment.
var ErrNotReady = errors.New("not ready")

// keepFolder starts the keeper of a folder of the configuration, which has
// none. It returns nil when the node does not run: the folder starts with it.
// Called with cfgMu held.
func (n *Node) keepFolder(f config.Folder) *keeper {
	n.connMu.Lock()
	defer n.connMu.Unlock()
	if n.ctx == nil || n.ctx.Err() != nil {
		return nil
	}
	looked := make(chan struct{})
	k := &keeper{
		n: n, id: f.ID, vault: f.Type == engine.Vault.String(), ctx: n.ctx,
		kick: make(chan struct{}, 1), done: make(chan struct{}),
		looked: looked, placed: sync.OnceFunc(func() { close(looked) }),
		pending: make(chan struct{}),
	}
	k.disk = newStorage(n.opts.StorageWait, k.storageSilent)
	if k.vault {
		k.placed() // in the state directory
	}
	n.mu.Lock()
	n.keepers[f.ID] = k
	n.mu.Unlock()
	go k.run()
	return k
}

// restartFolder has a folder started again with its present settings, or ended
// if it is no longer in the configuration. It is out of the model at once: its
// former settings no longer count for the other devices, however long its
// engine takes to end. Called with cfgMu held; what it returns is for settle,
// once it is released.
func (n *Node) restartFolder(id string) *keeper {
	n.model.RemoveFolder(id)
	n.mu.Lock()
	defer n.mu.Unlock()
	k := n.keepers[id]
	if k == nil {
		return nil
	}
	if k.open != nil {
		k.open.cancel()
		k.open = nil
	}
	k.askLocked()
	return k
}

// tryAgain has a folder that could not be opened tried again now. It returns nil
// for any other one.
func (n *Node) tryAgain(id string) *keeper {
	n.mu.Lock()
	defer n.mu.Unlock()
	k := n.keepers[id]
	if k == nil || k.open != nil || k.err == nil {
		return nil
	}
	k.askLocked()
	return k
}

// keepersOf lists the keepers of the folders shared with a device.
func (n *Node) keepersOf(id identity.DeviceID) (out []*keeper) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, f := range n.cfg.Folders {
		if slices.ContainsFunc(f.Devices, func(s string) bool { return namesDevice(s, id) }) {
			out = append(out, n.keepers[f.ID])
		}
	}
	return out
}

func (k *keeper) askLocked() {
	k.asked++
	if k.pending == nil {
		k.pending = make(chan struct{})
	}
	signal(k.kick)
}

// settle waits until what was asked of the keepers is done, or could not be.
// One whose storage does not answer does it later, and none is waited for longer
// than wait. Called without any lock.
func (n *Node) settle(wait time.Duration, ks ...*keeper) {
	late := time.NewTimer(wait)
	defer late.Stop()
	for _, k := range ks {
		if k == nil {
			continue
		}
		n.mu.Lock()
		pending := k.pending
		n.mu.Unlock()
		if pending == nil {
			continue
		}
		select {
		case <-pending:
		case <-k.disk.silence():
		case <-k.ctx.Done():
		case <-late.C:
			return
		}
	}
}

// run is the life of the folder.
func (k *keeper) run() {
	defer k.end()
	var again retry
	for {
		select {
		case <-k.kick: // what it asks for is in the settings read next
		default:
		}
		f, asked, ok := k.settings()
		if !ok {
			return
		}
		r, err := k.openFolder(f)
		if err == nil {
			again = retry{}
			if k.join(r, asked) {
				r.run()
			}
			k.quit(r)
			continue
		}
		k.failed(err, asked)
		// A disk that was full, or mounted read-only, is no longer so one day.
		again.later()
		select {
		case <-k.ctx.Done():
		case <-k.kick:
		case <-time.After(time.Until(again.at)):
		}
	}
}

// settings returns the folder as it is configured now, with what was asked of
// the keeper so far. ok is false when the folder is to end.
func (k *keeper) settings() (f config.Folder, asked int, ok bool) {
	k.n.mu.Lock()
	defer k.n.mu.Unlock()
	fc, ok := k.n.cfg.Folder(k.id)
	if !ok || k.ctx.Err() != nil {
		return f, 0, false
	}
	return *fc, k.asked, true
}

// join gives the folder just opened to the model and to the commands, unless
// its settings changed meanwhile.
func (k *keeper) join(r *runner, asked int) bool {
	n := k.n
	n.cfgMu.Lock() // they stay as they are until it is in the model
	defer n.cfgMu.Unlock()
	f, now, ok := k.settings()
	if !ok || now != asked {
		return false
	}
	if r.vf != nil {
		n.model.AddVault(r.spec, r.vf)
	} else {
		r.spec.Held, r.spec.Limit = n.networkPolicy(f)
		n.model.AddFolder(r.spec, r.eng)
		n.applyPolicy(f) // the network may have changed since
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	k.open, k.err = r, nil
	k.answerLocked(asked)
	return true
}

// quit ends what is left of a folder that ran, or was about to: nothing works on
// it once it returns.
func (k *keeper) quit(r *runner) {
	n := k.n
	n.mu.Lock()
	k.open = nil // still there when the node stops
	n.mu.Unlock()
	n.model.RemoveFolder(k.id)
	k.disk.left()
	k.disk.using(r.close)
}

// failed keeps why the folder could not be opened, which is shown until it is.
func (k *keeper) failed(err error, asked int) {
	k.placed()
	n := k.n
	n.mu.Lock()
	news := k.asked == asked && (k.err == nil || k.err.Error() != err.Error())
	k.err = err
	k.answerLocked(asked)
	n.mu.Unlock()
	if news && k.ctx.Err() == nil {
		n.log.Error("cannot open folder", "folder", k.id, "err", err)
		n.publish(model.Event{Type: string(engine.EventFolderError), Folder: k.id, Message: err.Error()})
	}
}

// answerLocked tells those who wait in settle that what was asked was dealt
// with, if nothing was asked since.
func (k *keeper) answerLocked(asked int) {
	if k.asked == asked && k.pending != nil {
		close(k.pending)
		k.pending = nil
	}
}

// result is why the folder could not be opened, or its index deleted once it was
// removed; nil as long as this is not known.
func (k *keeper) result() error {
	if k == nil {
		return nil // the node does not run
	}
	k.n.mu.Lock()
	defer k.n.mu.Unlock()
	return k.err
}

// end deletes the index of a folder that was removed: opened again with the
// folder, it would tell of deletions that nobody made. Left behind by a stop
// before that, it goes at the next start (dropStrayIndexes). The entries of a
// vault stay (index_files.go).
func (k *keeper) end() {
	n := k.n
	k.placed()
	n.mu.Lock()
	_, stays := n.cfg.Folder(k.id)
	n.mu.Unlock()
	var err error
	if !stays && !k.vault {
		err = n.dropIndex(k.id)
	}
	n.mu.Lock()
	delete(n.keepers, k.id)
	k.err = err
	close(k.done) // before the answer: RemoveFolder looks at it then
	k.answerLocked(k.asked)
	n.mu.Unlock()
	if !stays && !k.vault {
		n.keepOffers() // an untrusted node had it in clear: it may keep it encrypted now
	}
}

// storageSilent is told when the storage of the folder stops answering, and
// when it answers again.
func (k *keeper) storageSilent(silent bool) {
	n := k.n
	e := model.Event{Type: string(engine.EventFolderState), Folder: k.id, Message: string(engine.StateScanning)}
	if silent {
		e.Type, e.Message = string(engine.EventFolderError), k.disk.failure().Error()
		n.log.Warn("the storage of a folder does not answer", "folder", k.id, "err", e.Message)
	} else {
		n.log.Info("the storage of a folder answers again", "folder", k.id)
	}
	if _, stays := n.Config().Folder(k.id); stays {
		n.publish(e)
	}
}

// ------------------------------------------------- what an open folder is for

// runner returns an open folder.
func (n *Node) runner(id string) (*runner, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.runnerLocked(id)
}

func (n *Node) runnerLocked(id string) (*runner, error) {
	k := n.keepers[id]
	switch _, configured := n.cfg.Folder(id); {
	case !configured:
		return nil, fmt.Errorf("%w: %s", ErrNotFound, id)
	case k == nil:
		return nil, errNodeStopped
	case k.open != nil:
		return k.open, nil
	case k.err != nil:
		return nil, fmt.Errorf("folder %s could not be opened: %w", id, k.err)
	}
	if err := k.disk.failure(); err != nil {
		return nil, fmt.Errorf("folder %s is %w: %w", id, ErrNotReady, err)
	}
	return nil, notReady(id)
}

func notReady(id string) error {
	return fmt.Errorf("folder %s is %w: it is being opened, try again in a moment", id, ErrNotReady)
}

// useFiles calls fn, which works on the files of an open folder beside its
// runner: the folder is neither closed nor opened again before fn has ended.
func (n *Node) useFiles(id string, fn func(r *runner) error) error {
	n.mu.Lock()
	r, err := n.runnerLocked(id)
	if err == nil {
		r.disk.enter() // quit waits for it
	}
	n.mu.Unlock()
	if err != nil {
		return err
	}
	var result error
	if !r.disk.attempt(func() { result = fn(r) }) {
		return r.disk.noAnswer()
	}
	return result
}

// ---------------------------------------------------------------- opening

// takePlace takes the place where the folder lies on the disk, which no other
// one may have. Of those that overlap, the first of the configuration runs:
// they are opened at the same time, so each waits a moment for the ones before
// it, the first time. One refused for its own place is in nobody's way.
func (k *keeper) takePlace(path string) error {
	n := k.n
	defer k.placed()
	place, err := n.paths.Place(path)
	if err == nil {
		wait, cancel := context.WithTimeout(k.ctx, n.opts.StorageWait/5)
		for _, o := range k.earlier() {
			select {
			case <-o.looked:
			case <-k.looked: // not the first time
			case <-wait.Done():
			}
		}
		cancel()
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if k.place = nil; err == nil {
		err = n.overlapLocked(place)
	}
	if err != nil {
		return err
	}
	k.place = &place
	return nil
}

// earlier lists the keepers of the folders listed before this one.
func (k *keeper) earlier() (out []*keeper) {
	k.n.mu.Lock()
	defer k.n.mu.Unlock()
	for _, f := range k.n.cfg.Folders {
		if f.ID == k.id {
			break
		}
		if o := k.n.keepers[f.ID]; o != nil {
			out = append(out, o)
		}
	}
	return out
}

// overlap refuses a place that another folder has, or part of it.
func (n *Node) overlap(place config.Place) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.overlapLocked(place)
}

func (n *Node) overlapLocked(place config.Place) error {
	for _, id := range slices.Sorted(maps.Keys(n.keepers)) {
		if o := n.keepers[id]; o.place != nil && o.place.Overlaps(place) {
			if _, stays := n.cfg.Folder(id); !stays {
				return o.endingErr()
			}
			return fmt.Errorf("path overlaps folder %s (%s)", id, o.place.Path)
		}
	}
	return nil
}

// removedErr refuses to add a folder while one that was removed is still at work
// under the same ID: they would have the same index.
func (n *Node) removedErr(id string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	for other, k := range n.keepers {
		if _, stays := n.cfg.Folder(other); !stays && strings.EqualFold(other, id) {
			return k.endingErr()
		}
	}
	return nil
}

// endingErr refuses what has to wait for the end of a folder that was removed.
func (k *keeper) endingErr() error {
	why := errors.New("try again in a moment")
	if err := k.disk.failure(); err != nil {
		why = err
	}
	return fmt.Errorf("%w: folder %s was removed, but it is still at work on its files: %w", ErrNotReady, k.id, why)
}

func checkPatterns(f config.Folder) error {
	for _, p := range f.Ignore {
		if err := engine.CheckPattern(p); err != nil {
			return err
		}
	}
	return nil
}

// openFolder opens a folder's database and engine. A missing root, or files the
// system hides, are not fatal: the folder shows the error and is retried by
// its runner.
func (k *keeper) openFolder(fc config.Folder) (*runner, error) {
	n := k.n
	if err := n.ownIndex(fc.ID); err != nil {
		return nil, err
	}
	if k.vault {
		return n.openVault(k, fc)
	}
	path, err := config.ExpandPath(fc.Path)
	if err != nil {
		return nil, err
	}
	fs, err := n.opts.FS(path)
	if err != nil {
		return nil, err
	}
	k.disk.watch(fs)
	k.disk.enter()
	defer k.disk.leave()
	if err := k.takePlace(path); err != nil {
		return nil, err
	}
	if err := checkRoot(fs); errors.Is(err, errNotDirectory) {
		return nil, err
	}
	if err := checkPatterns(fc); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(n.dbPath(fc.ID)), 0o700); err != nil {
		return nil, err
	}
	db, err := index.Open(n.dbPath(fc.ID), index.Options{})
	if err != nil {
		return nil, fmt.Errorf("folder %s: index: %w", fc.ID, err)
	}
	r, err := k.openEngine(fc, path, fs, db)
	if err != nil {
		db.Close()
	}
	return r, err
}

func (k *keeper) openEngine(fc config.Folder, path string, fs fsys.FS, db *index.DB) (*runner, error) {
	n := k.n
	known, err := engine.Known(db)
	if err != nil {
		return nil, err
	}
	if !known {
		// A new folder: create its directory. An existing folder whose
		// directory is gone is never recreated (unmounted disk).
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			if err := os.MkdirAll(path, 0o755); err != nil {
				return nil, err
			}
			if err := k.takePlace(path); err != nil { // now that it can be compared with the others
				return nil, err
			}
		}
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
	eng := engine.New(ecfg, fs, db, n.model.ID(), n.now, n.engineEvents(path))
	if n.opts.Access != nil {
		eng.SetAccess(func() bool { return n.opts.Access(path) })
	}
	if err := eng.Init(); err != nil && !errors.Is(err, engine.ErrRootMissing) && !errors.Is(err, engine.ErrNoAccess) {
		return nil, err
	}
	eng.SetSourceFilter(n.model.SourceFilter(fc.ID))
	eng.SetIndexPending(func() bool { return n.model.IndexPending(fc.ID) })
	r := k.newRunner(fc, path)
	r.eng, r.db = eng, db
	r.spec = model.FolderSpec{Engine: ecfg, Devices: deviceIDs(fc.Devices)}
	r.spread.ask = make(chan struct{}, 1)
	return r, nil
}

func (k *keeper) newRunner(fc config.Folder, path string) *runner {
	r := &runner{
		n: k.n, cfg: fc, path: path, disk: k.disk,
		scanCh: make(chan struct{}, 1), noticed: make(chan struct{}, 1), pullCh: make(chan struct{}, 1),
		lastProgress: k.n.now(),
	}
	r.ctx, r.cancel = context.WithCancel(k.ctx)
	return r
}
