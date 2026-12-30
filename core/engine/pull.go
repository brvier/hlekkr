package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"
	"syscall"
	"time"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/brand"
	"hlekkr/core/fsys"
	"hlekkr/core/identity"
	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

// PullStats summarizes a pull.
type PullStats struct {
	Applied  int // names brought in sync
	Deferred int // waiting for a device, a rescan or a confirmation
	Failed   int // visible per-file errors
	// Held: waiting for another network, because of their size (ErrHeld);
	// neither an error nor a lack of progress.
	Held int
	// Interrupted: the pull stopped before its end (Interrupt).
	Interrupted bool
}

// errDeferred means the name must be retried later; not a user-visible error.
var errDeferred = errors.New("deferred")

const (
	tmpDir   = brand.ReservedDir + "/tmp"
	trashDir = brand.ReservedDir + "/trash"
)

// Pull applies every needed change: downloads newer versions, applies
// deletions, resolves conflicts. Nothing is overwritten or deleted without
// first moving it to the trash, and nothing that changed on disk since the
// last scan is touched.
func (f *Folder) Pull(ctx context.Context, src BlockSource) (PullStats, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var stats PullStats
	if err := f.checkRoot(); err != nil {
		return stats, err
	}
	if err := f.settleMoves(); err != nil {
		return stats, err
	}
	if err := f.refreshNeedsLocked(); err != nil {
		return stats, err
	}
	if err := f.settleUnheld(); err != nil {
		return stats, err
	}
	if f.cfg.Type == SendOnly {
		return stats, nil
	}
	needs, err := f.db.Needs()
	if err != nil {
		return stats, err
	}
	f.forgetUnwanted(needs)
	allowDeletes, err := f.deletionGuard(needs)
	if err != nil {
		return stats, err
	}
	if len(needs) == 0 {
		f.tried = tried{}
		f.dropUnused(nil, nil)
		return stats, nil
	}
	f.setState(StateSyncing)
	defer f.setState(StateIdle)

	pctx, cancel := context.WithCancel(ctx)
	defer cancel()
	f.stopPull.Store(&cancel)
	defer f.stopPull.Store(nil)
	defer f.interrupted.Store(false)

	p, err := f.newPuller(pctx, src)
	if err != nil {
		return stats, err
	}
	defer p.disk.release()
	if p.mounts, err = f.nestedMounts(); err != nil {
		return stats, err
	}

	// stays counts a name that this pull leaves as it is.
	stays := func(name string, o outcome) {
		switch o {
		case isHeld:
			stats.Held++
		case hasFailed:
			stats.Failed++
		default:
			stats.Deferred++
			p.waiting[name] = true
		}
	}
	var connected []identity.DeviceID
	if src != nil {
		connected = src.SharingPeers(f.cfg.ID)
	}
	f.tried.begin(connected, f.now(), f.db.Sequence())
	var updates, absent, deletions []index.Need
	// A directory that a file replaces, or whose own deletion does not show
	// yet as one, is only empty once the deletions are applied: it is tried
	// again after them, and is an error only then.
	var kept []index.Need
	for _, n := range needs {
		switch o := f.tried.outcome(n); {
		case o == isKept:
			kept = append(kept, n)
		case o != 0:
			stays(n.Name, o)
		case n.Deletion:
			deletions = append(deletions, n)
		case f.tried.given(n):
			updates = append(updates, n)
		default:
			absent = append(absent, n)
		}
	}
	// Parents before children; renames show up as a creation plus a
	// deletion, so creations go first and can reuse the old file's blocks,
	// even those that no connected device has.
	sortNeeds(updates, shallowFirst)
	sortNeeds(absent, shallowFirst)
	sortNeeds(deletions, deepFirst)

	last, handled := false, false
	run := func(needs []index.Need) error {
		for _, n := range needs {
			name := n.Name
			if stats.Interrupted = p.givesWay(handled); stats.Interrupted || pctx.Err() != nil {
				return nil
			}
			handled = true
			if p.batchIsDue() || n.Bytes > 8<<20 && len(p.done) > 0 { // that one takes a while
				if err := p.flush(); err != nil {
					return err
				}
			}
			// A disk unmounted meanwhile leaves its mount point, where
			// nothing must be written.
			if err := p.disk.check(); err != nil {
				return err
			}
			begun := f.now()
			err := p.handle(name)
			took := f.now().Sub(begun)
			f.tried.looked(took)
			o := itWaits
			var notEmpty notEmptyError
			waits := !allowDeletes || p.still[name]
			if last && !waits && errors.As(err, &notEmpty) {
				err = p.keepDirectory(name, err)
			}
			switch {
			case err == nil:
				stats.Applied++
				f.progressed()
				continue
			case errors.As(err, &notEmpty) && !last:
				kept = append(kept, n)
				f.tried.note(n, isKept, took)
				continue
			case errors.As(err, &notEmpty) && waits:
				stats.Deferred++
				f.tried.note(n, itWaits, took)
				continue
			case errors.Is(err, errInterrupted):
				stats.Interrupted = true
				return nil
			case errors.Is(err, ErrHeld):
				o = isHeld
			case errors.Is(err, ErrNoSource) && !f.tried.given(n):
				o = nobodyHas
			case errors.Is(err, errDeferred), errors.Is(err, ErrNoSource), errors.Is(err, context.Canceled):
			default:
				// A disk that has gone is no problem of this file.
				if err := p.disk.check(); err != nil {
					return err
				}
				o = hasFailed
				if storageError(err) {
					if err := p.missed(name); err != nil {
						return err
					}
				}
				if errors.Is(err, syscall.EXDEV) {
					err = fmt.Errorf("on another disk than the rest of the folder, where nothing can be received: %w", err)
				}
				f.pullError(name, err)
			}
			stays(name, o)
			// A deletion that waits says so to the directories above it.
			if pctx.Err() == nil && (!n.Deletion || o == hasFailed) {
				if moved := f.LastProgress().Sub(begun); moved > 0 {
					took -= moved // not in vain
				}
				f.tried.note(n, o, took)
			}
		}
		return nil
	}
	for _, names := range [][]index.Need{updates, absent} {
		if err == nil {
			err = run(names)
		}
		if err == nil {
			err = p.flush()
		}
	}
	var due []index.Need
	if err == nil && !stats.Interrupted {
		if allowDeletes {
			begun := time.Now()
			due, err = p.due(deletions)
			p.start = p.start.Add(time.Since(begun)) // not taken from their slice
		}
		stats.Deferred += len(deletions) - len(due)
	}
	if err == nil {
		err = run(due)
	}
	if err == nil {
		last = true
		sortNeeds(kept, deepFirst)
		err = run(kept)
	}
	err = cmp.Or(err, p.finish())
	stats.Applied, stats.Failed = stats.Applied-p.refused, stats.Failed+p.refused
	if err != nil {
		return stats, err
	}
	stats.Interrupted = stats.Interrupted || pctx.Err() != nil && ctx.Err() == nil
	if pctx.Err() == nil && !stats.Interrupted {
		f.tried.end(f.now())
		f.dropUnused(needs, p.copies)
	}
	if stats.Failed == 0 && stats.Deferred == 0 && stats.Held == 0 && !stats.Interrupted {
		f.stMu.Lock()
		f.lastSync = f.now()
		f.stMu.Unlock()
	}
	return stats, ctx.Err()
}

