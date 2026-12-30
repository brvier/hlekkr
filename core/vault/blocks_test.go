package vault

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hlekkr/core/fsys"
	"hlekkr/core/identity"
	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

// dyingStore is a store whose node can stop at any operation on its disk.
type dyingStore struct {
	*Store
	t        *testing.T
	disk     *fsys.MemFS
	path     string
	oneByOne bool // the disk cannot be asked for all of it
}

func newDyingStore(t *testing.T) *dyingStore {
	d := &dyingStore{t: t, disk: fsys.NewMemFS("node", testClock), path: filepath.Join(t.TempDir(), "vault.db")}
	d.open()
	t.Cleanup(func() { d.Close() })
	return d
}

func (d *dyingStore) open() {
	d.t.Helper()
	st, err := OpenStore("f", d.path, &syncedDisk{FS: d.disk, oneByOne: d.oneByOne}, index.Options{})
	if err != nil {
		d.t.Fatal(err)
	}
	d.Store = st
}

// die runs fn, stops the node before its operation number n, and starts it
// again.
func (d *dyingStore) die(n int, fn func()) {
	d.t.Helper()
	if !d.dies(n, fn) {
		d.t.Fatal("the node did not stop where it should")
	}
}

// dies is die, for a fn that may end before its operation number n: the node
// is then left as it is.
func (d *dyingStore) dies(n int, fn func()) (stopped bool) {
	d.t.Helper()
	func() {
		defer func() {
			r := recover()
			if stopped = r == fsys.ErrCrash; r != nil && !stopped {
				panic(r)
			}
		}()
		d.disk.CrashAfter(n)
		fn()
	}()
	if !stopped {
		d.disk.CrashAfter(0)
		return false
	}
	d.disk.Crash()
	d.Close()
	d.open()
	return true
}

// files lists the IDs of the blocks on the disk.
func (d *dyingStore) files() map[string]bool {
	out := map[string]bool{}
	for name, e := range d.disk.Snapshot("") {
		if !e.Dir && strings.HasPrefix(name, "blocks/") {
			out[filepath.Base(name)] = true
		}
	}
	return out
}

// A node that stops while it deletes the blocks of a purge finishes when it
// starts again: what a retired key opens does not stay on its disk.
func TestPurgeCutShortIsFinished(t *testing.T) {
	names := []string{"a", "b", "c", "d"}
	for n := 1; n <= len(names); n++ {
		t.Run(fmt.Sprint("stop before file ", n), func(t *testing.T) {
			d := newDyingStore(t)
			f := NewFolder(d.Store, testClock, nil)
			old, cur := testKey(t, "f", 1, 1), testKey(t, "f", 2, 2)
			dev := identity.ComputeID([]byte("a"), nil)
			seq := keep(t, f, dev, 0, old, names...)
			keep(t, f, dev, seq, cur, names...)
			last, err := d.LastEntry()
			if err != nil {
				t.Fatal(err)
			}
			d.die(n, func() {
				d.Purge(&pb.VaultPurge{Generation: 2, KeepKeyId: cur.ID, ForgetKeyIds: [][]byte{old.ID}, IndexId: d.IndexID(), MaxSequence: last})
			})
			if c, _ := d.Counts(); c.Entries != len(names) || len(d.files()) == len(names) {
				t.Fatalf("setup: %+v, %d files", c, len(d.files()))
			}
			if _, err := d.GC(testNow, 30*24*time.Hour); err != nil {
				t.Fatal(err)
			}
			left := d.files()
			for _, name := range names {
				for id := range blocksOf(t, cur, []byte(fmt.Sprintf("%s under key %x", name, cur.ID))) {
					if h := fmt.Sprintf("%x", id); !left[h] {
						t.Fatalf("a block of the current key is gone")
					} else {
						delete(left, h)
					}
				}
			}
			if len(left) != 0 {
				t.Fatalf("%d blocks of the retired key left on the disk", len(left))
			}
		})
	}
}

