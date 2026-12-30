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
	disk  *storage // of path
	spec  model.FolderSpec

	scanCh  chan struct{} // a scan is asked for
	noticed chan struct{} // the watcher has seen something change
	pullCh  chan struct{}

	progMu       sync.Mutex
	lastProgress time.Time // last pull that applied something or found nothing to do, or start
	lastPull     time.Time
	lastStats    engine.PullStats
	failure      string // why the folder does not synchronize (failed)
	unwatched    string // why some changes are not notified (notWatching)
	ctx          context.Context
	cancel       context.CancelFunc
	incoming     incoming
	leftMu       sync.Mutex
	left         supply // see toReceive; guarded by leftMu
	spread       spreader
	lack         lack

	// The rest is owned by run.
	rescan *time.Ticker
	// watch reports the changes made in the directory watched; at watchAt,
	// what it misses is tried again (zero: nothing is missed).
	watch   *watcher
	watched os.FileInfo
	watchAt time.Time
	// A scan is owed until one succeeds, from the time scanAt on (zero: at
	// the next cycle), scanErr being why the last one did not; scanned is the
	// end of the last one, and scanCost how long it took but for the contents
	// it read, which the next one does not read again.
	scanOwed bool
	scanAt   time.Time
	scanErr  error
	scanned  time.Time
	scanCost time.Duration
	// The watcher is listened to from heedAt on: as long as the scans it causes
	// find nothing, pause separates them (spacing). onNotice: the scan owed is
	// one of those.
	heedAt   time.Time
	pause    time.Duration
	onNotice bool
	// work spaces the attempts after a failure, receive those at what could
	// not be recorded of the other devices' indexes, unrecorded the scans for
	// changes that pulls go on meeting after them.
	work, receive, unrecorded retry
}

// retry spaces the attempts at what fails, each later than the one before.
type retry struct {
	at    time.Time // the next one; zero: none is planned
	delay time.Duration
}

func (t *retry) due() bool { return !time.Now().Before(t.at) }

// later plans another attempt after a failure. One made before its time,
// because something was received or asked for meanwhile, does not put off the
// one that is planned.
func (t *retry) later() {
	if !t.due() {
		return
	}
	t.delay = min(max(2*t.delay, retryMin), retryMax)
	t.at = time.Now().Add(t.delay)
}

// Debounce of file change notifications: wait for a quiet period, but never
// longer than the maximum, so that a long copy is still picked up.
const (
	debounceQuiet = 500 * time.Millisecond
	debounceMax   = 5 * time.Second
	minPause      = time.Second // spacing
	maxPause      = time.Minute
	maxRespite    = 5 * time.Minute // respite
	retryMin      = 10 * time.Second
	retryMax      = 5 * time.Minute
	busyRetry     = 2 * time.Second
	cleanupEvery  = 6 * time.Hour
)

func (n *Node) dbPath(folderID string) string {
	return filepath.Join(n.paths.StateDir, "index", folderID+".db")
}