// due leaves out of the names to delete those whose content the disk, full or
// failing, did not take under another name. A file that was moved arrives as one
// to create and one to delete: without the first, its old place is all that this
// device has of it. The others have nothing to do with it, and go.
func (p *puller) due(deletions []index.Need) ([]index.Need, error) {
	unplaced := p.f.tried.unplaced
	if len(unplaced) == 0 {
		return deletions, nil
	}
	for name := range p.waiting { // for a directory that could not be made, maybe
		if err := p.missed(name); err != nil {
			return nil, err
		}
	}
	var due []index.Need
	for _, n := range deletions {
		local, err := p.f.db.Local(n.Name)
		if err != nil {
			return nil, err
		}
		if local.GetType() == pb.FileType_DIRECTORY || !unplaced[string(ContentDigest(local))] {
			due = append(due, n) // a directory only goes once it is empty
			continue
		}
		for dir := parentOf(n.Name); dir != "."; dir = parentOf(dir) {
			p.still[dir] = true
		}
	}
	return due, nil
}

// missed notes what the disk did not take under name.
func (p *puller) missed(name string) error {
	local, err := p.f.db.Local(name)
	if err != nil {
		return err
	}
	remotes, err := p.f.db.Remotes(name)
	if err != nil {
		return err
	}
	d := p.f.decide(name, local, remotes)
	p.lacks(d.winner.fi)
	for _, l := range d.losers {
		p.lacks(l.fi)
	}
	return nil
}

func (p *puller) lacks(fi *pb.FileInfo) {
	if digest := ContentDigest(fi); digest != nil {
		p.f.tried.lacks(digest)
	}
}

// indexOnItsWay reports whether the index of a connected device is still being
// received: what it says of a file may be missing here.
func (f *Folder) indexOnItsWay() bool {
	pending := f.indexPending.Load()
	return pending != nil && (*pending)()
}

func shallowFirst(a, b string) int {
	return cmp.Or(cmp.Compare(depth(a), depth(b)), strings.Compare(a, b))
}

func deepFirst(a, b string) int {
	return cmp.Or(cmp.Compare(depth(b), depth(a)), strings.Compare(a, b))
}

func sortNeeds(needs []index.Need, order func(a, b string) int) {
	slices.SortFunc(needs, func(a, b index.Need) int { return order(a.Name, b.Name) })
}

// pullSlice is how long a pull goes on after it was asked to give way
// (Interrupt), counted from its start: what changes here without a pause
// must not keep the folder from receiving anything.
var pullSlice = 10 * time.Second

// givesWay reports whether the pull must stop at this point: at once for an
// action of the user (lockNow), after its slice for a scan, and then only if
// it has progressed.
func (p *puller) givesWay(progressed bool) bool {
	return p.f.urgent.Load() > 0 ||
		progressed && p.f.interrupted.Load() && time.Since(p.start) >= pullSlice
}

// mustStop says why the pull goes no further in the file it is receiving, nil
// if it does.
func (p *puller) mustStop(progressed bool) error {
	if err := p.ctx.Err(); err != nil {
		return err
	}
	if p.givesWay(progressed) {
		return errInterrupted
	}
	return nil
}

type puller struct {
	f     *Folder
	ctx   context.Context
	src   BlockSource
	stamp string
	start time.Time
	// done are entries applied on disk and not yet in the database;
	// doneNames indexes them. They are written in batches (batchIsDue): each
	// write is a transaction with its own fsync, which costs more than a
	// small file. since is when the first one was applied, size what they
	// all hold.
	done      []*pb.FileInfo
	doneNames map[string]bool
	since     time.Time
	size      int64
	// ctimes are the change times recorded with the local entries read by
	// handle; doneCtimes those of the files of done, as they were left.
	ctimes     map[string]int64
	doneCtimes map[string]int64
	// syncDirs are directories whose new entries must reach the disk before
	// the batch is written to the database, besides those of done. placed are
	// the files of done that were synced before they took their name.
	syncDirs map[string]bool
	placed   map[string]bool
	disk     heldDisk
	// refused are how many entries the disk did not take.
	refused int
	// still are the directories that hold a file whose deletion waits.
	still map[string]bool
	// notes are the notes of replaceInTurn, of no use once syncDirs is done.
	notes []string
	// unlocked are the directories made writable by their owner for now, with
	// the permissions to give them back (unlock, relock); late are the entries
	// of those the pull received that stay so until its end, recorded once they
	// are as they say. writable are the directories that need none of this.
	unlocked map[string]fs.FileMode
	late     []*pb.FileInfo
	writable map[string]bool
	// waiting are the names this pull could not bring in sync: what they
	// should hold waits with them.
	waiting map[string]bool
	// copies are the temporary files of the conflict copies.
	copies map[string]bool
	mounts map[string][]byte // the directories on another disk (onAwayDisk)
	left   map[string]bool   // those deleted elsewhere that stay here (leaves)
	// foldCase is set when the folder's filesystem is case-insensitive;
	// dirs then caches directory listings, lowercased name -> name on disk,
	// to detect names that collide there.
	foldCase bool
	dirs     map[string]map[string]string
}

