package engine

import (
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"
	"time"

	"golang.org/x/text/unicode/norm"

	"hlekkr/core/fsys"
	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

// ScanStats summarizes a scan.
type ScanStats struct {
	Changed int // new or modified entries
	Deleted int // entries newly marked deleted
	Busy    int // files skipped: being written, or gone since they were listed
	// RetryAfter is when to look again at those being written, 0 if there are
	// none (writing).
	RetryAfter time.Duration
	// Reading is the time spent on the contents of the files that changed:
	// the next scan does not read them again.
	Reading time.Duration
}

const (
	scanBatch = 500
	// deletionBatch entries are written once the walk is over. Another
	// device may receive a batch before the next one: it must be far more
	// than what makes that device ask its user (Config.MassDeleteMax), or a
	// mass deletion would go through a part at a time.
	deletionBatch = 20 * scanBatch
	// scanPage is how many entries of the index a scan reads at once.
	scanPage = 1000
)

// indexCursor reads the local index in the order of its names, a page at a
// time, as a scan walks the folder in that same order.
type indexCursor struct {
	db      *index.DB
	missing func(index.LocalEntry) error // an entry the walk went past
	page    []index.LocalEntry
	i       int
	after   string
	done    bool
}

// peek returns the next entry, nil at the end of the index. The end is
// final: what the scan itself writes after it is not read.
func (c *indexCursor) peek() (*index.LocalEntry, error) {
	if c.i == len(c.page) && !c.done {
		page, more, err := c.db.LocalAfter(c.after, scanPage)
		if err != nil {
			return nil, err
		}
		c.page, c.i, c.done = page, 0, !more
		if len(page) > 0 {
			c.after = page[len(page)-1].Info.Name
		}
	}
	if c.i == len(c.page) {
		return nil, nil
	}
	return &c.page[c.i], nil
}

// take moves to name: the entries before it are reported missing, and its
// own, if there is one, is returned with the change time recorded.
func (c *indexCursor) take(name string) (*pb.FileInfo, int64, error) {
	for {
		e, err := c.peek()
		if err != nil || e == nil {
			return nil, 0, err
		}
		switch d := strings.Compare(e.Info.Name, name); {
		case d < 0:
			c.i++
			if err := c.missing(*e); err != nil {
				return nil, 0, err
			}
		case d == 0:
			c.i++
			return e.Info, e.Ctime, nil
		default:
			return nil, 0, nil
		}
	}
}

// rest reports what is left of the index as missing.
func (c *indexCursor) rest() error {
	for {
		e, err := c.peek()
		if err != nil || e == nil {
			return err
		}
		c.i++
		if err := c.missing(*e); err != nil {
			return err
		}
	}
}

// Scan walks the folder and records local changes in the index, each with a
// new version. It never modifies the filesystem.
func (f *Folder) Scan(ctx context.Context) (ScanStats, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var stats ScanStats
	if err := f.checkRoot(); err != nil {
		return stats, err
	}
	disk, err := f.holdDisk()
	if err != nil {
		return stats, err
	}
	defer disk.release()
	f.setState(StateScanning)
	defer f.setState(StateIdle)
	f.stMu.Lock()
	f.scanGen++
	f.stMu.Unlock()

	// The index is not loaded: it is read a page at a time in the order of
	// its names, and the folder is walked in that same order, so that the
	// two are compared as they go (docs/DECISIONS.md D65). An entry of the
	// index the walk goes past without meeting it has no file any more.
	// Held in memory: a page, the directories being walked, and the names
	// of the files that are gone.
	var unknown []string // subtrees that could not be read: never infer deletions there
	underUnknown := func(name string) bool {
		for _, u := range unknown {
			if name == u || strings.HasPrefix(name, u+"/") {
				return true
			}
		}
		return false
	}
	// Where a crash cut a replacement in two, what the name held waits
	// elsewhere until the next pull gives it back (settleMoves).
	notes, err := f.unsettledMoves()
	if err != nil {
		return stats, err
	}
	unsettled := map[string]bool{}
	for _, n := range notes {
		unsettled[n.Name], unsettled[n.To] = true, true
	}
	mounted, err := f.newMounts(disk)
	if err != nil {
		return stats, err
	}
	// First: what is put under a name deleted elsewhere is then met as a
	// change made after that deletion.
	if err := f.refreshNeedsLocked(); err != nil {
		return stats, err
	}
	if err := f.settleUnheld(); err != nil {
		return stats, err
	}

	// batch holds new entries, and names that only have a change time to
	// remember (fi nil).
	type scanned struct {
		name  string
		typ   pb.FileType
		fi    *pb.FileInfo
		ctime int64
	}
	var batch []scanned
	var since time.Time // when the first of them was added
	var size int64      // what their files hold
	add := func(s scanned) {
		if len(batch) == 0 {
			since = f.now()
		}
		batch = append(batch, s)
	}
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		// What was read is what the folder holds only if it is still there.
		if err := disk.check(); err != nil {
			return err
		}
		var entries []*pb.FileInfo
		for _, s := range batch {
			if s.ctime != ctimeExcluded { // which says nothing of the disk
				entries = append(entries, cmp.Or(s.fi, &pb.FileInfo{Name: s.name, Type: s.typ}))
			}
		}
		left, spoiled, err := f.durable(disk, entries, nil, nil)
		if err != nil {
			return err
		}
		var lost []lostBlock
		err = f.db.Update(func(tx *index.Tx) (err error) {
			for _, s := range batch {
				if _, out := left[s.name]; out {
					continue
				}
				var err error
				if s.fi != nil {
					err = tx.PutLocalCtime(s.fi, s.ctime)
				} else {
					err = tx.SetCtime(s.name, s.ctime)
				}
				if err != nil {
					return err
				}
			}
			lost, err = f.spoil(tx, spoiled)
			return err
		})
		if err != nil {
			return err
		}
		for _, b := range lost {
			f.tell(b)
		}
		for _, s := range batch {
			err, out := left[s.name]
			switch {
			case err != nil:
				f.scanError(s.name, err)
			case out || s.fi == nil:
			case s.fi.Deleted:
				stats.Deleted++
			default:
				stats.Changed++
			}
		}
		batch, size = batch[:0], 0
		return nil
	}
	// announce tells the other devices what has been recorded since it last
	// did.
	announced := 0
	announce := func() error {
		if err := f.refreshNeedsLocked(); err != nil {
			return err
		}
		if n := stats.Changed + stats.Deleted; n > announced {
			f.event(EventLocalIndexChange, "", "", n-announced)
			announced = n
		}
		return nil
	}
	// due reports whether what has been read is to be recorded before a file
	// of n bytes is. The first scan of a large folder takes hours: stopped,
	// it does not start again from the beginning, and the other devices do
	// not wait for its end.
	due := func(n int64) bool {
		return len(batch) >= scanBatch ||
			len(batch) > 0 && (size+n > 256<<20 || f.now().Sub(since) >= 5*time.Second)
	}

	var gone []string
	cur := &indexCursor{db: f.db, missing: func(e index.LocalEntry) error {
		// Judged as the walk passes: what makes a subtree unknown is found
		// before the walk reaches the names under it.
		prev := e.Info
		switch {
		case f.ignored(prev.Name):
			if fi := excludedEntry(prev); fi != nil {
				add(scanned{fi: fi, name: fi.Name, ctime: ctimeExcluded})
			}
			if due(0) { // they may be many between two files met
				return flush()
			}
		case unsettled[prev.Name], underUnknown(prev.Name):
		case !prev.Deleted, f.unsent(prev) && !isNotHere(prev):
			gone = append(gone, prev.Name)
		}
		return nil
	}}

	// step is an entry of a directory to look at, or a subdirectory to go
	// into: its content sorts after the entries whose name comes before its
	// own followed by "/" ("a.txt" is before "a/b").
	type step struct {
		key  string
		e    fs.FileInfo
		into bool
	}
	var walk func(dir string, device uint64) error
	walk = func(dir string, device uint64) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		entries, err := f.fs.ReadDir(dir)
		if partly := (*fsys.EntryError)(nil); errors.As(err, &partly) {
			for _, base := range partly.Names {
				// The index has the composed form of a name a Mac decomposed.
				name := path.Join(dir, norm.NFC.String(base))
				if !f.ignored(name) {
					f.scanError(name, fmt.Errorf("cannot read: %w", partly.Err))
					unknown = append(unknown, name)
				}
			}
			err = nil
		}
		if err != nil {
			if dir == "." {
				return err
			}
			if errors.Is(err, fs.ErrNotExist) {
				// Removed or renamed since its parent was read: the next
				// scan sees where it went.
				unknown = append(unknown, dir)
				f.requestRescan()
				return nil
			}
			f.scanError(dir, fmt.Errorf("cannot read directory: %w", err))
			unknown = append(unknown, dir)
			return nil
		}
		steps := make([]step, 0, len(entries))
		for _, e := range entries {
			steps = append(steps, step{key: e.Name(), e: e})
			if e.IsDir() {
				steps = append(steps, step{key: e.Name() + "/", e: e, into: true})
			}
		}
		slices.SortFunc(steps, func(a, b step) int { return strings.Compare(a.key, b.key) })
		enter := map[string]bool{} // subdirectories whose own entry was read
		for _, s := range steps {
			e := s.e
			name := e.Name()
			if dir != "." {
				name = dir + "/" + name
			}
			if s.into {
				if !enter[e.Name()] {
					continue
				}
				there, err := mounted.enter(name, e, device)
				if err == nil && there {
					err = walk(name, fsys.Device(e))
				}
				if err != nil {
					return err
				}
				if !there {
					unknown = append(unknown, name)
				}
				continue
			}
			if f.ignored(name) || unsettled[name] {
				continue
			}
			if err := checkName(name); err != nil {
				f.scanError(name, err)
				unknown = append(unknown, name)
				continue
			}
			if due(e.Size()) {
				if err := flush(); err != nil {
					return err
				}
				if err := announce(); err != nil {
					return err
				}
			}
			prev, seenCtime, err := cur.take(name)
			if err != nil {
				return err
			}
			if e.IsDir() && prev.GetDeleted() {
				if kept, err := f.keptForExcluded(name, nil); err == nil && kept {
					continue
				}
			}
			fi, ctime, err := f.scanEntry(ctx, name, e, prev, seenCtime, &stats)
			if err == nil && fi == nil && seenCtime == ctimeExcluded {
				fi = includedEntry(prev)
			}
			switch {
			case errors.Is(err, errBusy):
				stats.Busy++
				w, now := f.writing[name], f.now()
				if wait := w.wait(now); stats.RetryAfter == 0 || wait < stats.RetryAfter {
					stats.RetryAfter = wait
				}
				if now.Sub(w.since) >= longWrite {
					f.scanError(name, errStillWritten)
				}
			case errors.Is(err, fs.ErrNotExist):
				// Removed or renamed since the directory was read (a photo
				// the camera is finishing): not an error, the next scan sees
				// what became of it.
				stats.Busy++
				f.requestRescan()
			case err != nil:
				if ctx.Err() != nil {
					return ctx.Err()
				}
				f.scanError(name, err)
				unknown = append(unknown, name)
			case fi != nil:
				add(scanned{fi: fi, name: name, ctime: ctime})
				size += e.Size()
			case ctime != 0:
				add(scanned{name: name, typ: prev.Type, ctime: ctime})
				size += e.Size()
			}
			enter[e.Name()] = e.IsDir() && err == nil
		}
		return nil
	}
	root, err := f.fs.Lstat(".")
	if err != nil {
		return stats, err
	}
	if err := walk(".", fsys.Device(root)); err != nil {
		return stats, err
	}
	if err := cur.rest(); err != nil {
		return stats, err
	}

	// The deletions come after the changes, in the order of the names: a
	// file that moved is known at its new place before it leaves the old.
	absent, err := f.newAbsences()
	if err != nil {
		return stats, err
	}
	for _, name := range gone {
		prev, ctime, err := f.db.LocalCtime(name)
		if err != nil {
			return stats, err
		}
		if prev == nil {
			continue
		}
		if ok, err := absent.confirm(name); err != nil {
			return stats, err
		} else if !ok {
			continue
		}
		del, err := f.absentEntry(prev, ctime)
		if err != nil {
			return stats, err
		}
		add(scanned{fi: del, name: name})
		if len(batch) >= deletionBatch {
			if err := flush(); err != nil {
				return stats, err
			}
		}
	}
	if err := flush(); err != nil {
		return stats, err
	}
	if err := mounted.forgetGone(); err != nil {
		return stats, err
	}
	f.readLostAgain(ctx)
	f.forgetOldScanErrors()
	maps.DeleteFunc(f.writing, func(_ string, w *writing) bool { return w.scan != f.scanGen })
	f.stMu.Lock()
	f.lastScan = f.now()
	f.stMu.Unlock()
	return stats, announce()
}

