package vault

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"hlekkr/core/fsys"
	"hlekkr/core/identity"
	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

// sent is what a trusted device has to give: entries, and their blocks.
type sent struct {
	entries []*pb.SealedFile
	blocks  src
}

// filesOf seals files of so many blocks each, all of a few bytes: to a node
// they look like large ones.
func filesOf(t *testing.T, k *Key, files, blocks int) sent {
	t.Helper()
	out := sent{blocks: src{}}
	for i := range files {
		fi := &pb.FileInfo{Name: fmt.Sprint("file ", i), Version: &pb.Vector{Counters: []*pb.Counter{{Id: 7, Value: 1}}}}
		for j := range blocks {
			p := []byte(fmt.Sprintf("block %d of file %d", j, i))
			c, id, err := k.EncryptBlock(sum(p), p)
			if err != nil {
				t.Fatal(err)
			}
			fi.Blocks = append(fi.Blocks, &pb.BlockInfo{Hash: sum(p), Size: uint32(len(p)), EncryptedHash: id})
			out.blocks[string(id)] = c
		}
		sf, err := k.Seal(fi)
		if err != nil {
			t.Fatal(err)
		}
		sf.Sequence = uint64(i + 1)
		out.entries = append(out.entries, sf)
	}
	return out
}

func (s sent) announce(t *testing.T, f *Folder) {
	t.Helper()
	if _, err := f.ApplyRemote(identity.ComputeID([]byte("a"), nil), []byte("A"), nil, s.entries); err != nil {
		t.Fatal(err)
	}
}

// syncedDisk counts what the disk is asked to write at once, and may refuse
// what comes after the contents of the blocks.
type syncedDisk struct {
	fsys.FS
	files, names int
	oneByOne     bool  // it cannot be asked for all of it
	refuses      error // to sync names
	full         bool  // but for so many directories
	room         int
}

func (d *syncedDisk) MkdirAll(name string, perm fs.FileMode) error {
	if d.room--; d.full && d.room < 0 {
		return syscall.ENOSPC
	}
	return d.FS.MkdirAll(name, perm)
}

type syncedFile struct {
	fsys.File
	n *int
}

func (f syncedFile) Sync() error { *f.n++; return f.File.Sync() }

func (d *syncedDisk) OpenFile(name string, flag int, perm fs.FileMode) (fsys.File, error) {
	f, err := d.FS.OpenFile(name, flag, perm)
	return syncedFile{f, &d.files}, err
}

func (d *syncedDisk) name(sync func() error) error {
	d.names++
	if d.refuses != nil {
		return d.refuses
	}
	return sync()
}

func (d *syncedDisk) SyncFile(name string) error {
	return d.name(func() error { return d.FS.SyncFile(name) })
}
func (d *syncedDisk) SyncDir(name string) error {
	return d.name(func() error { return d.FS.SyncDir(name) })
}
func (d *syncedDisk) SyncAll() error {
	if d.oneByOne {
		return errors.ErrUnsupported
	}
	return d.name(d.FS.SyncAll)
}

