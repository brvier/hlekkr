package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"sync"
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
	if f.cfg.Type == SendOnly {
		return stats, nil
	}
	if err := f.checkRoot(); err != nil {
		return stats, err
	}
	if err := f.refreshNeedsLocked(); err != nil {
		return stats, err
	}
	needs, err := f.db.Needs()
	if err != nil || len(needs) == 0 {
		return stats, err
	}
	f.setState(StateSyncing)
	defer f.setState(StateIdle)

	p := &puller{f: f, ctx: ctx, src: src, stamp: f.now().UTC().Format("20060102-150405"),
		dirs: map[string]map[string]string{}, doneNames: map[string]bool{}, syncDirs: map[string]bool{},
		ctimes: map[string]int64{}, doneCtimes: map[string]int64{}}
	p.foldCase = foldsCase(f.fs)
	allowDeletes, err := f.deletionGuard(needs)
	if err != nil {
		return stats, err
	}

	var updates, deletions []index.Need
	for _, n := range needs {
		if n.Deletion {
			deletions = append(deletions, n)
		} else {
			updates = append(updates, n)
		}
	}
	// Parents before children; renames show up as a creation plus a
	// deletion, so creations go first and can reuse the old file's blocks.
	slices.SortFunc(updates, func(a, b index.Need) int {
		if da, db := depth(a.Name), depth(b.Name); da != db {
			return da - db
		}
		return strings.Compare(a.Name, b.Name)
	})
	slices.SortFunc(deletions, func(a, b index.Need) int {
		if da, db := depth(a.Name), depth(b.Name); da != db {
			return db - da
		}
		return strings.Compare(a.Name, b.Name)
	})
	if !allowDeletes {
		stats.Deferred += len(deletions)
		deletions = nil
	}

	for _, n := range append(updates, deletions...) {
		if ctx.Err() != nil {
			break
		}
		err := p.handle(n.Name)
		switch {
		case err == nil:
			stats.Applied++
			f.progressed()
		case errors.Is(err, ErrHeld):
			stats.Held++
		case errors.Is(err, errDeferred), errors.Is(err, ErrNoSource), errors.Is(err, context.Canceled):
			stats.Deferred++
		default:
			stats.Failed++
			f.fileError(n.Name, err)
		}
		if len(p.done) >= 100 {
			if err := p.flush(); err != nil {
				return stats, err
			}
		}
	}
	if err := p.flush(); err != nil {
		return stats, err
	}
	if stats.Failed == 0 && stats.Deferred == 0 && stats.Held == 0 {
		f.stMu.Lock()
		f.lastSync = f.now()
		f.stMu.Unlock()
	}
	return stats, ctx.Err()
}

// deletionGuard decides whether this pull may apply deletions (SPEC.md §8).
func (f *Folder) deletionGuard(needs []index.Need) (bool, error) {
	dels := 0
	for _, n := range needs {
		if !n.Deletion {
			continue
		}
		local, err := f.db.Local(n.Name)
		if err != nil {
			return false, err
		}
		if local != nil && !local.Deleted && local.Type != pb.FileType_DIRECTORY {
			dels++
		}
	}
	massive := dels > f.cfg.MassDeleteMax
	if !massive && dels >= f.cfg.MassDeleteRatioMin {
		// The share of the folder they are: counted only when it matters,
		// the whole index is read for it.
		counts, err := f.db.LocalCounts()
		if err != nil {
			return false, err
		}
		massive = float64(dels) > f.cfg.MassDeleteRatio*float64(counts.Files+counts.Symlinks)
	}
	f.stMu.Lock()
	defer f.stMu.Unlock()
	if !massive {
		f.pendingDeletions = 0
		return true, nil
	}
	if f.confirmDeletions {
		f.confirmDeletions = false
		f.pendingDeletions = 0
		return true, nil
	}
	if f.pendingDeletions != dels {
		f.pendingDeletions = dels
		f.stMu.Unlock()
		f.event(EventMassDeletion, "", fmt.Sprintf("%d files would be deleted", dels), dels)
		f.stMu.Lock()
	}
	return false, nil
}