// stampVersion gives fi the next version after prev, authored by this
// device, and says what it was made from (ancestry.go). In a receive-only
// folder a local change keeps the previous version and is flagged invalid:
// it is never pulled by others.
func (f *Folder) stampVersion(prev, fi *pb.FileInfo) {
	v := prev.GetVersion()
	fi.Ancestors = ancestorsAfter(prev, fi)
	fi.ModifiedBy = f.short
	if f.cfg.Type == ReceiveOnly {
		fi.Version = index.Clone(v)
		fi.Invalid = true
		return
	}
	fi.Version = f.nextVersion(v)
}

// nextVersion returns the version of a change made here to what has version v.
func (f *Folder) nextVersion(v *pb.Vector) *pb.Vector {
	return index.Update(v, index.CounterID(f.me, f.db.IndexID()), f.now().Unix())
}

// scanEntry returns the new index entry for name, or nil if unchanged, and
// the change time of its file to record with it: also alone, for an
// unchanged entry (0: nothing to record). seen is the one recorded so far.
//
// A file of unchanged size and date is not read again, unless its change
// time has moved: something happened to it, which its content tells
// (another file of the same size and the same date put in its place, or
// only its attributes). A content that differs while nothing happened to
// the file is not looked for: it would be a disk that lost data, and a new
// version of it would spread the loss. Another size while nothing happened is
// just that, and so is, for a file known to be damaged, another content that
// does not come with another date.
func (f *Folder) scanEntry(ctx context.Context, name string, st fs.FileInfo, prev *pb.FileInfo, seen int64, stats *ScanStats) (*pb.FileInfo, int64, error) {
	unsent := prev != nil && f.unsent(prev) && seen != ctimeExcluded
	live := prev != nil && !prev.Deleted && !unsent
	permChanged := func() bool {
		return f.sendsPerm() && prev.Permissions != 0 && prev.Permissions != permOf(st.Mode())
	}
	var fi *pb.FileInfo
	var ctime int64
	switch {
	case st.IsDir():
		if live && prev.Type == pb.FileType_DIRECTORY && !permChanged() {
			return nil, f.cameBack(st, seen), nil
		}
		fi = &pb.FileInfo{Name: name, Type: pb.FileType_DIRECTORY, Permissions: f.permToRecord(prev, pb.FileType_DIRECTORY, st), ModifiedNs: modified(st)}
	case st.Mode()&fs.ModeSymlink != 0:
		target, err := f.fs.Readlink(name)
		if err == nil {
			err = checkTarget(target)
		}
		if err != nil {
			return nil, 0, err
		}
		if live && prev.Type == pb.FileType_SYMLINK && prev.SymlinkTarget == target {
			return nil, f.cameBack(st, seen), nil
		}
		fi = &pb.FileInfo{Name: name, Type: pb.FileType_SYMLINK, SymlinkTarget: target, ModifiedNs: modified(st)}
	case st.Mode().IsRegular():
		ctime = fsys.ChangeTime(st)
		if live && f.cutShort(prev, seen, st) {
			f.unreadable(prev, seen, anyBlock, errLost)
			return nil, 0, nil
		}
		same := live && prev.Type == pb.FileType_FILE && prev.Size == st.Size() &&
			f.sameDate(prev.ModifiedNs, modified(st)) && !permChanged()
		switch {
		case same && ctime == seen:
			return nil, 0, nil
		case same && (ctime == 0 || seen == 0):
			// Not known on one side: nothing to compare, the first one
			// seen is recorded.
			return nil, ctime, nil
		}
		began := f.now()
		blocks, err := f.hashFile(ctx, name, st)
		stats.Reading += f.now().Sub(began)
		if err != nil {
			return nil, 0, err
		}
		if live && prev.ModifiedNs == modified(st) && f.isLost(prev, seen) && !sameBlocks(blocks, prev.Blocks) {
			return nil, 0, nil // not written again: it is what the disk has left
		}
		if same && sameBlocks(blocks, prev.Blocks) {
			// Where nobody knows its permissions, a file has got ordinary
			// ones: any others were given here since then.
			if !f.sendsPerm() || prev.Permissions != 0 || st.Mode().Perm() == ordinaryPerm(prev.Type) {
				return nil, ctime, nil
			}
		}
		fi = &pb.FileInfo{
			Name: name, Type: pb.FileType_FILE, Size: st.Size(),
			ModifiedNs: modified(st), Permissions: f.permToRecord(prev, pb.FileType_FILE, st), Blocks: blocks,
		}
	default:
		return nil, 0, fmt.Errorf("unsupported file type %v", st.Mode().Type())
	}
	remotes, err := f.db.Remotes(name)
	if err != nil {
		return nil, 0, err
	}
	if prev == nil {
		if prev, err = f.madeAfter(name, st, remotes); err != nil {
			return nil, 0, err
		}
	}
	if g := f.announced(prev, fi, remotes); g != nil {
		return g, ctime, nil
	}
	if unsent {
		fi, err := f.ownVersion(prev, fi)
		return fi, ctime, err
	}
	f.stampVersion(prev, fi)
	return fi, ctime, nil
}

