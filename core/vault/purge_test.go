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
	"syscall"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/fsys"
	"hlekkr/core/identity"
	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

var testNow = time.Unix(1_800_000_000, 0)

func testClock() time.Time { return testNow }

// keep has a store adopt files sealed with a key, one per name, as announced
// by dev after its entry number seq. It returns the last number used.
func keep(t *testing.T, f *Folder, dev identity.DeviceID, seq uint64, k *Key, names ...string) uint64 {
	t.Helper()
	blocks := src{}
	var files []*pb.SealedFile
	for _, name := range names {
		data := []byte(fmt.Sprintf("%s under key %x", name, k.ID))
		_, sf := sealedFile(t, k, name, data, 1)
		seq++
		sf.Sequence = seq
		files = append(files, sf)
		maps.Copy(blocks, blocksOf(t, k, data))
	}
	if _, err := f.ApplyRemote(dev, []byte("A"), nil, files); err != nil {
		t.Fatal(err)
	}
	if st, err := f.Pull(context.Background(), blocks); err != nil || st.Applied != len(names) {
		t.Fatalf("pull %+v, %v", st, err)
	}
	return seq
}

// A node checks what it can of a purge request: each doubt refuses it all.
func TestPurgeRefusals(t *testing.T) {
	old, cur, other := testKey(t, "f", 1, 1), testKey(t, "f", 2, 2), testKey(t, "f", 1, 3)
	dev := identity.ComputeID([]byte("a"), nil)
	open := func(t *testing.T) *Folder {
		st := newStore(t)
		f := NewFolder(st.Store, testClock, nil)
		n := keep(t, f, dev, 0, old, "x", "y")
		keep(t, f, dev, n, cur, "x", "y")
		return f
	}
	valid := func(s *Store) *pb.VaultPurge {
		return &pb.VaultPurge{Folder: "f", Generation: 2, KeepKeyId: cur.ID, ForgetKeyIds: [][]byte{old.ID}, IndexId: s.IndexID(), MaxSequence: 4}
	}
	for name, change := range map[string]func(t *testing.T, f *Folder, p *pb.VaultPurge){
		"no key named, as version 0.14.4 asks":  func(_ *testing.T, _ *Folder, p *pb.VaultPurge) { p.ForgetKeyIds = nil },
		"the key to keep among the others":      func(_ *testing.T, _ *Folder, p *pb.VaultPurge) { p.ForgetKeyIds = [][]byte{old.ID, cur.ID} },
		"a key that is not one":                 func(_ *testing.T, _ *Folder, p *pb.VaultPurge) { p.ForgetKeyIds = [][]byte{{1, 2}} },
		"an unknown key to keep":                func(_ *testing.T, _ *Folder, p *pb.VaultPurge) { p.KeepKeyId = other.ID },
		"another generation of the key to keep": func(_ *testing.T, _ *Folder, p *pb.VaultPurge) { p.Generation = 3 },
		"generation 0":                          func(_ *testing.T, _ *Folder, p *pb.VaultPurge) { p.Generation = 0 },
		"another index":                         func(_ *testing.T, _ *Folder, p *pb.VaultPurge) { p.IndexId = []byte("other") },
		"no index":                              func(_ *testing.T, _ *Folder, p *pb.VaultPurge) { p.IndexId = nil },
		"entries this store does not have":      func(_ *testing.T, _ *Folder, p *pb.VaultPurge) { p.MaxSequence = 5 },
		"a more recent key to forget": func(_ *testing.T, _ *Folder, p *pb.VaultPurge) {
			p.KeepKeyId, p.Generation, p.ForgetKeyIds = old.ID, 1, [][]byte{cur.ID}
		},
		"an entry the device has not read": func(t *testing.T, f *Folder, _ *pb.VaultPurge) {
			keep(t, f, dev, 4, old, "z")
		},
		"more entries under the old key": func(t *testing.T, f *Folder, p *pb.VaultPurge) {
			keep(t, f, dev, 4, old, "z")
			p.MaxSequence = 5
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := open(t)
			s := f.Store()
			p := valid(s)
			change(t, f, p)
			before, _ := s.Counts()
			n, err := s.Purge(p)
			var refused PurgeRefused
			if n != 0 || !errors.As(err, &refused) {
				t.Fatalf("purge removed %d: %v", n, err)
			}
			if after, _ := s.Counts(); after != before {
				t.Fatalf("something was deleted: %+v, then %+v", before, after)
			}
			if r, _ := s.Retired(); len(r) != 0 {
				t.Fatalf("keys retired: %x", r)
			}
		})
	}

	f := open(t)
	s := f.Store()
	if n, err := s.Purge(valid(s)); err != nil || n != 2 {
		t.Fatalf("valid purge removed %d: %v", n, err)
	}
	if n, err := s.Purge(valid(s)); err != nil || n != 0 {
		t.Fatalf("the same request again: %d, %v", n, err)
	}
	back := &pb.VaultPurge{Folder: "f", Generation: 1, KeepKeyId: old.ID, ForgetKeyIds: [][]byte{cur.ID}, IndexId: s.IndexID(), MaxSequence: 4}
	if _, err := s.Purge(back); err == nil {
		t.Fatal("a retired key kept in place of the current one")
	}
}