// A node can stop at any operation on its disk, of a reception as of a purge.
// Each file it kept is whole, and it ends with what it would have had.
func TestStopAtAnyMoment(t *testing.T) {
	old, cur := testKey(t, "f", 1, 1), testKey(t, "f", 2, 2)
	dev := identity.ComputeID([]byte("a"), nil)
	blocks := src{}
	var sent []*pb.SealedFile
	for _, s := range []struct {
		key     *Key
		name    string
		content string
		version uint64
	}{
		{old, "stays", "the same all along", 1},
		{old, "changes", "at first", 1},
		{old, "changes", "then", 2},
		{cur, "stays", "the same all along", 1},
		{cur, "changes", "then", 2},
	} {
		_, sf := sealedFile(t, s.key, s.name, []byte(s.content), s.version)
		sf.Sequence = uint64(len(sent) + 1)
		sent = append(sent, sf)
		maps.Copy(blocks, blocksOf(t, s.key, []byte(s.content)))
	}
	const retention = 24 * time.Hour
	work := func(d *dyingStore) {
		f := NewFolder(d.Store, testClock, nil)
		for _, sf := range sent {
			if _, err := f.ApplyRemote(dev, []byte("A"), nil, []*pb.SealedFile{sf}); err != nil {
				t.Fatal(err)
			}
			f.Pull(context.Background(), blocks)
		}
		if _, err := d.Purge(&pb.VaultPurge{Generation: 2, KeepKeyId: cur.ID, ForgetKeyIds: [][]byte{old.ID}, IndexId: d.IndexID(), MaxSequence: d.Sequence()}); err != nil {
			t.Fatal(err)
		}
		if _, err := d.GC(testNow, retention); err != nil {
			t.Fatal(err)
		}
	}
	// whole checks each file kept, and returns the blocks they use.
	whole := func(d *dyingStore) map[string]bool {
		t.Helper()
		used := map[string]bool{}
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
				if _, err := d.ReadBlock(b.Id); err != nil {
					t.Fatalf("a file kept is not whole: %v", err)
				}
				used[fmt.Sprintf("%x", b.Id)] = true
			}
		}
		return used
	}
	for n := 1; ; n++ {
		d := newDyingStore(t)
		if !d.dies(n, func() { work(d) }) {
			if n < 20 {
				t.Fatalf("setup: only %d operations", n)
			}
			return
		}
		whole(d)
		work(d)
		if c, err := d.Counts(); err != nil || c.Entries != 2 || c.Needed != 0 || c.Damaged != 0 {
			t.Fatalf("stopped before operation %d, then started again: %+v, %v", n, c, err)
		}
		if used, files := whole(d), d.files(); !maps.Equal(used, files) {
			t.Fatalf("stopped before operation %d: %d files on the disk for %d blocks", n, len(files), len(used))
		}
	}
}

// A block stored again before the node could finish deleting it is kept, also
// when others are deleted before the node notices.
func TestBlockStoredAgainIsNotDeleted(t *testing.T) {
	d := newDyingStore(t)
	k := testKey(t, "f", 1, 1)
	dev := identity.ComputeID([]byte("a"), nil)
	const retention = 30 * 24 * time.Hour
	store := func(content string, at time.Time) {
		for id, data := range blocksOf(t, k, []byte(content)) {
			if err := d.PutBlock([]byte(id), data, at); err != nil {
				t.Fatal(err)
			}
		}
	}
	back := fmt.Sprintf("back under key %x", k.ID) // what keep gives this name
	store(back, testNow.Add(-2*retention))
	store("unused", testNow.Add(-2*retention))
	grow(t, d.Store, retention)
	d.die(1, func() { d.GC(testNow, retention) })
	if c, _ := d.Counts(); c.Blocks != 0 || len(d.files()) != 2 {
		t.Fatalf("setup: %+v, %d files", c, len(d.files()))
	}

	keep(t, NewFolder(d.Store, testClock, nil), dev, 0, k, "back")
	store("unused too", testNow.Add(-2*retention))
	n := grow(t, d.Store, retention)
	if last, err := d.GC(testNow, retention); err != nil || n+last != 2 {
		t.Fatalf("collected %d blocks (%v), want 2", n+last, err)
	}
	for id, data := range blocksOf(t, k, []byte(back)) {
		if b, err := d.ReadBlock([]byte(id)); err != nil || !bytes.Equal(b, data) {
			t.Fatalf("the block of a file is gone: %v", err)
		}
	}
	if n := len(d.files()); n != 1 {
		t.Fatalf("%d files left", n)
	}
}