type puller struct {
	f     *Folder
	ctx   context.Context
	src   BlockSource
	stamp string
	// done are entries applied on disk and not yet in the database;
	// doneNames indexes them. They are written in batches: each write is a
	// transaction with its own fsync, which costs more than a small file.
	done      []*pb.FileInfo
	doneNames map[string]bool
	// ctimes are the change times recorded with the local entries read by
	// handle; doneCtimes those of the files of done, as they were left.
	ctimes     map[string]int64
	doneCtimes map[string]int64
	// syncDirs are directories whose new entries must reach the disk before
	// the batch is written to the database.
	syncDirs map[string]bool
	// foldCase is set when the folder's filesystem is case-insensitive;
	// dirs then caches directory listings, lowercased name -> name on disk,
	// to detect names that collide there.
	foldCase bool
	dirs     map[string]map[string]string
}

func (p *puller) flush() error {
	if len(p.done) == 0 {
		return nil
	}
	// The database must not record what the disk could still lose. A
	// directory removed since then has nothing left to sync; its removal is
	// synced in its parent.
	for d := range p.syncDirs {
		if err := p.f.fs.SyncDir(d); err != nil && !fsys.IsNotExist(err) {
			return err
		}
	}
	clear(p.syncDirs)
	err := p.f.db.Update(func(tx *index.Tx) error {
		for _, fi := range p.done {
			if err := tx.PutLocalCtime(fi, p.doneCtimes[fi.Name]); err != nil {
				return err
			}
		}
		return nil
	})
	n := len(p.done)
	p.done = p.done[:0]
	clear(p.doneNames)
	clear(p.doneCtimes)
	if err != nil {
		return err
	}
	if err := p.f.refreshNeedsLocked(); err != nil {
		return err
	}
	p.f.event(EventLocalIndexChange, "", "", n)
	return nil
}

func (p *puller) commit(fi *pb.FileInfo) {
	p.done = append(p.done, fi)
	p.doneNames[fi.Name] = true
	// The file as this pull leaves it is what the entry says: its change
	// time is recorded with it, so that a scan does not read it again, and
	// sees what would be put in its place.
	if !fi.Deleted && fi.Type == pb.FileType_FILE {
		if st, err := p.f.fs.Lstat(fi.Name); err == nil && st.Mode().IsRegular() {
			p.doneCtimes[fi.Name] = fsys.ChangeTime(st)
		}
	}
	p.f.clearFileError(fi.Name)
	p.f.event(EventItemSynced, fi.Name, "", 0)
}

// handle re-reads the current state of a name and applies its decision.
// Only the name's own entries are read: the batch is written first if it
// holds this name. Block reuse may read stale locations; every block read
// locally is verified against its hash.
func (p *puller) handle(name string) error {
	if p.doneNames[name] {
		if err := p.flush(); err != nil {
			return err
		}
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
		return p.applyGlobal(name, local, d.winner, d.winner.fi.Version)
	case decideConflict:
		return p.resolveConflict(name, d)
	}
	return nil
}

// ---------------------------------------------------------------- disk state

type diskState struct {
	exists bool
	st     fs.FileInfo
	target string
}

func (p *puller) lstat(name string) (diskState, error) {
	st, err := p.f.fs.Lstat(name)
	if fsys.IsNotExist(err) {
		return diskState{}, nil
	}
	if err != nil {
		return diskState{}, err
	}
	ds := diskState{exists: true, st: st}
	if st.Mode()&fs.ModeSymlink != 0 {
		ds.target, err = p.f.fs.Readlink(name)
		if err != nil {
			return diskState{}, err
		}
	}
	return ds, nil
}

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
			sameMtime(local.ModifiedNs, ds.st.ModTime().UnixNano(), p.f.cfg.ModTimeWindow) &&
			(seen == 0 || now == 0 || seen == now)
	}
	return false
}