// A purge deletes what only the old key opens, and nothing that the current
// one needs: neither a block both entries use, nor one just received for an
// entry that still waits for the others.
func TestPurgeKeepsBlocksInUse(t *testing.T) {
	st := newStore(t)
	f := NewFolder(st.Store, testClock, nil)
	old, cur := testKey(t, "f", 1, 1), testKey(t, "f", 2, 2)
	dev := identity.ComputeID([]byte("a"), nil)
	n := keep(t, f, dev, 0, old, "x")
	n = keep(t, f, dev, n, cur, "x")

	large := append(bytes.Repeat([]byte("1"), index.BlockSize), "end"...)
	_, big := sealedFile(t, cur, "big", large, 1)
	big.Sequence = n + 1
	if _, err := f.ApplyRemote(dev, []byte("A"), nil, []*pb.SealedFile{big}); err != nil {
		t.Fatal(err)
	}
	blocks := blocksOf(t, cur, large)
	env, _ := ParseEnvelope("f", big)
	first := src{string(env.Blocks[0].Id): blocks[string(env.Blocks[0].Id)]}
	if s, _ := f.Pull(context.Background(), first); s.Deferred != 1 {
		t.Fatalf("pull with half of the blocks: %+v", s)
	}
	removed, err := st.Purge(&pb.VaultPurge{Generation: 2, KeepKeyId: cur.ID, ForgetKeyIds: [][]byte{old.ID}, IndexId: st.IndexID(), MaxSequence: 2})
	if err != nil || removed != 1 {
		t.Fatalf("purge removed %d: %v", removed, err)
	}
	if ok, _ := st.HasBlock(env.Blocks[0].Id); !ok {
		t.Fatal("block received for an entry not adopted yet deleted")
	}
	if c, _ := st.Counts(); c.Entries != 1 || c.Blocks != 2 {
		t.Fatalf("after the purge: %+v", c)
	}
	if s, _ := f.Pull(context.Background(), blocks); s.Applied != 1 {
		t.Fatalf("pull of the rest: %+v", s)
	}
}