// newPuller prepares a pull, or some of its work, and holds the disk for it.
func (f *Folder) newPuller(ctx context.Context, src BlockSource) (*puller, error) {
	disk, err := f.holdDisk()
	if err != nil {
		return nil, err
	}
	folds, err := foldsCase(f.fs)
	return &puller{
		f: f, ctx: ctx, src: src, start: time.Now(), disk: disk,
		stamp:      f.trashStamp(),
		doneNames:  map[string]bool{},
		ctimes:     map[string]int64{},
		doneCtimes: map[string]int64{},
		syncDirs:   map[string]bool{},
		placed:     map[string]bool{},
		unlocked:   map[string]fs.FileMode{},
		writable:   map[string]bool{},
		waiting:    map[string]bool{},
		still:      map[string]bool{},
		copies:     map[string]bool{},
		left:       map[string]bool{},
		foldCase:   folds || err != nil, // in doubt, two files must not become one
		dirs:       map[string]map[string]string{},
	}, nil
}

// finish writes what is left of the batch and gives their permissions back to
// the directories still open, whatever stopped the pull.
func (p *puller) finish() error {
	err := p.flush() // while what these directories hold can still be opened
	if len(p.unlocked) == 0 {
		return err
	}
	if err := p.f.checkRoot(); err != nil { // even if the disk has come back meanwhile
		return err
	}
	err = cmp.Or(err, p.relock(true))
	for _, fi := range p.late {
		if err == nil {
			p.commit(fi)
		}
	}
	p.late = nil
	return cmp.Or(err, p.flush())
}

// batchIsDue reports whether what has been applied is to be recorded now.
// Until then the other devices do not know that this one has it, and if it
// stops there, the next scan takes it for changes made here.
func (p *puller) batchIsDue() bool {
	return len(p.done) >= 100 || p.size >= 64<<20 ||
		len(p.done) > 0 && p.f.now().Sub(p.since) >= time.Second
}

// flush records what has been applied, and announces it.
func (p *puller) flush() error {
	// What is on the disk now is not what this pull wrote if the disk has
	// been unmounted: nothing of the batch is recorded.
	if err := p.disk.check(); err != nil {
		return err
	}
	left, spoiled, err := p.f.durable(p.disk, p.done, p.placed, p.syncDirs)
	if err != nil {
		return err
	}
	clear(p.syncDirs)
	clear(p.placed)
	for _, note := range p.notes {
		if err := p.f.fs.Remove(note); err != nil && !fsys.IsNotExist(err) {
			return err
		}
	}
	p.notes = nil
	if len(p.done) == 0 {
		return nil
	}
	n := 0
	var lost []lostBlock
	err = p.f.db.Update(func(tx *index.Tx) (err error) {
		for _, fi := range p.done {
			if left[fi.Name] != nil {
				continue
			}
			// A file that has gone since it was put in place is recorded:
			// the next scan sees that the user deleted this version.
			if err := tx.PutLocalCtime(fi, p.doneCtimes[fi.Name]); err != nil {
				return err
			}
			n++
		}
		lost, err = p.f.spoil(tx, spoiled)
		return err
	})
	for _, fi := range p.done {
		why := left[fi.Name]
		if why != nil {
			p.f.pullError(fi.Name, why)
			p.refused++
		}
		if storageError(why) || spoiled[fi.Name] != nil {
			p.lacks(fi)
		}
	}
	p.done, p.size = p.done[:0], 0
	clear(p.doneNames)
	clear(p.doneCtimes)
	if err != nil {
		return err
	}
	for _, b := range lost {
		p.f.tell(b)
	}
	if err := p.f.refreshNeedsLocked(); err != nil {
		return err
	}
	p.f.event(EventLocalIndexChange, "", "", n)
	return nil
}

func (p *puller) commit(fi *pb.FileInfo) {
	if len(p.done) == 0 {
		p.since = p.f.now()
	}
	p.done = append(p.done, fi)
	p.doneNames[fi.Name] = true
	p.size += fi.Size
	// The file as this pull leaves it is what the entry says: its change
	// time is recorded with it, so that a scan does not read it again, and
	// sees what would be put in its place.
	if !fi.Deleted && fi.Type == pb.FileType_FILE {
		if st, err := p.f.fs.Lstat(fi.Name); err == nil && st.Mode().IsRegular() {
			p.doneCtimes[fi.Name] = fsys.ChangeTime(st)
		}
	}
	p.f.clearErrors(fi.Name)
	if _, placed := p.placed[fi.Name]; placed {
		p.f.replaced(fi.Name)
	}
	p.f.event(EventItemSynced, fi.Name, "", 0)
}

// handle re-reads the current state of a name and applies its decision.
// Only the name's own entries are read: the batch is written first if it
// holds this name. Block reuse may read stale locations; every block read
// locally is verified against its hash.
func (p *puller) handle(name string) error {
	if p.f.onAwayDisk(name, p.mounts) {
		return errDeferred
	}
	if p.doneNames[name] {
		if err := p.flush(); err != nil {
			return err
		}
	}
	defer p.relock(false) // finish tries again, and tells
	if err := p.unlock(parentOf(name), readable); err != nil {
		return err
	}
	local, ctime, err := p.f.db.LocalCtime(name)
	if err != nil {
		return err
	}
	p.ctimes[name] = ctime
	remotes, err := p.f.db.Remotes(name)
	if err != nil {
		return err
	}
	d := p.f.decide(name, local, remotes)
	switch d.kind {
	case decideUpdate:
		if d.saveLocal {
			return p.keepAndApply(name, local, d.winner, d.winner.fi.Version)
		}
		return p.applyGlobal(name, local, d.winner, d.winner.fi.Version, copyPlace{})
	case decideConflict:
		return p.resolveConflict(name, d)
	}
	// Needed when it was noted, by a folder of another type or an earlier
	// version of these rules. Another version may have come since it was read.
	if err := p.f.db.Update(func(tx *index.Tx) error { return tx.MarkDirty(name) }); err != nil {
		return err
	}
	return p.f.refreshNeedsLocked()
}