// diskHasContent reports whether the data on disk equals fi's.
func (p *puller) diskHasContent(name string, ds diskState, fi *pb.FileInfo) bool {
	switch {
	case !ds.exists:
		return fi.Deleted
	case fi.Deleted:
		return false
	case ds.st.IsDir():
		return fi.Type == pb.FileType_DIRECTORY
	case ds.st.Mode()&fs.ModeSymlink != 0:
		return fi.Type == pb.FileType_SYMLINK && fi.SymlinkTarget == ds.target
	case ds.st.Mode().IsRegular():
		return fi.Type == pb.FileType_FILE && ds.st.Size() == fi.Size && p.f.fileMatchesBlocks(name, fi.Size, fi.Blocks)
	}
	return false
}

// ---------------------------------------------------------------- apply

// applyGlobal brings name to the state of the winning version g and records
// it locally with the given version.
func (p *puller) applyGlobal(name string, local *pb.FileInfo, g candidate, version *pb.Vector) error {
	fi := g.fi
	ds, err := p.lstat(name)
	if err != nil {
		return err
	}
	if err := p.checkCase(name, ds.exists); err != nil {
		return err
	}
	record := func() {
		rec := proto.Clone(fi).(*pb.FileInfo)
		rec.Version = index.Clone(version)
		rec.Invalid = false
		p.commit(rec)
	}

	if !p.matchesIndex(ds, local) {
		// Something on disk that the index does not know about (new or
		// modified since the last scan). Adopt it only if it already is the
		// wanted content; otherwise let a scan record it first.
		if p.diskHasContent(name, ds, fi) {
			if err := p.setMetadata(name, fi); err != nil {
				return err
			}
			record()
			return nil
		}
		p.f.requestRescan()
		return errDeferred
	}

	// The local content already is the wanted one (e.g. conflict between
	// identical contents): only metadata and version change.
	if local != nil && sameContent(local, fi) && (ds.exists || fi.Deleted) {
		if ds.exists {
			if err := p.setMetadata(name, fi); err != nil {
				return err
			}
		}
		record()
		return nil
	}

	if !fi.Deleted && !ds.exists {
		if err := refusedName(name); err != nil {
			return err
		}
	}
	switch {
	case fi.Deleted:
		if ds.exists {
			if err := p.remove(name, ds); err != nil {
				return err
			}
		}
	case fi.Type == pb.FileType_DIRECTORY:
		if ds.exists && !ds.st.IsDir() {
			if err := p.trash(name); err != nil {
				return err
			}
			ds.exists = false
		}
		if !ds.exists {
			if err := p.f.fs.MkdirAll(name, 0o755); err != nil {
				return err
			}
		}
		if err := p.setMetadata(name, fi); err != nil {
			return err
		}
	case fi.Type == pb.FileType_SYMLINK:
		if ds.exists {
			if err := p.remove(name, ds); err != nil {
				return err
			}
		}
		if err := p.ensureParent(name); err != nil {
			return err
		}
		if err := p.f.fs.Symlink(fi.SymlinkTarget, name); err != nil {
			return fmt.Errorf("cannot create symlink: %w", err)
		}
		if err := p.syncDir(parentOf(name), ds.exists); err != nil {
			return err
		}
	default:
		tmp, err := p.download(name, fi, g.devices)
		if err != nil {
			return err
		}
		if ds.exists {
			if err := p.remove(name, ds); err != nil {
				return err
			}
		}
		if err := p.ensureParent(name); err != nil {
			return err
		}
		if err := p.f.fs.Rename(tmp, name); err != nil {
			return fmt.Errorf("cannot create file: %w", err)
		}
		if err := p.syncDir(parentOf(name), ds.exists); err != nil {
			return err
		}
	}
	record()
	return nil
}