func signal(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

// requestScan asks for a scan, to which the pull in progress gives way.
func (r *runner) requestScan() {
	signal(r.scanCh)
	if r.eng != nil {
		r.eng.Interrupt()
	}
}

func (r *runner) requestPull() { signal(r.pullCh) }

// keepWatch makes sure that the changes made in the folder are notified: the
// watch is made again after the root went away or was replaced (a disk
// unmounted, then mounted again), and completed when it misses directories.
func (r *runner) keepWatch() {
	root, err := os.Stat(r.path)
	if err != nil {
		return // gone since it was checked: the scan finds out
	}
	if r.watch != nil && (r.watch.lost() || !os.SameFile(root, r.watched)) {
		r.unwatch()
	}
	added := false
	if r.watch == nil {
		r.watch, err = startWatcher(r.path, r.eng.Excluded, func() { signal(r.noticed) })
		r.watched, added = root, err == nil
	}
	if r.watch != nil {
		var more bool
		more, err = r.watch.complete()
		added = added || more
	}
	if added {
		r.oweScan(0) // what changed there before was not notified
	}
	r.notWatching(err)
}

func (r *runner) unwatch() {
	if r.watch != nil {
		r.watch.Close()
		r.watch = nil
	}
}

// notWatching keeps why some changes are not notified, for the folder's
// state, nil when they all are.
func (r *runner) notWatching(err error) {
	msg := ""
	r.watchAt = time.Time{}
	if err != nil && !errors.Is(err, errWatchUnsupported) {
		msg = err.Error()
		r.watchAt = time.Now().Add(retryMax)
	}
	r.progMu.Lock()
	changed := r.unwatched != msg
	r.unwatched = msg
	r.progMu.Unlock()
	if changed && msg != "" {
		r.n.log.Warn("changes are not all notified", "folder", r.cfg.ID, "err", msg)
		r.n.publish(model.Event{Type: "watch-error", Folder: r.cfg.ID, Message: msg})
	}
}

// close ends what the folder held, once nothing uses it.
func (r *runner) close() {
	r.cancel()
	r.unwatch()
	if r.store != nil {
		r.store.Close()
		return
	}
	r.db.Close()
}

// interrupted returns err, or ErrNotReady when it comes from the end of the
// runner: the folder is started again.
func (r *runner) interrupted(err error) error {
	if err != nil && r.ctx.Err() != nil {
		return notReady(r.cfg.ID)
	}
	return err
}

// run is the work of the folder, until its context ends.
func (r *runner) run() {
	if r.db != nil {
		var counting sync.WaitGroup
		counting.Go(r.keepSpread)
		defer counting.Wait()
	}
	if r.cfg.Paused {
		<-r.ctx.Done()
		return
	}
	if r.vf != nil {
		r.runVault()
		return
	}
	interval := r.n.Config().Options.RescanInterval.Duration
	if r.cfg.RescanInterval.Duration > 0 {
		interval = r.cfg.RescanInterval.Duration
	}
	r.rescan = time.NewTicker(interval)
	defer r.rescan.Stop()
	cleanup := time.NewTicker(cleanupEvery)
	defer cleanup.Stop()
	next := time.NewTimer(time.Hour)
	defer next.Stop()

	r.disk.using(func() { r.eng.CleanReserved() })
	r.oweScan(0)
	for {
		r.disk.using(r.cycle)
		next.Stop()
		if at := r.nextAttempt(); !at.IsZero() {
			next.Reset(time.Until(at))
		}
		noticed := r.noticed
		if time.Now().Before(r.heedAt) {
			noticed = nil // listened to again after the attempt planned then
		}
		asked, changed := false, false
		select {
		case <-r.ctx.Done():
			return
		case <-r.scanCh:
			asked = true
		case <-noticed:
			changed = true
		case <-r.pullCh:
		case <-r.rescan.C:
			r.oweScan(0)
		case <-next.C:
		case <-cleanup.C:
			r.cleanUp()
		}
		// A pull that gave way to a scan asks to go on: the scan goes first.
		asked, changed = asked || len(r.scanCh) > 0, changed || len(noticed) > 0
		if asked || changed {
			r.debounce()
			r.oweScan(0)
			r.onNotice = !asked
		}
	}
}

// cleanUp deletes what the trash has held long enough, and forgets what the
// index holds for the untrusted nodes and none asks for any more.
func (r *runner) cleanUp() {
	r.disk.using(func() {
		if err := r.eng.CleanReserved(); err != nil {
			r.n.log.Warn("cleanup", "folder", r.cfg.ID, "err", err)
		}
	})
	keys, err := r.n.uselessKeys(r)
	if err == nil {
		_, err = r.db.ForgetVaultBlocks(keys...)
	}
	if err != nil {
		r.n.log.Warn("cleanup", "folder", r.cfg.ID, "err", err)
	}
}

// nextAttempt is when to start a cycle again without being asked to; zero:
// nothing is left to try again.
func (r *runner) nextAttempt() time.Time {
	planned := []time.Time{r.work.at, r.receive.at, r.watchAt}
	if r.scanOwed {
		planned = append(planned, r.scanAt)
	}
	if time.Now().Before(r.heedAt) {
		planned = append(planned, r.heedAt)
	}
	var next time.Time
	for _, at := range planned {
		if !at.IsZero() && (next.IsZero() || at.Before(next)) {
			next = at
		}
	}
	return next
}

// oweScan records that the folder has to be scanned, after a delay for what
// is still moving.
func (r *runner) oweScan(after time.Duration) {
	r.scanOwed, r.scanAt = true, time.Time{}
	if after > 0 {
		r.scanAt = time.Now().Add(after)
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
		case <-r.noticed:
		}
		quiet.Stop()
	}
}