// ---------------------------------------------------------------- disk state

// matchesIndex reports whether what is on disk is what the index says,
// i.e. nothing changed since the last scan.
func (p *puller) matchesIndex(ds diskState, local *pb.FileInfo) bool {
	if !ds.exists {
		return local == nil || local.Deleted
	}
	if local == nil || local.Deleted {
		return false
	}
	switch {
	case ds.st.IsDir():
		return local.Type == pb.FileType_DIRECTORY
	case ds.st.Mode()&fs.ModeSymlink != 0:
		return local.Type == pb.FileType_SYMLINK && local.SymlinkTarget == ds.target
	case ds.st.Mode().IsRegular():
		// A change time that moved: the file may be another one of the same
		// size and the same date, which a scan has to read first.
		seen, now := p.ctimes[local.Name], fsys.ChangeTime(ds.st)
		return local.Type == pb.FileType_FILE && local.Size == ds.st.Size() &&
			p.f.sameDate(local.ModifiedNs, modified(ds.st)) &&
			(seen == 0 || now == 0 || seen == now) || p.f.cutShort(local, seen, ds.st)
	}
	return false
}

// diskHasContent reports whether the data on disk equals fi's. It is an error
// only if the pull stops before a file has been read.
func (p *puller) diskHasContent(name string, ds diskState, fi *pb.FileInfo) (bool, error) {
	switch {
	case !ds.exists:
		return fi.Deleted, nil
	case fi.Deleted:
		return false, nil
	case ds.st.IsDir():
		return fi.Type == pb.FileType_DIRECTORY, nil
	case ds.st.Mode()&fs.ModeSymlink != 0:
		return fi.Type == pb.FileType_SYMLINK && fi.SymlinkTarget == ds.target, nil
	case ds.st.Mode().IsRegular() && fi.Type == pb.FileType_FILE && ds.st.Size() == fi.Size:
		same := p.f.fileMatchesBlocks(p.ctx, name, fi.Size, fi.Blocks) &&
			p.f.stateOf(name) == stateOf(ds.st) // not written while it was read
		return same, p.ctx.Err()
	}
	return false, nil
}

// stillHas reports whether the file name, whose change time is ctime, has the
// content of fi.
func (p *puller) stillHas(name string, ctime int64, fi *pb.FileInfo) bool {
	st, err := p.f.fs.Lstat(name)
	if err != nil || !st.Mode().IsRegular() || fsys.ChangeTime(st) != ctime {
		return false
	}
	blocks, err := p.f.hashSteady(p.ctx, name, st, p.f.progressed)
	return err == nil && sameBlocks(blocks, fi.Blocks)
}

// whole reports whether the disk still has the content of local, which is also
// that of fi: otherwise it is received again. Nobody may know yet that some of
// it is lost. Once the date or the permissions of a file have changed, a scan
// reads it, and would take what is left of it for a change of its user's: it
// is read before they do. Without change times, as on a phone, no scan does.
func (p *puller) whole(local *pb.FileInfo, ds diskState, fi *pb.FileInfo) (bool, error) {
	if local.Deleted || local.Type != pb.FileType_FILE {
		return true, nil
	}
	f, ctime := p.f, p.ctimes[local.Name]
	if f.isLost(local, ctime) || local.Size != ds.st.Size() {
		return false, nil
	}
	perm := f.permToGive(fi, false)
	if fsys.ChangeTime(ds.st) == 0 ||
		(perm == 0 || perm == ds.st.Mode().Perm()) && f.sameDate(fi.ModifiedNs, modified(ds.st)) {
		return true, nil
	}
	blocks, err := f.hashSteady(p.ctx, local.Name, ds.st, f.progressed)
	switch {
	case errors.Is(err, errBusy):
		return false, f.scanFirst(local.Name)
	case p.ctx.Err() != nil:
		return false, p.ctx.Err()
	case errors.Is(err, fs.ErrPermission), err == nil && sameBlocks(blocks, fi.Blocks):
		return true, nil
	case err != nil:
		err = notRead(err)
	default:
		err = errLost
	}
	f.unreadable(local, ctime, anyBlock, err)
	return false, nil
}

// ---------------------------------------------------------------- apply