// resolveConflict keeps every losing version as a conflict copy, puts the
// winner in place and records the merged version (SPEC.md §8).
func (p *puller) resolveConflict(name string, d decision) error {
	w := d.winner.fi
	local := d.local
	saved := []*pb.FileInfo{w}
	localMoved := false
	for _, l := range d.losers {
		fi := l.fi
		if fi.Deleted || fi.Type == pb.FileType_DIRECTORY {
			continue
		}
		dup := false
		for _, s := range saved {
			if sameContent(s, fi) {
				dup = true
				break
			}
		}
		if dup {
			continue
		}
		cname := ConflictName(name, fi)
		if l.local && !localMoved {
			if err := p.moveLocalToConflict(name, local, cname); err != nil {
				return err
			}
			localMoved = true
		} else if err := p.materialize(cname, fi, l.devices); err != nil {
			return err
		}
		saved = append(saved, fi)
		// The copy is a new local file: index it right away rather than at
		// the next notification or periodic rescan.
		p.f.requestRescan()
		p.f.event(EventConflict, cname, "conflict with "+name, 0)
	}
	if localMoved {
		local = nil
	} else if d.winner.local && index.VectorEqual(local.Version, d.merged) {
		// The local entry wins against entries with the same version: the
		// other devices adopt it, nothing changes here.
		return nil
	}
	return p.applyGlobal(name, local, d.winner, d.merged)
}

// moveLocalToConflict renames the local losing version to its conflict name.
func (p *puller) moveLocalToConflict(name string, local *pb.FileInfo, cname string) error {
	ds, err := p.lstat(name)
	if err != nil {
		return err
	}
	if !p.matchesIndex(ds, local) || !ds.exists {
		p.f.requestRescan()
		return errDeferred
	}
	cs, err := p.lstat(cname)
	if err != nil {
		return err
	}
	if cs.exists {
		if !p.diskHasContent(cname, cs, local) {
			return fmt.Errorf("conflict copy name %s is already taken", cname)
		}
		// Another device already produced this exact conflict copy.
		return p.trash(name)
	}
	if err := p.f.fs.Rename(name, cname); err != nil {
		return err
	}
	return p.f.fs.SyncDir(parentOf(name))
}

// materialize writes version fi of a file under another name (conflict copy
// of a remote losing version).
func (p *puller) materialize(cname string, fi *pb.FileInfo, devices []identity.DeviceID) error {
	cs, err := p.lstat(cname)
	if err != nil {
		return err
	}
	if cs.exists {
		if p.diskHasContent(cname, cs, fi) {
			return nil
		}
		return fmt.Errorf("conflict copy name %s is already taken", cname)
	}
	if err := p.ensureParent(cname); err != nil {
		return err
	}
	if fi.Type == pb.FileType_SYMLINK {
		if err := p.f.fs.Symlink(fi.SymlinkTarget, cname); err != nil {
			return err
		}
		return p.f.fs.SyncDir(parentOf(cname))
	}
	tmp, err := p.download(fi.Name, fi, devices)
	if err != nil {
		return err
	}
	if err := p.f.fs.Rename(tmp, cname); err != nil {
		return err
	}
	return p.f.fs.SyncDir(parentOf(cname))
}

func (p *puller) setMetadata(name string, fi *pb.FileInfo) error {
	if fi.Type == pb.FileType_SYMLINK {
		return nil
	}
	if p.f.cfg.SyncPermissions && fi.Permissions != 0 {
		if err := p.f.fs.Chmod(name, fs.FileMode(fi.Permissions)); err != nil {
			return err
		}
	}
	if fi.Type == pb.FileType_FILE {
		return p.f.fs.Chtimes(name, time.Unix(0, fi.ModifiedNs))
	}
	return nil
}

func (p *puller) ensureParent(name string) error {
	dir := parentOf(name)
	if dir == "." {
		return nil
	}
	st, err := p.f.fs.Lstat(dir)
	if err == nil {
		if !st.IsDir() {
			return fmt.Errorf("parent %s is not a directory", dir)
		}
		return nil
	}
	if !fsys.IsNotExist(err) {
		return err
	}
	return p.f.fs.MkdirAll(dir, 0o755)
}

