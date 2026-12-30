package engine

import (
	"fmt"
	"io/fs"
	"maps"
	"math/rand/v2"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"hlekkr/core/brand"
	"hlekkr/core/fsys"
	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

// liveIndex lists the entries of the index that are not deleted.
func liveIndex(t *testing.T, n *tnode) []string {
	t.Helper()
	var out []string
	if err := n.db.LocalAll(func(fi *pb.FileInfo) error {
		if !fi.Deleted {
			out = append(out, fi.Name)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

// treeNames lists what the folder holds, sorted.
func treeNames(n *tnode) []string {
	return slices.Sorted(maps.Keys(n.fs.Snapshot(brand.ReservedDir)))
}

// checkScanned scans and checks that the index then says what the folder
// holds, and that a second scan finds nothing to record.
func checkScanned(t *testing.T, n *tnode, what string) ScanStats {
	t.Helper()
	st := n.scan()
	if got, want := liveIndex(t, n), treeNames(n); !slices.Equal(got, want) {
		t.Fatalf("%s: index %q, folder %q", what, got, want)
	}
	if again := n.scan(); again.Changed != 0 || again.Deleted != 0 {
		t.Fatalf("%s: a second scan records %+v", what, again)
	}
	return st
}

// TestScanFollowsIndexOrder (D65): the scan walks the folder in the order of
// the index's names, where a directory's content comes after the names that
// sort before its own followed by "/". A walk in another order would take a
// file it has not reached yet for a deleted one.
func TestScanFollowsIndexOrder(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a := newNode(t, "a", clock, Config{})
	names := []string{
		"a/x", "a/y/z", "a.txt", "a-b", "a b", "a!", "a0", "a/x.d/1", "a/x-1", "a/x0",
		"a.d/in", "a-d/in", "a d/in", "é/1", "é.txt", "ab", "b", "A", "a/y.txt", "a/y z",
	}
	for _, name := range names {
		a.write(name, name)
	}
	if st := checkScanned(t, a, "first scan"); st.Deleted != 0 {
		t.Fatalf("first scan: %+v", st)
	}

	// Files go, among them a whole subtree, and others come between them.
	a.fs.UserDo(func() error { return a.fs.RemoveAll("a/y") })
	a.fs.UserDo(func() error { return a.fs.Remove("a.txt") })
	a.fs.UserDo(func() error { return a.fs.Remove("é/1") })
	a.write("a/y", "now a file")
	a.write("a,new", "x")
	a.write("a/x.d/0", "x")
	a.write("zz/deep/er", "x")
	before := a.db.Sequence()
	st := checkScanned(t, a, "after changes")
	// Gone: a/y/z, a.txt, é/1. Changed: a/y (a directory became a file),
	// a,new, a/x.d/0, zz, zz/deep, zz/deep/er.
	if st.Deleted != 3 || st.Changed != 6 {
		t.Fatalf("after changes: %+v", st)
	}
	// The deletions are recorded after the changes.
	changes, err := a.db.LocalSince(before, 100)
	if err != nil {
		t.Fatal(err)
	}
	deleted := false
	for _, fi := range changes {
		if !fi.Deleted && deleted {
			t.Fatalf("change %s recorded after a deletion", fi.Name)
		}
		deleted = deleted || fi.Deleted
	}
}

// TestScanRandomTrees: whatever the names, and through several pages of the
// index, a scan leaves the index saying what the folder holds.
func TestScanRandomTrees(t *testing.T) {
	parts := []string{"a", "b", "a.", "a-", "a ", "a0", "a_", "é", "A", "ab", "a,b", "a!", "~", "a/"}
	for seed := range uint64(12) {
		rng := rand.New(rand.NewPCG(seed, 7))
		clock := &testClock{t: time.Unix(1700000000, 0)}
		a := newNode(t, fmt.Sprintf("r%d", seed), clock, Config{})
		name := func() string {
			var segs []string
			for range 1 + rng.IntN(4) {
				seg := ""
				for range 1 + rng.IntN(2) {
					seg += strings.TrimSuffix(parts[rng.IntN(len(parts))], "/")
				}
				segs = append(segs, strings.TrimSpace(seg)+"x")
			}
			return strings.Join(segs, "/")
		}
		files := 150
		if seed == 0 {
			files = 3 * scanPage // several pages of the index
		}
		for range 4 {
			for range files {
				// A name already taken by a directory, or under a file,
				// is refused: another one is as good.
				a.clock.tick()
				a.fs.WriteFile(name(), []byte("x"), a.clock.now())
			}
			checkScanned(t, a, fmt.Sprintf("seed %d, after writing", seed))
			present := treeNames(a)
			for range len(present) / 4 {
				victim := present[rng.IntN(len(present))]
				a.fs.UserDo(func() error { return a.fs.RemoveAll(victim) })
			}
			checkScanned(t, a, fmt.Sprintf("seed %d, after removing", seed))
			files = 40
		}
	}
}

// heapFS measures the memory held each time a directory is listed. The scan
// waits meanwhile and nothing else runs: neither the garbage it has made nor
// the load of the machine counts.
type heapFS struct {
	fsys.FS
	top uint64
}

func heap() uint64 {
	var m runtime.MemStats
	runtime.GC()
	runtime.GC() // the buffers that earlier tests gave back (sync.Pool) outlive the first
	runtime.ReadMemStats(&m)
	return m.HeapAlloc
}

func (f *heapFS) ReadDir(name string) ([]fs.FileInfo, error) {
	f.top = max(f.top, heap())
	return f.FS.ReadDir(name)
}

// heldDuringScan is the memory, in bytes, that a scan holds with an index of
// that many entries.
func heldDuringScan(t *testing.T, entries int) int64 {
	t.Helper()
	const dirs = 40
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a := newNode(t, "a", clock, Config{})
	for d := range dirs {
		dir := fmt.Sprintf("dir%03d", d)
		a.fs.UserDo(func() error { return a.fs.MkdirAll(dir, 0o755) })
	}
	a.scan()
	// Entries already deleted: the scan reads all of them, between the
	// directories it walks, and has nothing to record, so that only the
	// reading is measured.
	for first := 0; first < entries; first += scanBatch {
		if err := a.db.Update(func(tx *index.Tx) error {
			for i := first; i < first+scanBatch; i++ {
				if err := tx.PutLocal(&pb.FileInfo{
					Name: fmt.Sprintf("dir%03d/a file with a name of some length %06d.txt", i%dirs, i),
					Type: pb.FileType_FILE, Deleted: true, ModifiedNs: 1,
					Version: &pb.Vector{Counters: []*pb.Counter{{Id: 1, Value: uint64(i + 1)}}},
					Blocks:  []*pb.BlockInfo{{Size: 1, Hash: make([]byte, 32)}},
				}); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	measured := &heapFS{FS: a.fs}
	a.useFS(measured)
	base := heap()
	if st := a.scan(); st.Changed != 0 || st.Deleted != 0 {
		t.Fatalf("scan: %+v", st)
	}
	if measured.top == 0 {
		t.Fatal("the scan listed no directory")
	}
	return int64(measured.top) - int64(base)
}

// TestScanMemoryDoesNotFollowTheIndex (D65): a scan holds a page of the
// index, not the index. Seen on 2026-12-17: 458 MB kept for the time of each
// scan of a folder of 725,000 entries, 660 bytes an entry.
func TestScanMemoryDoesNotFollowTheIndex(t *testing.T) {
	const few, many = 2 * scanPage, 12 * scanPage
	small, large := heldDuringScan(t, few), heldDuringScan(t, many)
	t.Logf("%d KiB held with %d entries, %d KiB with %d", small>>10, few, large>>10, many)
	if perEntry := (large - small) / (many - few); perEntry > 100 {
		t.Fatalf("%d KiB held with %d entries, %d KiB with %d: %d bytes for each of them",
			small>>10, few, large>>10, many, perEntry)
	}
}