// applyGlobal brings name to the state of the winning version g and records
// it locally with the given version. What name holds goes to keepAs, the place
// of a conflict copy, or to the trash if keepAs is empty.
func (p *puller) applyGlobal(name string, local *pb.FileInfo, g candidate, version *pb.Vector, keepAs copyPlace) error {
	f, fi := p.f, g.fi
	if local.GetInvalid() && index.VectorEqual(local.GetVersion(), fi.Version) {
		// A change of a receive-only folder that is undone: the permissions
		// given here stay, they may keep it from the other users of this
		// device.
		fi = proto.Clone(fi).(*pb.FileInfo)
		fi.Permissions = 0
	}
	record := func() {
		rec := proto.Clone(g.fi).(*pb.FileInfo)
		rec.Version = index.Clone(version)
		rec.Invalid = false
		if _, open := p.unlocked[name]; open {
			p.late = append(p.late, rec)
			return
		}
		p.commit(rec)
	}
	ds, err := f.diskState(name)
	if fi.Deleted && !ds.exists && f.inPlaceOf(parentOf(name)) != "" {
		record() // a file or a link has taken the place of its directory
		return nil
	}
	if err != nil {
		return err
	}
	if err := p.checkCase(name, ds.exists); err != nil {
		return err
	}
	// asItIs records fi for a name that already holds its content: only its
	// date and its permissions may have to change.
	asItIs := func() error {
		if err := p.setMetadata(name, fi, ds.st); err != nil {
			return err
		}
		record()
		if ds.exists && ds.st.Mode().IsRegular() {
			// What the user writes at that very moment gets this date too: it
			// is looked at once more. Recorded with the change time it had
			// before, a file is read again by the next scan.
			was, is := fsys.ChangeTime(ds.st), p.doneCtimes[name]
			if is != was && !p.stillHas(name, is, fi) {
				p.doneCtimes[name] = was
			}
		}
		return nil
	}

	if !p.matchesIndex(ds, local) {
		// Something on disk that the index does not know about (new or
		// modified since the last scan). Adopt it only if it already is the
		// wanted content; otherwise let a scan record it first.
		if same, err := p.diskHasContent(name, ds, fi); err != nil {
			return err
		} else if same {
			return asItIs()
		}
		if local.GetDeleted() && ds.exists && ds.st.IsDir() {
			switch kept, err := f.keptForExcluded(name, p.left); {
			case err != nil || !kept:
			case fi.Deleted:
				record()
				return nil
			default:
				return errors.New("a directory stays here under this name, for the excluded files it holds")
			}
		}
		return f.scanFirst(name)
	}

	// The local content already is the wanted one (e.g. conflict between
	// identical contents): only metadata and version change.
	if local != nil && sameContent(local, fi) && (ds.exists || fi.Deleted) {
		whole, err := p.whole(local, ds, fi)
		if err != nil {
			return err
		}
		if whole || len(g.devices) == 0 {
			return asItIs()
		}
	}

	if fi.Deleted {
		if ds.exists {
			if err := p.takeAway(name, ds, keepAs.name); err != nil {
				return err
			}
		}
		record()
		return nil
	}
	if !ds.exists {
		if err := refusedName(name); err != nil {
			return err
		}
		if err := p.blocked(name); err != nil {
			return err
		}
	}
	tmp := ""
	if fi.Type != pb.FileType_DIRECTORY || ds.exists || !f.noPerm() {
		if tmp, err = p.prepare(name, fi, g.devices); err != nil {
			return err
		}
		// Receiving a file may take hours: what was true before it is
		// looked at again.
		if err := p.disk.check(); err != nil {
			return err
		}
		if ds, err = f.diskState(name); err != nil {
			return err
		}
		if !p.matchesIndex(ds, local) {
			return f.scanFirst(name)
		}
	}
	if err := p.unlock(parentOf(name), writable); err != nil {
		return err
	}
	asSynced := true // the file is still as download left it
	switch {
	case !ds.exists:
		err = p.place(tmp, name)
	case ds.st.IsDir():
		err = p.replaceDir(tmp, name)
	default:
		if f.permToGive(fi, false) == 0 && fi.Type == pb.FileType_FILE && ds.st.Mode().IsRegular() {
			// The permissions of a file are this device's own, or known to
			// it only: they outlive its content. Some storages refuse: they
			// have none.
			f.fs.Chmod(tmp, ds.st.Mode().Perm())
			asSynced = false
		}
		dst := keepAs.name
		if dst == "" {
			dst, err = f.trashPath(name, p.stamp)
		} else {
			err = p.vacate(keepAs)
		}
		if err != nil {
			return err
		}
		err = p.replace(tmp, name, dst, ds)
	}
	if err != nil {
		return err
	}
	delete(f.partials, tmp)
	if fi.Type == pb.FileType_DIRECTORY {
		if err := p.setMetadata(name, fi, nil); err != nil {
			return err
		}
	}
	p.placed[name] = asSynced
	record()
	return nil
}

// keepAndApply applies g to a file changed here in a receive-only folder:
// what the file holds, which no other device has, becomes a conflict copy.
func (p *puller) keepAndApply(name string, local *pb.FileInfo, g candidate, version *pb.Vector) error {
	var keepAs copyPlace
	if !local.Deleted && local.Type != pb.FileType_DIRECTORY && !sameContent(local, g.fi) {
		var err error
		if keepAs, err = p.conflictCopy(name, local, g.fi); err != nil {
			return err
		}
	}
	if err := p.applyGlobal(name, local, g, version, keepAs); err != nil {
		return err
	}
	p.announceCopy(keepAs.name, name)
	return nil
}

// resolveConflict keeps every losing version as a conflict copy, puts the
// winner in place and records the merged version (SPEC.md §8).
func (p *puller) resolveConflict(name string, d decision) error {
	w := d.winner.fi
	local := d.local
	for _, l := range d.losers {
		if l.fi.Deleted {
			continue
		}
		p.copies[tmpName(conflictNameAlt(name, l.fi))] = true
		// Its copy would go where the other name is.
		ds, err := p.f.diskState(name)
		if err == nil {
			err = p.checkCase(name, ds.exists)
		}
		if err != nil {
			return err
		}
	}
	// Nothing is touched before the winner is here: a file that left its
	// name for a version nobody connected has would be missing, and the next
	// scan would spread its deletion.
	if !d.winner.local && !w.Deleted && w.Type == pb.FileType_FILE && (local == nil || !sameContent(local, w)) {
		if _, err := p.download(name, w, d.winner.devices); err != nil {
			return err
		}
	}
	saved := []*pb.FileInfo{w}
	var keepAs copyPlace // of the copy that keeps the local version
	var there []string   // the copies that keep a version already
	for _, l := range d.losers {
		fi := l.fi
		if fi.Deleted || fi.Type == pb.FileType_DIRECTORY ||
			slices.ContainsFunc(saved, func(s *pb.FileInfo) bool { return sameContent(s, fi) }) {
			continue
		}
		saved = append(saved, fi)
		place, err := p.conflictCopy(name, fi, w)
		switch {
		case err != nil:
			return err
		case place.name == "":
			there = append(there, place.there)
		case l.local && (len(l.devices) == 0 || !p.f.isLost(local, p.ctimes[name])):
			keepAs = place
		default: // or what is left of a damaged file would pass for that version
			if err := p.materialize(place, fi, l.devices); err != nil {
				return err
			}
			p.announceCopy(place.name, name)
		}
	}
	version := d.merged
	if d.renew {
		version = p.f.nextVersion(version)
	}
	if err := p.applyGlobal(name, local, d.winner, version, keepAs); err != nil {
		return err
	}
	p.announceCopy(keepAs.name, name)
	for _, cname := range there {
		if err := p.keepCopy(cname); err != nil {
			return err
		}
	}
	return nil
}