// cycle synchronizes the folder as far as can be now.
func (r *runner) cycle() {
	if r.ctx.Err() == nil {
		r.attempted(r.synchronize())
	}
}

// attempted notes how an attempt went, for the folder's state, and plans the
// next one when something failed or was put off.
func (r *runner) attempted(settled bool, err error) {
	if received := r.receiveAgain(); err == nil {
		err = received
	}
	if r.ctx.Err() != nil {
		return
	}
	r.failed(err)
	if settled {
		r.work = retry{}
	} else {
		r.work.later()
	}
}

// synchronize scans, if a scan is owed, and pulls, until nothing more can be
// done now. It reports whether nothing failed or was put off. A scan that
// failed and whose next attempt is for later is still a failure: what was
// changed here is recorded nowhere, however well the pull goes.
func (r *runner) synchronize() (settled bool, err error) {
	defer func() {
		if err == nil && r.scanErr != nil {
			settled, err = false, r.scanErr
		}
	}()
	if err := r.eng.Init(); err != nil {
		// Never scanned without its root and its marker. What changes there
		// meanwhile is not notified: it is scanned once they are back,
		// before anything is received.
		r.unwatch()
		r.notWatching(nil)
		r.oweScan(0)
		return false, err
	}
	r.keepWatch()
	for round := 1; ; round++ {
		if r.scanOwed && !time.Now().Before(r.scanAt) {
			if err := r.scan(); err != nil {
				return false, err
			}
		}
		st, err := r.pull()
		if err != nil {
			return false, err
		}
		settled = st.Deferred == 0 && st.Failed == 0
		if !r.eng.RescanNeeded() {
			r.unrecorded = retry{}
			return settled, nil
		}
		// The pull met changes made here since the scan. When scans do not
		// end that, the user is writing all the time, or it is something they
		// cannot record, such as a file that cannot be read: the next ones
		// come later and later, unless a change is notified.
		if round == 4 || !r.unrecorded.at.IsZero() {
			r.unrecorded.later()
			r.oweScan(time.Until(r.unrecorded.at))
			return settled, nil
		}
		r.oweScan(0)
	}
}

// scan records the changes made here. It is owed again after a failure, or
// when a file was being written or went away meanwhile.
func (r *runner) scan() error {
	start := time.Now()
	since := start.Sub(r.scanned)
	st, err := r.eng.Scan(r.ctx)
	r.scanned = time.Now()
	r.scanCost = max(r.scanned.Sub(start)-st.Reading, 0)
	r.scanErr = nil
	if err != nil {
		r.work.later()
		r.scanAt = r.work.at
		r.scanErr = fmt.Errorf("the folder cannot be scanned: %w", err)
		return r.scanErr
	}
	r.scanOwed = false
	switch {
	case st.Changed+st.Deleted > 0:
		r.pause = 0
	case r.onNotice:
		r.pause = spacing(r.pause, r.scanCost, since)
	}
	r.heedAt, r.onNotice = r.scanned.Add(r.pause), false
	if r.eng.RescanNeeded() || st.RetryAfter > 0 {
		r.oweScan(max(st.RetryAfter, busyRetry))
	}
	return nil
}