// foldsCase reports whether fsys finds an entry under a name that differs
// from its own only by case: the mount marker, which every folder holds, is
// looked up in capitals.
func foldsCase(root fsys.FS) bool {
	upper := strings.ToUpper(brand.MountMarker)
	if upper == brand.MountMarker {
		return false
	}
	_, err := root.Lstat(upper)
	return err == nil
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
	if err != nil && !fsys.IsNotExist(err) {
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

// remove takes the current disk entry out of the way: files and symlinks go
// to the trash, directories are removed only when empty, or when macOS alone
// left something in them.
func (p *puller) remove(name string, ds diskState) error {
	if ds.st.IsDir() {
		err := p.f.fs.Remove(name)
		if err != nil && p.trashMacMetadata(name) {
			err = p.f.fs.Remove(name)
		}
		if err != nil {
			entries, lerr := p.f.fs.ReadDir(name)
			if lerr == nil && len(entries) > 0 {
				return fmt.Errorf("directory not empty, kept: contains %s", entries[0].Name())
			}
			return err
		}
		return p.syncDir(parentOf(name), false)
	}
	return p.trash(name)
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
		if err := p.trash(path.Join(dir, e.Name())); err != nil {
			return false
		}
	}
	return true
}

// syncDir makes the entries of a directory durable: at once when an entry
// was replaced (until then, a crash would leave the name missing and the
// next scan would see a deletion), otherwise before the batch is written.
func (p *puller) syncDir(dir string, replaced bool) error {
	if replaced {
		return p.f.fs.SyncDir(dir)
	}
	p.syncDirs[dir] = true
	return nil
}

// trash moves a file or symlink to .hlekkr/trash/<timestamp>/<name>.
func (p *puller) trash(name string) error { return p.f.moveToTrash(name, p.stamp) }

func (f *Folder) moveToTrash(name, stamp string) error {
	dst := trashDir + "/" + stamp + "/" + name
	for i := 1; ; i++ {
		if _, err := f.fs.Lstat(dst); fsys.IsNotExist(err) {
			break
		}
		dst = fmt.Sprintf("%s/%s/%s~%d", trashDir, stamp, name, i)
	}
	if err := f.fs.MkdirAll(parentOf(dst), 0o755); err != nil {
		return err
	}
	if err := f.fs.Rename(name, dst); err != nil {
		return err
	}
	return f.fs.SyncDir(parentOf(name))
}

// ---------------------------------------------------------------- download

func tmpName(name string, fi *pb.FileInfo) string {
	hn := sha256.Sum256([]byte(name))
	hc := sha256.New()
	fmt.Fprintf(hc, "%d", fi.Size)
	for _, b := range fi.Blocks {
		hc.Write(b.Hash)
	}
	return tmpDir + "/" + hex.EncodeToString(hn[:8]) + "-" + hex.EncodeToString(hc.Sum(nil)[:8]) + ".tmp"
}

// download assembles version fi in a temporary file, reusing blocks already
// present (in a previous partial download or in local files), verifies every
// block and the whole file, syncs it and returns its name.
func (p *puller) download(name string, fi *pb.FileInfo, devices []identity.DeviceID) (string, error) {
	tmp := tmpName(name, fi)
	if err := p.f.fs.MkdirAll(tmpDir, 0o755); err != nil {
		return "", err
	}
	fh, err := p.f.fs.OpenFile(tmp, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return "", err
	}
	defer func() {
		if fh != nil {
			fh.Close()
		}
	}()
	st, err := fh.Stat()
	if err != nil {
		return "", err
	}
	existing := st.Size()

	type job struct {
		i   int
		off int64
		b   *pb.BlockInfo
	}
	var jobs []job
	buf := make([]byte, index.BlockSize)
	for i, b := range fi.Blocks {
		off := int64(i) * index.BlockSize
		if off+int64(b.Size) <= existing {
			n, err := fh.ReadAt(buf[:b.Size], off)
			if n == int(b.Size) && (err == nil || err == io.EOF) {
				if h := sha256.Sum256(buf[:n]); string(h[:]) == string(b.Hash) {
					continue // already there from an interrupted download
				}
			}
		}
		jobs = append(jobs, job{i, off, b})
	}

	// Devices that have this version but exchange nothing that large for
	// now (or this device does not) are not asked; if that leaves none, the
	// file waits for another network rather than for a device.
	allowed := p.f.allowedSources(devices, fi.Size)
	held := len(allowed) == 0 && len(devices) > 0
	fetchOne := func(j job) error {
		data, err := p.blockData(fi.Name, j.off, j.b, allowed)
		if errors.Is(err, ErrNoSource) && held {
			return ErrHeld
		}
		if err != nil {
			return err
		}
		if _, err = fh.WriteAt(data, j.off); err != nil {
			return err
		}
		// A file of many gigabytes takes longer than any stall delay: each
		// block it gains counts, not only the file once applied. Blocks
		// found in a partial download are not gained again: a download that
		// fails over and over at the same block does stall.
		p.f.progressed()
		return nil
	}
	par := p.f.cfg.MaxBlockParallelism
	if par <= 1 || len(jobs) <= 1 {
		for _, j := range jobs {
			if err := p.ctx.Err(); err != nil {
				return "", err
			}
			if err := fetchOne(j); err != nil {
				fh.Sync() // keep what was fetched for the next attempt
				return "", err
			}
		}
	} else {
		var wg sync.WaitGroup
		var mu sync.Mutex
		var firstErr error
		ch := make(chan job)
		for range min(par, len(jobs)) {
			wg.Go(func() {
				for j := range ch {
					if err := fetchOne(j); err != nil {
						mu.Lock()
						if firstErr == nil {
							firstErr = err
						}
						mu.Unlock()
					}
				}
			})
		}
	feed:
		for _, j := range jobs {
			mu.Lock()
			stop := firstErr != nil
			mu.Unlock()
			if stop || p.ctx.Err() != nil {
				break feed
			}
			ch <- j
		}
		close(ch)
		wg.Wait()
		if firstErr == nil {
			firstErr = p.ctx.Err()
		}
		if firstErr != nil {
			fh.Sync()
			return "", firstErr
		}
	}
	if err := fh.Truncate(fi.Size); err != nil {
		return "", err
	}
	if err := fh.Sync(); err != nil {
		return "", err
	}
	// Verify the whole file as it is on disk.
	got, n, err := hashBlocks(p.ctx, io.NewSectionReader(fh, 0, fi.Size+1))
	if err != nil {
		return "", err
	}
	if n != fi.Size || !sameBlocks(got, fi.Blocks) {
		fh.Close()
		fh = nil
		p.f.fs.Remove(tmp)
		return "", errors.New("downloaded file does not match its block list")
	}
	if err := fh.Close(); err != nil {
		fh = nil
		return "", err
	}
	fh = nil
	if err := p.setMetadata(tmp, fi); err != nil {
		return "", err
	}
	// The data is durable; the temporary name need not be: the rename and
	// its directory sync follow.
	return tmp, nil
}

// blockData returns a verified block, from a local file if possible.
func (p *puller) blockData(name string, off int64, b *pb.BlockInfo, devices []identity.DeviceID) ([]byte, error) {
	locs, err := p.f.db.BlockLocations(b.Hash)
	if err != nil {
		return nil, err
	}
	for _, l := range locs {
		if data, err := p.f.readVerified(l.Name, int64(l.Index)*index.BlockSize, b.Size, b.Hash); err == nil {
			return data, nil
		}
	}
	if p.src == nil || len(devices) == 0 {
		return nil, ErrNoSource
	}
	data, err := p.src.Fetch(devices, p.f.cfg.ID, name, off, b.Size, b.Hash)
	if err != nil {
		return nil, err
	}
	if h := sha256.Sum256(data); len(data) != int(b.Size) || string(h[:]) != string(b.Hash) {
		return nil, errors.New("block received from a peer failed verification")
	}
	return data, nil
}