// keepCopy gives a version of its own to a conflict copy that was there already
// and that now keeps a version again. Whoever settled the first conflict may
// have deleted it: that deletion, known here or still to come, was decided
// before this conflict, and no longer takes the copy away, as if its user had
// put it back (putBack).
func (p *puller) keepCopy(cname string) error {
	f := p.f
	if f.cfg.Type == ReceiveOnly {
		return nil // it says nothing to the others
	}
	if p.doneNames[cname] {
		if err := p.flush(); err != nil {
			return err
		}
	}
	local, ctime, err := f.db.LocalCtime(cname)
	if err != nil || local == nil || local.Deleted || local.Invalid {
		return err // new for the next scan
	}
	p.ctimes[cname] = ctime
	if ds, err := f.diskState(cname); err != nil || !p.matchesIndex(ds, local) {
		return err // the next scan says what became of it
	}
	remotes, err := f.db.Remotes(cname)
	if err != nil {
		return err
	}
	before := []*pb.Vector{local.Version}
	for _, r := range remotes {
		if r.File.Deleted && !r.File.Invalid {
			before = append(before, r.File.Version)
		}
	}
	rec := proto.Clone(local).(*pb.FileInfo)
	rec.Version = f.nextVersion(index.Merge(before...))
	rec.Ancestors = withAncestor(rec.Ancestors, ContentDigest(local))
	p.commit(rec)
	return nil
}

// announceCopy tells that cname, unless empty, now keeps a version of name.
// It does not when the user had just removed that version himself.
func (p *puller) announceCopy(cname, name string) {
	if cname == "" {
		return
	}
	if _, err := p.f.fs.Lstat(cname); fsys.IsNotExist(err) {
		return
	}
	// The copy is a new local file: index it right away rather than at the
	// next notification or periodic rescan.
	p.f.requestRescan()
	p.f.event(EventConflict, cname, "conflict with "+name, 0)
}

// copyPlace is the name that a conflict copy is to take, empty when a copy
// exists already: there is its name. was is what has the place until then, if
// anything: the winner, which waits there since a crash (replace), here or on
// the device that sent it, and is about to have its own name.
type copyPlace struct {
	name  string
	was   diskState
	there string
}

// conflictCopy chooses the place of the conflict copy of loser, empty when a
// copy holds it already: another device made it, or this one before it was
// interrupted. A name taken by something else, such as a copy the user has
// edited since, is left alone.
func (p *puller) conflictCopy(name string, loser, winner *pb.FileInfo) (copyPlace, error) {
	for i := range maxCopyNames {
		cname := conflictNameN(name, loser, i)
		cs, err := p.f.diskState(cname)
		if err != nil {
			return copyPlace{}, err
		}
		if !cs.exists {
			return copyPlace{name: cname}, nil
		}
		if kept, err := p.diskHasContent(cname, cs, loser); err != nil || kept {
			return copyPlace{there: cname}, err
		}
		if cs.st.IsDir() {
			continue
		}
		if waits, err := p.diskHasContent(cname, cs, winner); err != nil {
			return copyPlace{}, err
		} else if waits {
			return copyPlace{name: cname, was: cs}, nil
		}
	}
	return copyPlace{}, fmt.Errorf("no free name for a conflict copy of %s", name)
}

// vacate frees the place of a conflict copy that is ready to take it, and not
// before: if the copy does not come, the next scan would spread the deletion of
// what was there.
func (p *puller) vacate(c copyPlace) error {
	if !c.was.exists {
		return nil
	}
	return p.trash(c.name, c.was)
}

// materialize writes version fi of a file under another name (conflict copy
// of a remote losing version).
func (p *puller) materialize(c copyPlace, fi *pb.FileInfo, devices []identity.DeviceID) error {
	// Not received where the winner is, nor under c.name, which another
	// attempt may choose differently.
	tmp, err := p.prepare(conflictNameAlt(fi.Name, fi), fi, devices)
	if err != nil {
		return err
	}
	if err := p.disk.check(); err != nil {
		return err
	}
	if err := p.vacate(c); err != nil {
		return err
	}
	if err := p.place(tmp, c.name); err != nil {
		return err
	}
	delete(p.f.partials, tmp)
	return nil
}

// prepare makes what name must hold under a temporary name, complete and on
// the disk: nothing of the folder moves before that.
func (p *puller) prepare(name string, fi *pb.FileInfo, devices []identity.DeviceID) (string, error) {
	if fi.Type == pb.FileType_FILE {
		return p.download(name, fi, devices)
	}
	tmp := strings.TrimSuffix(tmpName(name), ".tmp") + ".new"
	if err := p.f.makeReserved(tmpDir); err != nil {
		return "", err
	}
	if err := p.f.fs.Remove(tmp); err != nil && !fsys.IsNotExist(err) {
		return "", err
	}
	if fi.Type == pb.FileType_DIRECTORY {
		if err := p.f.fs.Mkdir(tmp, 0o755); err != nil {
			return "", err
		}
		// It has its permissions when it takes its name: any others, if this
		// stops in between, would be taken for a change made here.
		if perm := p.f.permToGive(fi, true); perm != 0 {
			return tmp, p.f.fs.Chmod(tmp, perm|0o700)
		}
		return tmp, nil
	}
	if err := p.f.fs.Symlink(fi.SymlinkTarget, tmp); err != nil {
		return "", fmt.Errorf("cannot create symlink: %w", err)
	}
	return tmp, nil
}

// place gives name, which nothing holds, to the entry made at tmp, or to a
// new directory if tmp is empty.
func (p *puller) place(tmp, name string) error {
	if err := p.ensureParent(name); err != nil {
		return err
	}
	if err := p.unlock(parentOf(name), writable); err != nil {
		return err
	}
	p.syncDirs[parentOf(name)] = true
	var err error
	if tmp == "" {
		err = p.f.fs.Mkdir(name, 0o755)
	} else {
		err = p.f.fs.RenameNoReplace(tmp, name)
	}
	if fsys.IsExist(err) {
		p.f.requestRescan() // the user has just made it
		return errDeferred
	}
	if err != nil {
		return fmt.Errorf("cannot create file: %w", err)
	}
	return nil
}