// cameBack returns the change time to record for a directory or a link that
// the index knows as it is, 0 if there is none. It may have left its name and
// come back, or been made again, and the disk may have received only the first
// half: a power cut would take it away, with all that a directory holds, and
// the next scan would spread that. With a change time, it is synced (durable).
// After a while, the kernel has done it.
func (f *Folder) cameBack(st fs.FileInfo, seen int64) int64 {
	ctime := fsys.ChangeTime(st)
	if ctime == seen || f.now().Sub(time.Unix(0, ctime)) > writtenBack {
		return 0
	}
	return ctime
}

// writtenBack is more than any kernel keeps in memory what it has to write.
const writtenBack = 10 * time.Minute

// hashBlocks reads r to the end and returns its blocks.
func hashBlocks(ctx context.Context, r io.Reader) ([]*pb.BlockInfo, int64, error) {
	var blocks []*pb.BlockInfo
	buf := blockBuffers.Get().(*[index.BlockSize]byte)
	defer blockBuffers.Put(buf)
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
		n, err := io.ReadFull(r, buf[:])
		if n > 0 {
			h := sha256.Sum256(buf[:n])
			blocks = append(blocks, &pb.BlockInfo{Hash: h[:], Size: uint32(n)})
			total += int64(n)
		}
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			return blocks, total, nil
		}
		if err != nil {
			return nil, 0, err
		}
	}
}

// fileMatchesBlocks hashes the file at name, about to be received, and compares
// it with blocks. The time it takes is progress, as that of its reception.
func (f *Folder) fileMatchesBlocks(ctx context.Context, name string, size int64, blocks []*pb.BlockInfo) bool {
	r, err := f.fs.Open(name)
	if err != nil {
		return false
	}
	defer r.Close()
	got, n, err := hashBlocks(ctx, tellingReader{r, f.progressed})
	if err != nil || n != size {
		return false
	}
	return sameBlocks(got, blocks)
}

func sameBlocks(a, b []*pb.BlockInfo) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Size != b[i].Size || string(a[i].Hash) != string(b[i].Hash) {
			return false
		}
	}
	return true
}

// depth returns the number of path components minus one.
func depth(name string) int { return strings.Count(name, "/") }

func parentOf(name string) string {
	d := path.Dir(name)
	if d == "" {
		return "."
	}
	return d
}