func newSyncedStore(t *testing.T) (*Store, *syncedDisk) {
	t.Helper()
	disk := &syncedDisk{FS: fsys.NewMemFS("node", testClock)}
	st, err := OpenStore("f", filepath.Join(t.TempDir(), "vault.db"), disk, index.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st, disk
}

// TestSmallFilesAreRecordedTogether: a hard disk takes about ten milliseconds
// for each write that is waited for, whatever its size. A first backup of
// hundreds of thousands of small files waits for the content of each one, and
// for all the rest by the hundred.
func TestSmallFilesAreRecordedTogether(t *testing.T) {
	const files = 300
	k := testKey(t, "f", 1, 1)
	all := filesOf(t, k, files, 1)
	for _, oneByOne := range []bool{false, true} {
		st, disk := newSyncedStore(t)
		disk.oneByOne = oneByOne
		f := NewFolder(st, testClock, nil)
		all.announce(t, f)
		before := st.changes.Load()
		if s, err := f.Pull(context.Background(), all.blocks); err != nil || s.Applied != files {
			t.Fatalf("pull: %+v, %v", s, err)
		}
		// Each transaction waits for the disk once.
		commits := int(st.changes.Load() - before)
		t.Logf("%d files, directories one by one: %v: %d contents, %d names, %d transactions", files, oneByOne, disk.files, disk.names, commits)
		if limit := map[bool]int{false: files / 20, true: files}[oneByOne]; disk.files != files || disk.names+commits > limit {
			t.Errorf("%d files: %d contents, %d names and %d transactions waited for, want at most %d of the last two",
				files, disk.files, disk.names, commits, limit)
		}
	}
}

// TestStopInTheMiddleOfABatch: a node stops at any moment of a reception, its
// power cut or not. Each entry it kept is whole. What it asks for no more, as
// the trusted devices changed it meanwhile, leaves nothing on the disk.
func TestStopInTheMiddleOfABatch(t *testing.T) {
	// The first batch ends in the middle of a file, and has blocks in more
	// directories than are synced one by one.
	const files, blocks, perBatch = 4, 7, fewDirs + 5
	all := filesOf(t, testKey(t, "f", 1, 1), files, blocks)
	pull := func(t *testing.T, d *dyingStore) {
		clock := testNow
		f := NewFolder(d.Store, func() time.Time { return clock }, nil)
		if _, err := f.Pull(context.Background(), onFetch{all.blocks, func([]byte) { clock = clock.Add(batchTime / perBatch) }}); err != nil {
			t.Fatal(err)
		}
	}
	for i, tc := range []struct {
		name     string
		keep     func(n int) int
		oneByOne bool
	}{
		{"nothing left that was not synced", func(int) int { return 0 }, false},
		{"nothing left that was not synced, one by one", func(int) int { return 0 }, true},
		{"half of it left, one by one", func(n int) int { return n / 2 }, true},
		{"all of it left", func(n int) int { return n }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			partly := 0
			for n := 1 + i; ; n += 3 { // the others of the three in the other cases
				d := &dyingStore{t: t, disk: fsys.NewMemFS("node", testClock), path: filepath.Join(t.TempDir(), "vault.db"), oneByOne: tc.oneByOne}
				d.disk.PowerCuts(tc.keep)
				d.open()
				all.announce(t, NewFolder(d.Store, testClock, nil))
				if !d.dies(n, func() { pull(t, d) }) {
					d.Close()
					if n < 3*files*blocks || partly == 0 {
						t.Fatalf("setup: %d operations, %d stops with some of the entries", n, partly)
					}
					return
				}
				// whole counts the entries kept, and checks each of them.
				whole := func() int {
					t.Helper()
					kept, err := d.LocalSince(0, 100)
					if err != nil {
						t.Fatal(err)
					}
					for _, sf := range kept {
						env, err := ParseEnvelope("f", sf)
						if err != nil {
							t.Fatal(err)
						}
						for _, b := range env.Blocks {
							if data, err := d.ReadBlock(b.Id); err != nil || !bytes.Equal(data, all.blocks[string(b.Id)]) {
								t.Fatalf("stopped before operation %d: an entry kept is not whole: %v", n, err)
							}
						}
					}
					return len(kept)
				}
				if kept := whole(); kept > 0 {
					partly++
				}
				if _, err := d.GC(testNow, 24*time.Hour); err != nil {
					t.Fatal(err)
				}
				c, err := d.Counts()
				if err != nil {
					t.Fatal(err)
				}
				left, err := d.disk.ReadDir("tmp")
				if onDisk := len(d.files()); err != nil || onDisk != c.Blocks || len(left) != 0 {
					t.Fatalf("stopped before operation %d: %d files for %d blocks, %d temporary ones (%v)", n, onDisk, c.Blocks, len(left), err)
				}
				pull(t, d)
				if c, err := d.Counts(); err != nil || whole() != files || c.Needed != 0 || c.Damaged != 0 {
					t.Fatalf("stopped before operation %d, then started again: %+v, %v", n, c, err)
				}
				d.Close()
			}
		})
	}
}