// setMetadata gives name the permissions and the date of fi. was is the entry
// as it was looked at, whose own are left alone if they are the same, or nil
// for one that this pull has just made.
func (p *puller) setMetadata(name string, fi *pb.FileInfo, was fs.FileInfo) error {
	if fi.Deleted || fi.Type == pb.FileType_SYMLINK {
		return nil
	}
	if perm := p.f.permToGive(fi, was == nil); perm != 0 {
		_, open := p.unlocked[name]
		delete(p.unlocked, name)
		delete(p.writable, name)
		if fi.Type == pb.FileType_DIRECTORY && perm&readable != readable {
			// What it holds comes after it: these permissions come last.
			p.unlocked[name] = perm
			perm |= writable
		}
		if was == nil || open || was.Mode().Perm() != perm {
			if err := p.f.fs.Chmod(name, perm); err != nil {
				return err
			}
		}
	}
	if fi.Type == pb.FileType_FILE && (was == nil || !p.f.sameDate(fi.ModifiedNs, modified(was))) {
		return p.f.fs.Chtimes(name, time.Unix(0, fi.ModifiedNs))
	}
	return nil
}

// What the owner of a directory needs to look at what it holds, and to change
// it.
const (
	readable = 0o500
	writable = 0o700
)

// unlock gives the owner of a directory these permissions when its own say
// otherwise: what it holds still has to follow the other devices. That is seen
// by those who watch the directory, and by a scan if the computer stops there:
// it is done right before what needs it, and undone right after (relock).
func (p *puller) unlock(dir string, need fs.FileMode) error {
	if dir == "." || p.writable[dir] {
		return nil
	}
	if err := p.unlock(parentOf(dir), readable); err != nil {
		return err
	}
	if _, open := p.unlocked[dir]; open {
		return nil
	}
	st, err := p.f.fs.Lstat(dir)
	if err != nil || !st.IsDir() {
		return nil // about to be made, or reported by what needs it
	}
	mode := st.Mode().Perm()
	if mode&writable == writable {
		p.writable[dir] = true
		return nil
	}
	if mode&need == need {
		return nil
	}
	switch err := p.f.fs.Chmod(dir, mode|writable); {
	case errors.Is(err, fs.ErrPermission):
		return nil // it is someone else's, who may have let us in
	case err != nil:
		return err
	}
	p.unlocked[dir] = mode
	return nil
}

// relock gives their permissions back to the directories that were opened. One
// that even its owner cannot look into stays open until the last, at the end
// of the pull: what the batch holds of it is still to be synced.
func (p *puller) relock(last bool) (err error) {
	for _, dir := range slices.SortedFunc(maps.Keys(p.unlocked), deepFirst) {
		mode := p.unlocked[dir]
		if !last && mode&readable != readable {
			continue
		}
		if cerr := p.f.fs.Chmod(dir, mode); cerr != nil && !fsys.IsNotExist(cerr) {
			err = cmp.Or(err, cerr)
			continue
		}
		p.syncDirs[dir] = true
		delete(p.unlocked, dir)
	}
	return err
}

func (p *puller) ensureParent(name string) error {
	if err := p.blocked(name); err != nil {
		return err
	}
	dir := parentOf(name)
	if _, err := p.f.fs.Lstat(dir); !fsys.IsNotExist(err) {
		return err
	}
	return p.makeParent(dir)
}

// blocked returns an error when what is above name is not a directory here:
// nothing can be put there.
func (p *puller) blocked(name string) error {
	waits := false
	for dir := parentOf(name); dir != "."; dir = parentOf(dir) {
		waits = waits || p.waiting[dir]
		st, err := p.f.fs.Lstat(dir)
		switch {
		case err != nil:
			continue // nothing there
		case st.IsDir():
			return nil
		case waits:
			return errDeferred // what replaces it by a directory waits too
		}
		return fmt.Errorf("parent %s is not a directory here: rename it, for what the others have in the directory to come", dir)
	}
	return nil
}

// foldsCase reports whether root finds an entry under a name that differs
// from its own only by case: the mount marker, which every folder holds, is
// looked up in capitals. An error says that the disk does not tell.
func foldsCase(root fsys.FS) (bool, error) {
	upper := strings.ToUpper(brand.MountMarker)
	if upper == brand.MountMarker {
		return false, nil
	}
	_, err := root.Lstat(upper)
	if fsys.IsNotExist(err) {
		return false, nil
	}
	return err == nil, err
}

// makeParent makes dir, which something received is about to be put in, as
// its own entry says. Its permissions may be there to keep the others out: a
// directory open to all would show them what it holds, and the next scan would
// open it on every device.
func (p *puller) makeParent(dir string) error {
	f := p.f
	local, err := f.db.Local(dir)
	if err != nil {
		return err
	}
	remotes, err := f.db.Remotes(dir)
	if err != nil {
		return err
	}
	d := f.decide(dir, local, remotes)
	if d.kind != decideNone && !d.winner.fi.Deleted {
		return errDeferred // it is to be received too: it comes first
	}
	fi := local
	switch {
	case fi != nil && !fi.Deleted && fi.Type != pb.FileType_DIRECTORY:
		f.requestRescan() // the user has just removed what had this name
		return errDeferred
	case fi == nil || fi.Deleted:
		// Deleted by someone who did not know that it was to hold more: the
		// others say what it was.
		fi = nil
		for _, r := range remotes {
			if g := r.File; !g.Deleted && g.Type == pb.FileType_DIRECTORY && (fi == nil || openness(g) < openness(fi)) {
				fi = g
			}
		}
	}
	if fi == nil {
		if f.indexOnItsWay() {
			return errDeferred // its entry may still come
		}
		fi = &pb.FileInfo{Type: pb.FileType_DIRECTORY}
	}
	tmp := ""
	if !f.noPerm() {
		if tmp, err = p.prepare(dir, fi, nil); err != nil {
			return err
		}
	}
	if err := p.place(tmp, dir); err != nil {
		return err
	}
	return p.setMetadata(dir, fi, nil)
}