// slowDisk takes its time to delete a file.
type slowDisk struct{ fsys.FS }

func (d slowDisk) Remove(name string) error {
	time.Sleep(5 * time.Millisecond)
	return d.FS.Remove(name)
}

// Files arrive while the node deletes blocks that nothing used for long, and
// they are made of the same ones: what the node adopts is on its disk.
func TestBlocksStoredDuringACollectionStay(t *testing.T) {
	st, err := OpenStore("f", filepath.Join(t.TempDir(), "vault.db"), slowDisk{fsys.NewMemFS("node", testClock)}, index.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	k := testKey(t, "f", 1, 1)
	const retention = 24 * time.Hour
	var names []string
	blocks := src{}
	for i := range 60 {
		name := fmt.Sprint("file ", i)
		names = append(names, name)
		maps.Copy(blocks, blocksOf(t, k, []byte(fmt.Sprintf("%s under key %x", name, k.ID)))) // as keep
	}
	for id, data := range blocks {
		if err := st.PutBlock([]byte(id), data, testNow.Add(-2*retention)); err != nil {
			t.Fatal(err)
		}
	}
	grow(t, st, retention)
	collected := make(chan error, 1)
	go func() {
		_, err := st.GC(testNow, retention)
		collected <- err
	}()
	for {
		c, err := st.Counts()
		if err != nil {
			t.Fatal(err)
		}
		if c.Blocks == 0 {
			break // forgotten: their files are being deleted
		}
	}
	keep(t, NewFolder(st, testClock, nil), identity.ComputeID([]byte("a"), nil), 0, k, names...)
	if err := <-collected; err != nil {
		t.Fatal(err)
	}
	lost := 0
	for id := range blocks {
		if _, err := st.ReadBlock([]byte(id)); err != nil {
			lost++
		}
	}
	if lost != 0 {
		t.Fatalf("%d of the %d blocks of the files adopted are not on the disk", lost, len(blocks))
	}
}

// A large file takes longer to receive than what nothing uses is kept: its
// first blocks are not collected before the last ones arrive.
func TestCollectionSparesBlocksBeingReceived(t *testing.T) {
	st := newStore(t)
	now := testNow
	f := NewFolder(st.Store, func() time.Time { return now }, nil)
	k := testKey(t, "f", 1, 1)
	dev := identity.ComputeID([]byte("a"), nil)
	large := append(bytes.Repeat([]byte("1"), index.BlockSize), "end"...)
	_, big := sealedFile(t, k, "big", large, 1)
	big.Sequence = 1
	if _, err := f.ApplyRemote(dev, []byte("A"), nil, []*pb.SealedFile{big}); err != nil {
		t.Fatal(err)
	}
	all := blocksOf(t, k, large)
	env, _ := ParseEnvelope("f", big)
	first := src{string(env.Blocks[0].Id): all[string(env.Blocks[0].Id)]}
	if s, _ := f.Pull(context.Background(), first); s.Deferred != 1 {
		t.Fatalf("setup: %+v", s)
	}
	unused := []byte("used by nothing")
	for id, data := range blocksOf(t, k, unused) {
		if err := st.PutBlock([]byte(id), data, now); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := st.GC(now, 24*time.Hour); err != nil || n != 0 {
		t.Fatalf("setup: collected %d blocks (%v)", n, err)
	}
	now = now.Add(48 * time.Hour)
	if n, err := st.GC(now, 24*time.Hour); err != nil || n != 1 {
		t.Fatalf("collected %d blocks (%v), want the one that nothing uses", n, err)
	}
	if ok, _ := st.HasBlock(env.Blocks[0].Id); !ok {
		t.Fatal("a block of a file being received was collected")
	}
}

// lose deletes the file of a block behind the store's back.
func (s testStore) lose(t *testing.T, id string) {
	t.Helper()
	if err := os.Remove(filepath.Join(s.dir, filepath.FromSlash(blockPath([]byte(id))))); err != nil {
		t.Fatal(err)
	}
}

// Two files hold the same content. The disk lost it, and nobody read it
// since: the second file is not taken for complete, the block is asked for.
func TestLostBlockIsNotReused(t *testing.T) {
	st := newStore(t)
	f := NewFolder(st.Store, testClock, nil)
	k := testKey(t, "f", 1, 1)
	dev := identity.ComputeID([]byte("a"), nil)
	seq := keep(t, f, dev, 0, k, "one")
	data := []byte(fmt.Sprintf("one under key %x", k.ID))
	blocks := blocksOf(t, k, data)
	for id := range blocks {
		st.lose(t, id)
	}
	_, copied := sealedFile(t, k, "a copy", data, 1)
	copied.Sequence = seq + 1
	if _, err := f.ApplyRemote(dev, []byte("A"), nil, []*pb.SealedFile{copied}); err != nil {
		t.Fatal(err)
	}
	if s, _ := f.Pull(context.Background(), src{}); s.Applied != 0 || s.Deferred == 0 {
		t.Fatalf("pull without a source: %+v", s)
	}
	if c, _ := st.Counts(); c.Damaged != 1 {
		t.Fatalf("the lost block is not reported: %+v", c)
	}
	if s, err := f.Pull(context.Background(), blocks); err != nil || s.Applied != 1 {
		t.Fatalf("pull: %+v, %v", s, err)
	}
	for id := range blocks {
		if b, err := st.ReadBlock([]byte(id)); err != nil || !bytes.Equal(b, blocks[id]) {
			t.Fatalf("the block was not stored again: %v", err)
		}
	}
}

// The entries of an older key are kept as long as the disk lacks a block of
// the entries that replace them: they may be the only copy left.
func TestNoPurgeWhileABlockIsLost(t *testing.T) {
	st := newStore(t)
	f := NewFolder(st.Store, testClock, nil)
	old, cur := testKey(t, "f", 1, 1), testKey(t, "f", 2, 2)
	dev := identity.ComputeID([]byte("a"), nil)
	seq := keep(t, f, dev, 0, old, "x", "y")
	keep(t, f, dev, seq, cur, "x", "y")
	blocks := blocksOf(t, cur, []byte(fmt.Sprintf("y under key %x", cur.ID)))
	for id := range blocks {
		st.lose(t, id)
	}
	ask := &pb.VaultPurge{Generation: 2, KeepKeyId: cur.ID, ForgetKeyIds: [][]byte{old.ID}, IndexId: st.IndexID(), MaxSequence: st.Sequence()}
	var refused PurgeRefused
	if n, err := st.Purge(ask); n != 0 || !errors.As(err, &refused) {
		t.Fatalf("purge removed %d entries: %v", n, err)
	}
	if c, _ := st.Counts(); c.Entries != 4 || c.Damaged != 1 {
		t.Fatalf("after the refusal: %+v", c)
	}
	if s, err := f.Pull(context.Background(), blocks); err != nil || s.Deferred+s.Failed != 0 {
		t.Fatalf("repair: %+v, %v", s, err)
	}
	if n, err := st.Purge(ask); err != nil || n != 2 {
		t.Fatalf("purge once the block is back: %d, %v", n, err)
	}
}