// TestDiskThatRefusesNames: the contents are on the disk, which then refuses
// their names. Nothing is adopted nor left behind, the reason is said, and all
// of it is received again once the disk takes it.
func TestDiskThatRefusesNames(t *testing.T) {
	all := filesOf(t, testKey(t, "f", 1, 1), 2*fewDirs, 1)
	st, disk := newSyncedStore(t)
	for id := range all.blocks { // directories that earlier blocks made
		if err := disk.MkdirAll(path.Dir(blockPath([]byte(id))), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	f := NewFolder(st, testClock, nil)
	all.announce(t, f)
	counts := func() Counts {
		t.Helper()
		c, err := st.Counts()
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	disk.refuses = syscall.EIO
	if s, err := f.Pull(context.Background(), all.blocks); err != nil || s.Applied != 0 || s.Failed == 0 {
		t.Fatalf("pull: %+v, %v", s, err)
	}
	if status, err := f.Status(); err != nil || !strings.Contains(status.Error, syscall.EIO.Error()) {
		t.Fatalf("status: %+v, %v", status, err)
	}
	if c := counts(); c.Entries != 0 || c.Blocks != 0 {
		t.Fatalf("%+v", c)
	}
	disk.refuses = nil
	if _, err := st.GC(testNow, 24*time.Hour); err != nil {
		t.Fatal(err)
	}
	for name, e := range disk.FS.(*fsys.MemFS).Snapshot("") {
		if !e.Dir {
			t.Fatalf("%s is still on the disk", name)
		}
	}
	if s, err := f.Pull(context.Background(), all.blocks); err != nil || s.Applied != len(all.entries) {
		t.Fatalf("pull once the disk is well: %+v, %v", s, err)
	}
	if status, err := f.Status(); err != nil || status.Error != "" {
		t.Fatalf("status once the disk is well: %+v, %v", status, err)
	}
	if c := counts(); c.Entries != len(all.entries) || c.Blocks != len(all.blocks) {
		t.Fatalf("%+v", c)
	}
}

// TestDiskFullInTheMiddleOfABatch: what has its name when the disk is full is
// recorded, and is not asked for again at each attempt.
func TestDiskFullInTheMiddleOfABatch(t *testing.T) {
	all := filesOf(t, testKey(t, "f", 1, 1), 10, 1)
	st, disk := newSyncedStore(t)
	f := NewFolder(st, testClock, nil)
	all.announce(t, f)
	disk.full, disk.room = true, 4
	s, err := f.Pull(context.Background(), all.blocks)
	if err != nil || s.Applied != 4 || s.Failed != 6 {
		t.Fatalf("pull: %+v, %v", s, err)
	}
	if status, err := f.Status(); err != nil || !strings.Contains(status.Error, syscall.ENOSPC.Error()) {
		t.Fatalf("status: %+v, %v", status, err)
	}
	if left, err := disk.ReadDir("tmp"); err != nil || len(left) != 0 {
		t.Fatalf("%d temporary files left (%v)", len(left), err)
	}
	disk.full = false
	asked := &counted{src: all.blocks}
	if s, err := f.Pull(context.Background(), asked); err != nil || s.Applied != 6 || asked.n != 6 {
		t.Fatalf("pull once there is room: %+v, %v, %d blocks asked for", s, err, asked.n)
	}
}

// TestSlowReceptionIsRecordedInTime: over a slow link, what a node receives
// is its own a few seconds later, not at the hundredth file.
func TestSlowReceptionIsRecordedInTime(t *testing.T) {
	k := testKey(t, "f", 1, 1)
	all := filesOf(t, k, 40, 1)
	st, _ := newSyncedStore(t)
	clock, each := testNow, batchTime/4
	f := NewFolder(st, func() time.Time { return clock }, nil)
	all.announce(t, f)
	received := 0
	s, err := f.Pull(context.Background(), onFetch{all.blocks, func([]byte) {
		c, err := st.Counts()
		if late := int(batchTime / each); err != nil || c.Entries < received-late {
			t.Errorf("%d files received, %d adopted (%v)", received, c.Entries, err)
		}
		received++
		clock = clock.Add(each)
	}})
	if err != nil || s.Applied != 40 {
		t.Fatalf("pull: %+v, %v", s, err)
	}
}

// TestInterruptedPullKeepsWhatCame: a reception that is stopped does not start
// again from the last batch.
func TestInterruptedPullKeepsWhatCame(t *testing.T) {
	k := testKey(t, "f", 1, 1)
	all := filesOf(t, k, 40, 1)
	st, _ := newSyncedStore(t)
	f := NewFolder(st, testClock, nil)
	all.announce(t, f)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	received := 0
	s, err := f.Pull(ctx, onFetch{all.blocks, func([]byte) {
		if received++; received == 25 {
			stop()
		}
	}})
	if !errors.Is(err, context.Canceled) || s.Applied < 24 {
		t.Fatalf("pull: %+v, %v", s, err)
	}
	if c, err := st.Counts(); err != nil || c.Entries != s.Applied {
		t.Fatalf("%+v, %v; want %d entries", c, err, s.Applied)
	}
}

// TestSharedContentIsAskedForOnce: two files of the same content that come
// together have one block between them.
func TestSharedContentIsAskedForOnce(t *testing.T) {
	k := testKey(t, "f", 1, 1)
	st, _ := newSyncedStore(t)
	f := NewFolder(st, testClock, nil)
	all := sent{blocks: blocksOf(t, k, []byte("the same"))}
	for i, name := range []string{"one", "two"} {
		_, sf := sealedFile(t, k, name, []byte("the same"), 1)
		sf.Sequence = uint64(i + 1)
		all.entries = append(all.entries, sf)
	}
	all.announce(t, f)
	asked := &counted{src: all.blocks}
	if s, err := f.Pull(context.Background(), asked); err != nil || s.Applied != 2 || asked.n != 1 {
		t.Fatalf("pull: %+v, %v, %d blocks asked for", s, err, asked.n)
	}
}

// onRename is a disk that does something before it names a file.
type onRename struct {
	fsys.FS
	do func()
}

func (d *onRename) Rename(oldname, newname string) error {
	if do := d.do; do != nil {
		d.do = nil
		do()
	}
	return d.FS.Rename(oldname, newname)
}

// TestPurgedKeyLeavesNoBlock: a purge comes while the node receives or records
// blocks that the older key opens, for a new entry or in the place of damaged
// ones. They go as those of the entries that the purge deletes, at once.
func TestPurgedKeyLeavesNoBlock(t *testing.T) {
	old, cur := testKey(t, "f", 1, 1), testKey(t, "f", 2, 2)
	dev := identity.ComputeID([]byte("a"), nil)
	for _, tc := range []struct {
		name               string
		damaged, recording bool
	}{
		{"a new entry being received", false, false},
		{"a new entry being recorded", false, true},
		{"a damaged block being received", true, false},
		{"a damaged block being recorded", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			disk := &onRename{FS: fsys.NewMemFS("node", testClock)}
			st, err := OpenStore("f", filepath.Join(t.TempDir(), "vault.db"), disk, index.Options{})
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			f := NewFolder(st, testClock, nil)
			n := keep(t, f, dev, 0, old, "x")
			n = keep(t, f, dev, n, cur, "x")
			seen, err := st.LastEntry()
			if err != nil {
				t.Fatal(err)
			}
			late := filesOf(t, old, 1, 3)
			if tc.damaged {
				late.blocks = blocksOf(t, old, []byte(fmt.Sprintf("x under key %x", old.ID))) // of keep
				for id := range late.blocks {
					if err := disk.Remove(blockPath([]byte(id))); err != nil {
						t.Fatal(err)
					}
					if ok, err := st.HasBlock([]byte(id)); err != nil || ok {
						t.Fatalf("setup: the block is still there: %v, %v", ok, err)
					}
				}
			} else {
				late.entries[0].Sequence = n + 1
				late.announce(t, f)
			}
			purged := make(chan error, 1)
			purge := func() {
				go func() {
					_, err := st.Purge(&pb.VaultPurge{Generation: 2, KeepKeyId: cur.ID, ForgetKeyIds: [][]byte{old.ID}, IndexId: st.IndexID(), MaxSequence: seen})
					purged <- err
				}()
				for end := time.Now().Add(time.Minute); time.Now().Before(end); time.Sleep(time.Millisecond) {
					if keys, err := st.Retired(); err == nil && len(keys) == 1 {
						return // what remains waits for the end of the record
					}
				}
			}
			if tc.recording {
				disk.do = purge
			}
			asked := 0
			s, err := f.Pull(context.Background(), onFetch{late.blocks, func([]byte) {
				if asked++; asked == 1 && !tc.recording {
					purge()
				}
			}})
			if err != nil || s.Applied != 0 || asked != len(late.blocks) {
				t.Fatalf("pull: %+v, %v, %d blocks asked for", s, err, asked)
			}
			if err := <-purged; err != nil {
				t.Fatal(err)
			}
			left := 0
			for _, e := range disk.FS.(*fsys.MemFS).Snapshot("") {
				if !e.Dir {
					left++
				}
			}
			if left != 1 {
				t.Fatalf("%d files on the disk, want the block of the current key", left)
			}
			if c, err := st.Counts(); err != nil || c.Blocks != 1 || c.Entries != 1 || c.Damaged != 0 {
				t.Fatalf("%+v, %v", c, err)
			}
		})
	}
}

// TestCollectionDuringABatch: the temporary files of what is being received
// are not those that a stop left behind.
func TestCollectionDuringABatch(t *testing.T) {
	k := testKey(t, "f", 1, 1)
	all := filesOf(t, k, 10, 1)
	st, _ := newSyncedStore(t)
	f := NewFolder(st, testClock, nil)
	all.announce(t, f)
	s, err := f.Pull(context.Background(), onFetch{all.blocks, func([]byte) {
		if _, err := st.GC(testNow, 0); err != nil {
			t.Error(err)
		}
	}})
	if err != nil || s.Applied != 10 {
		t.Fatalf("pull: %+v, %v", s, err)
	}
	if c, err := st.Counts(); err != nil || c.Entries != 10 || c.Blocks != 10 {
		t.Fatalf("%+v, %v", c, err)
	}
}