// checkCase refuses name when, on a case-insensitive filesystem, one of its
// elements would land on an entry that differs from it only by case: the two
// are distinct files elsewhere and the same one here (SPEC.md §8). exists
// says whether name itself is on disk; when it is not, its last element has
// nothing to collide with. A case-sensitive filesystem holds both names, and
// nothing is checked there.
func (p *puller) checkCase(name string, exists bool) error {
	if !p.foldCase {
		return nil
	}
	parts := strings.Split(name, "/")
	if !exists {
		parts = parts[:len(parts)-1]
	}
	dir := "."
	for _, part := range parts {
		onDisk, err := p.diskName(dir, part)
		if err != nil {
			return err
		}
		if onDisk != part {
			return fmt.Errorf("name collides with %q on a case-insensitive filesystem", path.Join(dir, onDisk))
		}
		dir = path.Join(dir, part)
	}
	return nil
}

// diskName returns the name under which dir holds base, base itself when
// dir holds it in no case. The listing is cached for the pull and read again
// when it does not hold base as is: it may predate an entry made or renamed
// since. A name it does not hold is about to be made: it goes in the cache,
// so that the next entries of a new directory do not read its parent again.
func (p *puller) diskName(dir, base string) (string, error) {
	low := strings.ToLower(base)
	if m, ok := p.dirs[dir]; ok && m[low] == base {
		return base, nil
	}
	entries, err := p.f.fs.ReadDir(dir)
	if err != nil && !isAbsent(err) { // a file in place of dir holds nothing
		return "", err
	}
	m := make(map[string]string, len(entries))
	for _, e := range entries {
		m[strings.ToLower(e.Name())] = e.Name()
	}
	p.dirs[dir] = m
	if onDisk, ok := m[low]; ok {
		return onDisk, nil
	}
	m[low] = base
	return base, nil
}

// takeAway empties a name: a directory goes when nothing is left in it, a
// file or a symlink goes to keepAs or, if that is empty, to the trash.
func (p *puller) takeAway(name string, ds diskState, keepAs string) error {
	if !ds.st.IsDir() && keepAs == "" && !p.f.allowDeletion(name) {
		for dir := parentOf(name); dir != "."; dir = parentOf(dir) {
			p.still[dir] = true
		}
		return errDeferred
	}
	if err := p.unlock(parentOf(name), writable); err != nil {
		return err
	}
	switch {
	case ds.st.IsDir():
		if err := p.removeDir(name); !p.leaves(name, err) {
			return err
		}
		return nil
	case keepAs != "":
		p.syncDirs[parentOf(name)] = true
		return p.f.moveAway(name, keepAs, ds)
	}
	if err := p.trash(name, ds); err != nil {
		return err
	}
	p.doneCtimes[name] = p.f.deletionDone(name)
	return nil
}

// trash moves a file or symlink, which holds what was describes, to the
// trash. The move reaches the disk with the batch.
func (p *puller) trash(name string, was diskState) error {
	dst, err := p.f.trashPath(name, p.stamp)
	if err != nil {
		return err
	}
	if err := p.unlock(parentOf(name), writable); err != nil {
		return err
	}
	p.syncDirs[parentOf(name)], p.syncDirs[parentOf(dst)] = true, true
	return p.f.moveAway(name, dst, was)
}

// notEmptyError is why a directory that is to go stays: first is one of the
// names it still holds.
type notEmptyError struct{ first string }

func (e notEmptyError) Error() string { return "directory not empty, kept: contains " + e.first }

// replaceDir puts the entry made at tmp in place of a directory that holds
// nothing any more.
func (p *puller) replaceDir(tmp, name string) error {
	f := p.f
	entries, err := f.fs.ReadDir(name)
	if err != nil {
		return err
	}
	if len(entries) > 0 && !p.trashMacMetadata(name) {
		return notEmptyError{entries[0].Name()}
	}
	made, err := f.diskState(tmp)
	if err != nil {
		return err
	}
	if f.fs.Exchange(tmp, name) != nil {
		// One after the other. A crash in between makes the scan see the
		// directory deleted: it held nothing, and a file wins over that.
		if err := p.removeDir(name); err != nil {
			return err
		}
		return p.place(tmp, name)
	}
	p.syncDirs[parentOf(name)] = true
	if err := f.fs.Rmdir(tmp); err != nil {
		f.requestRescan() // the user has just put something in it
		if err := f.fs.Exchange(tmp, name); err != nil {
			return err
		}
		return p.takeBack(tmp, tmp, name, made)
	}
	delete(p.unlocked, name)
	delete(p.writable, name)
	return nil
}

// removeDir removes a directory that holds nothing any more, or only what
// macOS left in it.
func (p *puller) removeDir(name string) error {
	p.syncDirs[parentOf(name)] = true
	err := p.f.fs.Rmdir(name)
	if err != nil && p.trashMacMetadata(name) {
		err = p.f.fs.Rmdir(name)
	}
	if err == nil || fsys.IsNotExist(err) {
		delete(p.unlocked, name)
		delete(p.writable, name)
		return nil
	}
	if entries, _ := p.f.fs.ReadDir(name); len(entries) > 0 {
		return notEmptyError{entries[0].Name()}
	}
	return err
}

// trashMacMetadata moves to the trash what macOS left in dir, when there is
// nothing else in it, and reports whether it did: these files are not
// synchronized, and would keep on this device a directory deleted elsewhere.
func (p *puller) trashMacMetadata(dir string) bool {
	entries, err := p.f.fs.ReadDir(dir)
	if err != nil || len(entries) == 0 {
		return false
	}
	for _, e := range entries {
		if e.IsDir() || !isMacMetadata(e.Name()) {
			return false
		}
	}
	for _, e := range entries {
		name := path.Join(dir, e.Name())
		if ds, err := p.f.diskState(name); err != nil || !ds.exists || p.trash(name, ds) != nil {
			return false
		}
	}
	return true
}
