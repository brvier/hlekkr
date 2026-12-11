package engine

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"slices"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"hlekkr/core/fsys"
	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

// ScanStats summarizes a scan.
type ScanStats struct {
	Changed int // new or modified entries
	Deleted int // entries newly marked deleted
	Busy    int // files skipped because they changed while being hashed
}

const scanBatch = 500

// errBusy means the file changed while it was being hashed.
var errBusy = errors.New("file is being written")

// Scan walks the folder and records local changes in the index, each with a
// new version. It never modifies the filesystem.
func (f *Folder) Scan(ctx context.Context) (ScanStats, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var stats ScanStats
	if err := f.checkRoot(); err != nil {
		return stats, err
	}
	f.setState(StateScanning)
	defer f.setState(StateIdle)
	f.scanGen++

	known := map[string]*pb.FileInfo{}
	ctimes := map[string]int64{} // change time of each file when it was indexed
	if err := f.db.LocalAllCtime(func(fi *pb.FileInfo, ctime int64) error {
		known[fi.Name] = fi
		if ctime != 0 {
			ctimes[fi.Name] = ctime
		}
		return nil
	}); err != nil {
		return stats, err
	}

	// batch holds new entries, and entries whose file only has a change
	// time to remember (fi nil).
	type scanned struct {
		fi    *pb.FileInfo
		name  string
		ctime int64
	}
	var batch []scanned
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		err := f.db.Update(func(tx *index.Tx) error {
			for _, s := range batch {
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
			return nil
		})
		batch = batch[:0]
		return err
	}

	seen := map[string]bool{}
	var unknown []string // subtrees that could not be read: never infer deletions there

	var walk func(dir string) error
	walk = func(dir string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		entries, err := f.fs.ReadDir(dir)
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
			f.scanFileError(dir, fmt.Errorf("cannot read directory: %w", err))
			unknown = append(unknown, dir)
			return nil
		}
		for _, e := range entries {
			name := e.Name()
			if dir != "." {
				name = dir + "/" + name
			}
			if f.ignored(name) {
				continue
			}
			if !utf8.ValidString(name) || !norm.NFC.IsNormalString(name) {
				f.scanFileError(name, errors.New("name is not valid NFC Unicode, not synchronized"))
				unknown = append(unknown, name)
				continue
			}
			seen[name] = true
			prev := known[name]
			fi, ctime, err := f.scanEntry(ctx, name, e, prev, ctimes[name])
			switch {
			case errors.Is(err, errBusy), errors.Is(err, fs.ErrNotExist):
				// Being written, or removed or renamed since the directory
				// was read (a photo the camera is finishing): not an error,
				// the next scan sees what became of it.
				stats.Busy++
				f.requestRescan()
			case err != nil:
				if ctx.Err() != nil {
					return ctx.Err()
				}
				f.scanFileError(name, err)
				unknown = append(unknown, name)
			case fi != nil:
				f.clearFileError(name)
				batch = append(batch, scanned{fi: fi, ctime: ctime})
				stats.Changed++
			default:
				f.clearFileError(name)
				if ctime != 0 {
					batch = append(batch, scanned{name: name, ctime: ctime})
				}
			}
			if len(batch) >= scanBatch {
				if err := flush(); err != nil {
					return err
				}
			}
			if e.IsDir() && err == nil {
				if err := walk(name); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := walk("."); err != nil {
		return stats, err
	}

	underUnknown := func(name string) bool {
		for _, u := range unknown {
			if name == u || strings.HasPrefix(name, u+"/") {
				return true
			}
		}
		return false
	}
	names := make([]string, 0, len(known))
	for name := range known {
		names = append(names, name)
	}
	slices.Sort(names) // deterministic sequence numbers
	for _, name := range names {
		prev := known[name]
		if prev.Deleted || seen[name] || f.ignored(name) || underUnknown(name) {
			continue
		}
		if prev.Invalid && f.cfg.Type != ReceiveOnly {
			continue
		}
		del := &pb.FileInfo{
			Name:       name,
			Type:       prev.Type,
			Deleted:    true,
			ModifiedNs: f.now().UnixNano(),
		}
		f.stampVersion(prev, del)
		f.clearFileError(name)
		batch = append(batch, scanned{fi: del})
		stats.Deleted++
		if len(batch) >= scanBatch {
			if err := flush(); err != nil {
				return stats, err
			}
		}
	}
	if err := flush(); err != nil {
		return stats, err
	}
	f.forgetOldScanErrors()
	f.stMu.Lock()
	f.lastScan = f.now()
	f.stMu.Unlock()
	if err := f.refreshNeedsLocked(); err != nil {
		return stats, err
	}
	if stats.Changed+stats.Deleted > 0 {
		f.event(EventLocalIndexChange, "", "", stats.Changed+stats.Deleted)
	}
	return stats, nil
}

// stampVersion gives fi the next version after prev, authored by this
// device, and says what it was made from (ancestry.go). In a receive-only
// folder a local change keeps the previous version and is flagged invalid:
// it is never pulled by others.
func (f *Folder) stampVersion(prev, fi *pb.FileInfo) {
	var v *pb.Vector
	var by uint64
	if prev != nil {
		v, by = prev.Version, prev.ModifiedBy
	}
	fi.Ancestors = ancestorsAfter(prev, fi)
	if f.cfg.Type == ReceiveOnly {
		fi.Version = index.Clone(v)
		fi.ModifiedBy = by
		fi.Invalid = true
		return
	}
	fi.Version = index.Update(v, f.short, f.now().Unix())
	fi.ModifiedBy = f.short
}

func (f *Folder) perm(mode fs.FileMode) uint32 {
	if !f.cfg.SyncPermissions {
		return 0
	}
	return permOf(mode)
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
// version of it would spread the loss.
func (f *Folder) scanEntry(ctx context.Context, name string, st fs.FileInfo, prev *pb.FileInfo, seen int64) (*pb.FileInfo, int64, error) {
	live := prev != nil && !prev.Deleted
	permChanged := func() bool {
		return f.cfg.SyncPermissions && prev.Permissions != 0 && prev.Permissions != permOf(st.Mode())
	}
	var fi *pb.FileInfo
	var ctime int64
	switch {
	case st.IsDir():
		if live && prev.Type == pb.FileType_DIRECTORY && !permChanged() {
			return nil, 0, nil
		}
		fi = &pb.FileInfo{Name: name, Type: pb.FileType_DIRECTORY, Permissions: f.perm(st.Mode()), ModifiedNs: st.ModTime().UnixNano()}
	case st.Mode()&fs.ModeSymlink != 0:
		target, err := f.fs.Readlink(name)
		if err != nil {
			return nil, 0, err
		}
		if live && prev.Type == pb.FileType_SYMLINK && prev.SymlinkTarget == target {
			return nil, 0, nil
		}
		fi = &pb.FileInfo{Name: name, Type: pb.FileType_SYMLINK, SymlinkTarget: target, ModifiedNs: st.ModTime().UnixNano()}
	case st.Mode().IsRegular():
		ctime = fsys.ChangeTime(st)
		same := live && prev.Type == pb.FileType_FILE && prev.Size == st.Size() &&
			sameMtime(prev.ModifiedNs, st.ModTime().UnixNano(), f.cfg.ModTimeWindow) && !permChanged()
		switch {
		case same && ctime == seen:
			return nil, 0, nil
		case same && (ctime == 0 || seen == 0):
			// Not known on one side: nothing to compare, the first one
			// seen is recorded.
			return nil, ctime, nil
		}
		blocks, err := f.hashFile(ctx, name, st)
		if err != nil {
			return nil, 0, err
		}
		if same && sameBlocks(blocks, prev.Blocks) {
			return nil, ctime, nil
		}
		fi = &pb.FileInfo{
			Name: name, Type: pb.FileType_FILE, Size: st.Size(),
			ModifiedNs: st.ModTime().UnixNano(), Permissions: f.perm(st.Mode()), Blocks: blocks,
		}
	default:
		return nil, 0, fmt.Errorf("unsupported file type %v", st.Mode().Type())
	}
	f.stampVersion(prev, fi)
	return fi, ctime, nil
}

// hashFile computes the block list of a regular file and checks that the
// file did not change meanwhile.
func (f *Folder) hashFile(ctx context.Context, name string, st fs.FileInfo) ([]*pb.BlockInfo, error) {
	r, err := f.fs.Open(name)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	blocks, size, err := hashBlocks(ctx, r)
	if err != nil {
		return nil, err
	}
	after, err := f.fs.Lstat(name)
	if err != nil {
		return nil, err
	}
	if size != st.Size() || after.Size() != st.Size() || !after.ModTime().Equal(st.ModTime()) ||
		fsys.ChangeTime(after) != fsys.ChangeTime(st) {
		return nil, errBusy
	}
	return blocks, nil
}

// hashBlocks reads r to the end and returns its blocks.
func hashBlocks(ctx context.Context, r io.Reader) ([]*pb.BlockInfo, int64, error) {
	var blocks []*pb.BlockInfo
	buf := make([]byte, index.BlockSize)
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
		n, err := io.ReadFull(r, buf)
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

// fileMatchesBlocks hashes the file at name and compares it with blocks.
func (f *Folder) fileMatchesBlocks(name string, size int64, blocks []*pb.BlockInfo) bool {
	r, err := f.fs.Open(name)
	if err != nil {
		return false
	}
	defer r.Close()
	got, n, err := hashBlocks(context.Background(), r)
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