// The last entries may be the ones a purge removes: their numbers are not
// given again, even after a restart.
func TestSequenceSurvivesPurge(t *testing.T) {
	st := newStore(t)
	f := NewFolder(st.Store, testClock, nil)
	old, cur := testKey(t, "f", 1, 1), testKey(t, "f", 2, 2)
	dev := identity.ComputeID([]byte("a"), nil)
	n := keep(t, f, dev, 0, cur, "x")
	keep(t, f, dev, n, old, "x") // a late device
	if _, err := st.Purge(&pb.VaultPurge{Generation: 2, KeepKeyId: cur.ID, ForgetKeyIds: [][]byte{old.ID}, IndexId: st.IndexID(), MaxSequence: 2}); err != nil {
		t.Fatal(err)
	}
	if last, _ := st.LastEntry(); last != 1 || st.Sequence() != 2 {
		t.Fatalf("last entry %d, sequence %d", last, st.Sequence())
	}
	id := st.IndexID()
	st.Close()
	fs, err := fsys.NewBasicFS(st.dir)
	if err != nil {
		t.Fatal(err)
	}
	again, err := OpenStore("f", filepath.Join(st.dir, "vault.db"), fs, index.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if again.Sequence() != 2 || !bytes.Equal(again.IndexID(), id) {
		t.Fatalf("after a restart: sequence %d, index changed: %v", again.Sequence(), !bytes.Equal(again.IndexID(), id))
	}
}

// A store of version 0.14.4 does not say which numbers it already gave. One
// that was purged gets a new index, so that every device reads it again; the
// others are left alone, and what they hold too.
func TestStoreOfEarlierVersion(t *testing.T) {
	for _, purged := range []bool{false, true} {
		t.Run(fmt.Sprintf("purged=%v", purged), func(t *testing.T) {
			st := newStore(t)
			f := NewFolder(st.Store, testClock, nil)
			keep(t, f, identity.ComputeID([]byte("a"), nil), 0, testKey(t, "f", 2, 2), "x", "y")
			if _, err := st.db.Exec(`DELETE FROM meta WHERE key='sequence'; DROP TABLE damaged`); err != nil {
				t.Fatal(err)
			}
			gone := testKey(t, "f", 1, 1)
			if purged {
				if _, err := st.db.Exec(`INSERT INTO retired(key_id) VALUES (?)`, gone.ID); err != nil {
					t.Fatal(err)
				}
				if _, err := st.db.Exec(`UPDATE meta SET value=? WHERE key='floor'`, []byte{0, 0, 0, 2}); err != nil {
					t.Fatal(err)
				}
			}
			id := st.IndexID()
			st.Close()
			fs, err := fsys.NewBasicFS(st.dir)
			if err != nil {
				t.Fatal(err)
			}
			again, err := OpenStore("f", filepath.Join(st.dir, "vault.db"), fs, index.Options{})
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Equal(again.IndexID(), id) == purged {
				t.Fatalf("index renewed: %v", !purged)
			}
			if c, err := again.Counts(); err != nil || c.Entries != 2 || c.Blocks != 2 || again.Sequence() != 2 {
				t.Fatalf("content: %+v, sequence %d, %v", c, again.Sequence(), err)
			}
			if purged {
				// What that purge refused stays refused.
				_, late := sealedFile(t, testKey(t, "f", 1, 7), "z", []byte("late"), 1)
				if rej, _, err := again.PutRemote(identity.ComputeID([]byte("b"), nil), []byte("B"), nil, []*pb.SealedFile{late}); err != nil || len(rej) != 1 {
					t.Fatalf("entry below the generation of the purge: %v, %v", rej, err)
				}
			}
			id = again.IndexID()
			again.Close()
			if again, err = OpenStore("f", filepath.Join(st.dir, "vault.db"), fs, index.Options{}); err != nil {
				t.Fatal(err)
			}
			defer again.Close()
			if !bytes.Equal(again.IndexID(), id) {
				t.Fatal("index renewed at each start")
			}
		})
	}
}

// An update that says it follows one that never came is kept, without
// letting the store believe that it has everything before it.
func TestStoreNoticesMissedUpdate(t *testing.T) {
	st := newStore(t)
	k := testKey(t, "f", 1, 1)
	dev := identity.ComputeID([]byte("a"), nil)
	put := func(seq, prev uint64) bool {
		t.Helper()
		_, sf := sealedFile(t, k, fmt.Sprint("file ", seq), nil, 1)
		sf.Sequence = seq
		_, missed, err := st.PutRemote(dev, []byte("A"), proto.Uint64(prev), []*pb.SealedFile{sf})
		if err != nil {
			t.Fatal(err)
		}
		return missed
	}
	reached := func() uint64 { _, n, _ := st.RemoteState(dev); return n }
	if put(1, 0) || reached() != 1 {
		t.Fatalf("first update: reached %d", reached())
	}
	if !put(3, 2) || reached() != 1 {
		t.Fatalf("update after a missed one: reached %d", reached())
	}
	if put(2, 1) || put(3, 2) || reached() != 3 {
		t.Fatalf("updates sent again: reached %d", reached())
	}
	if c, _ := st.Counts(); c.Needed != 3 {
		t.Fatalf("%d entries to adopt, want 3", c.Needed)
	}
}

// A block that the disk lost or altered is not served, counts as damaged,
// and comes back from a device that has it.
func TestDamagedBlocksAreFetchedAgain(t *testing.T) {
	st := newStore(t)
	var events []Event
	f := NewFolder(st.Store, testClock, func(e Event) { events = append(events, e) })
	k := testKey(t, "f", 1, 1)
	dev := identity.ComputeID([]byte("a"), nil)
	keep(t, f, dev, 0, k, "altered", "lost", "intact")
	all := src{}
	var ids [][]byte
	for _, name := range []string{"altered", "lost"} {
		blocks := blocksOf(t, k, []byte(fmt.Sprintf("%s under key %x", name, k.ID)))
		maps.Copy(all, blocks)
		for id := range blocks {
			ids = append(ids, []byte(id))
		}
	}
	file := func(id []byte) string { return filepath.Join(st.dir, filepath.FromSlash(blockPath(id))) }
	if err := os.WriteFile(file(ids[0]), []byte("rust"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(file(ids[1])); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if _, err := st.ReadBlock(id); !errors.Is(err, ErrCorruptBlock) {
			t.Fatalf("read of a damaged block: %v", err)
		}
	}
	if c, _ := st.Counts(); c.Damaged != 2 || c.Blocks != 3 {
		t.Fatalf("counts: %+v", c)
	}
	// Nobody has them for now.
	if s, err := f.Pull(context.Background(), src{}); err != nil || s.Deferred != 2 {
		t.Fatalf("pull without a source: %+v, %v", s, err)
	}
	if s, err := f.Pull(context.Background(), all); err != nil || s.Deferred != 0 {
		t.Fatalf("pull: %+v, %v", s, err)
	}
	for _, id := range ids {
		if b, err := st.ReadBlock(id); err != nil || !bytes.Equal(b, all[string(id)]) {
			t.Fatalf("block not repaired: %v", err)
		}
	}
	if c, _ := st.Counts(); c.Damaged != 0 || c.Blocks != 3 || c.Entries != 3 {
		t.Fatalf("counts after the repair: %+v", c)
	}
	if last := events[len(events)-1]; last.Type != "vault-block-repaired" || last.Count != 2 {
		t.Fatalf("events: %+v", events)
	}

	// Read again while it is damaged, then stored: it does not stay marked.
	os.WriteFile(file(ids[0]), []byte("rust"), 0o600)
	st.ReadBlock(ids[0])
	if err := st.PutBlock(ids[0], all[string(ids[0])], testNow); err != nil {
		t.Fatal(err)
	}
	if ok, _ := st.HasBlock(ids[0]); !ok {
		t.Fatal("block stored again still counts as damaged")
	}
}

// fullFS is a disk that refuses to write once it holds room more files.
type fullFS struct {
	fsys.FS
	room int
}

type fullFile struct {
	fsys.File
	full bool
}

func (f fullFile) Write(b []byte) (int, error) {
	if f.full {
		n, _ := f.File.Write(b[:len(b)/2])
		return n, syscall.ENOSPC
	}
	return f.File.Write(b)
}

func (d *fullFS) OpenFile(name string, flag int, perm os.FileMode) (fsys.File, error) {
	f, err := d.FS.OpenFile(name, flag, perm)
	d.room--
	return fullFile{File: f, full: d.room < 0}, err
}

// A full disk stops the pull at the first refusal, leaves no half-written
// block behind, says why, and everything goes on once there is room.
func TestFullDiskIsReported(t *testing.T) {
	dir := t.TempDir()
	basic, err := fsys.NewBasicFS(dir)
	if err != nil {
		t.Fatal(err)
	}
	disk := &fullFS{FS: basic, room: 2}
	st, err := OpenStore("f", filepath.Join(dir, "vault.db"), disk, index.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	f := NewFolder(st, testClock, nil)
	k := testKey(t, "f", 1, 1)
	dev := identity.ComputeID([]byte("a"), nil)
	asked := &counted{src: src{}}
	var files []*pb.SealedFile
	for i := range 10 {
		data := []byte(fmt.Sprint("content ", i))
		_, sf := sealedFile(t, k, fmt.Sprint("file ", i), data, 1)
		sf.Sequence = uint64(i + 1)
		files = append(files, sf)
		maps.Copy(asked.src, blocksOf(t, k, data))
	}
	if _, err := f.ApplyRemote(dev, []byte("A"), nil, files); err != nil {
		t.Fatal(err)
	}
	s, err := f.Pull(context.Background(), asked)
	if err != nil || s.Applied != 2 || s.Failed != 1 || asked.n != 3 {
		t.Fatalf("pull: %+v, %d blocks fetched, %v", s, asked.n, err)
	}
	if status, _ := f.Status(); !strings.Contains(status.Error, syscall.ENOSPC.Error()) || status.Needed != 8 {
		t.Fatalf("status: %+v", status)
	}
	if left, _ := os.ReadDir(filepath.Join(dir, "tmp")); len(left) != 0 {
		t.Fatalf("%d half-written blocks left", len(left))
	}
	disk.room = 100
	if s, err := f.Pull(context.Background(), asked); err != nil || s.Applied != 8 {
		t.Fatalf("pull once there is room: %+v, %v", s, err)
	}
	if status, _ := f.Status(); status.Error != "" {
		t.Fatalf("status once there is room: %+v", status)
	}
}

type counted struct {
	src
	n int
}

func (c *counted) FetchSealed(ctx context.Context, d []identity.DeviceID, folder string, id []byte, size uint32) ([]byte, error) {
	c.n++
	return c.src.FetchSealed(ctx, d, folder, id, size)
}

// A key purged while the blocks of an entry are being fetched does not come
// back with that entry.
func TestEntryOfAKeyPurgedMeanwhile(t *testing.T) {
	st := newStore(t)
	f := NewFolder(st.Store, testClock, nil)
	old, cur := testKey(t, "f", 1, 1), testKey(t, "f", 2, 2)
	dev := identity.ComputeID([]byte("a"), nil)
	n := keep(t, f, dev, 0, old, "x")
	n = keep(t, f, dev, n, cur, "x")
	_, late := sealedFile(t, old, "late", []byte("late"), 1)
	late.Sequence = n + 1
	if _, err := f.ApplyRemote(dev, []byte("A"), nil, []*pb.SealedFile{late}); err != nil {
		t.Fatal(err)
	}
	purge := &purgeMeanwhile{src: blocksOf(t, old, []byte("late")), do: func() {
		if _, err := st.Purge(&pb.VaultPurge{Generation: 2, KeepKeyId: cur.ID, ForgetKeyIds: [][]byte{old.ID}, IndexId: st.IndexID(), MaxSequence: 2}); err != nil {
			t.Error(err)
		}
	}}
	if s, _ := f.Pull(context.Background(), purge); s.Applied != 0 {
		t.Fatalf("pull: %+v", s)
	}
	if c, _ := st.Counts(); c.Entries != 1 || c.Needed != 0 {
		t.Fatalf("after the purge: %+v", c)
	}
}

type purgeMeanwhile struct {
	src
	do func()
}

func (p *purgeMeanwhile) FetchSealed(ctx context.Context, d []identity.DeviceID, folder string, id []byte, size uint32) ([]byte, error) {
	p.do()
	return p.src.FetchSealed(ctx, d, folder, id, size)
}