// spacing returns how long the watcher is not listened to after a scan that it
// caused and that found nothing: a program touched a file without changing it,
// is still writing it (the engine says when to look at that one again), or a
// reception had just written it. The pause doubles at each scan of such a row,
// until they take a hundredth of the time or are a minute apart: a real change
// waits no longer. pause came before this scan, which took cost and began since
// after the end of the previous one: after a calm period, it is the first of
// another row.
func spacing(pause, cost, since time.Duration) time.Duration {
	if since > 2*maxPause {
		pause = 0
	}
	return min(max(2*pause, minPause), 100*cost, maxPause)
}

// respite is how long a reception goes on after a scan that took cost, before
// what is noticed interrupts it for another one: what it writes is noticed too.
// The scans take a tenth of the time at most, unless a change made here would
// wait for more than five minutes; then half of it at most.
func respite(cost time.Duration) time.Duration {
	return min(10*cost, max(maxRespite, cost))
}

// pull receives what the other devices have. A change made here interrupts
// it, to be scanned and sent: a first synchronization lasts hours.
func (r *runner) pull() (engine.PullStats, error) {
	ended := make(chan struct{})
	var changes sync.WaitGroup
	changes.Go(func() {
		pause := time.NewTimer(max(time.Until(r.heedAt), time.Until(r.scanned.Add(respite(r.scanCost)))))
		defer pause.Stop()
		select {
		case <-ended:
			return
		case <-pause.C:
		}
		select {
		case <-ended:
		case <-r.noticed:
			signal(r.noticed)
			r.eng.Interrupt()
		case <-r.rescan.C:
			r.requestScan()
		}
	})
	st, err := r.eng.Pull(r.ctx, r.n.model)
	close(ended)
	changes.Wait()
	r.recordPull(st, err)
	if st.Interrupted {
		r.requestPull() // it goes on after what it gave way to
	}
	// Untrusted nodes may forget other keys once everything is here.
	r.n.model.CheckPurges(r.cfg.ID)
	if err != nil {
		return st, fmt.Errorf("changes cannot be received: %w", err)
	}
	return st, nil
}

// receiveAgain asks the other devices again, later each time it fails, for
// what could not be recorded of their indexes. It returns why it was not.
func (r *runner) receiveAgain() error {
	err := r.n.model.ReceiveError(r.cfg.ID)
	switch {
	case !r.receive.due():
	case err == nil:
		r.receive = retry{}
	default:
		if !r.receive.at.IsZero() {
			r.n.model.ReceiveAgain(r.cfg.ID)
		}
		r.receive.later()
	}
	return err
}

// failed keeps why the last attempt to synchronize the folder failed, nil
// when it did not: the folder shows it until one succeeds.
func (r *runner) failed(err error) {
	msg := ""
	// The engine shows a missing root itself, for as long as it is missing,
	// and files that the system hides.
	if err != nil && !errors.Is(err, engine.ErrRootMissing) && !errors.Is(err, engine.ErrNoAccess) {
		msg = err.Error()
	}
	r.progMu.Lock()
	changed := r.failure != msg
	r.failure = msg
	r.progMu.Unlock()
	switch {
	case changed && msg != "":
		r.n.log.Warn("folder not synchronized", "folder", r.cfg.ID, "err", msg)
		r.n.publish(model.Event{Type: string(engine.EventFolderError), Folder: r.cfg.ID, Message: msg})
	case changed:
		r.n.publish(model.Event{Type: string(engine.EventFolderState), Folder: r.cfg.ID, Message: string(engine.StateIdle)})
	}
}

// failing is why the folder does not synchronize, and why some of its changes
// are not notified, empty when all is well.
func (r *runner) failing() (failure, unwatched string) {
	r.progMu.Lock()
	defer r.progMu.Unlock()
	return r.failure, r.unwatched
}

func (r *runner) recordPull(st engine.PullStats, err error) {
	r.progMu.Lock()
	defer r.progMu.Unlock()
	now := r.n.now()
	r.lastPull, r.lastStats = now, st
	if st.Applied > 0 || err == nil && st.Deferred+st.Failed == 0 {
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
