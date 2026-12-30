package engine

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"hlekkr/core/fsys"
	"hlekkr/core/identity"
	"hlekkr/core/index"
)

// TestReplacedBySameSizeSameDate: a file takes the place of another of the
// same size and the same date (a rename, a copy that keeps dates). Nothing a
// scan compares has changed, but the file has: its content is read again,
// and the change is sent.
func TestReplacedBySameSizeSameDate(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a := newNode(t, "a", clock, Config{})
	b := newNode(t, "b", clock, Config{})
	at := clock.now()
	for name, content := range map[string]string{"kept.txt": "AAAA", "moved.txt": "BBBB"} {
		if err := a.fs.WriteFile(name, []byte(content), at); err != nil {
			t.Fatal(err)
		}
	}
	syncAll(t, a, b)

	a.fs.UserDo(func() error { return a.fs.Rename("moved.txt", "kept.txt") })
	if st := a.scan(); st.Changed != 1 || st.Deleted != 1 {
		t.Fatalf("scan after the rename: %+v, want one change and one deletion", st)
	}
	syncAll(t, a, b)
	if b.read("kept.txt") != "BBBB" || b.exists("moved.txt") {
		t.Fatalf("b: %v", liveTree(b))
	}
}

// TestChangeTimeAloneChangesNothing: a file whose change time moved holds
// what it held (attributes, a date set back to what it was). It is read
// once, its entry stays, and the new change time is recorded.
func TestChangeTimeAloneChangesNothing(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a := newNode(t, "a", clock, Config{})
	a.write("f.txt", "content")
	a.scan()
	before, seen, err := a.db.LocalCtime("f.txt")
	if err != nil || before == nil || seen == 0 {
		t.Fatalf("entry %v, change time %d, %v", before, seen, err)
	}
	st, _ := a.fs.Lstat("f.txt")
	a.fs.UserDo(func() error { return a.fs.Chtimes("f.txt", st.ModTime()) })
	if st, _ := a.fs.Lstat("f.txt"); fsys.ChangeTime(st) == seen {
		t.Fatal("the change time did not move")
	}

	if st := a.scan(); st.Changed != 0 || st.Deleted != 0 {
		t.Fatalf("scan: %+v", st)
	}
	after, recorded, err := a.db.LocalCtime("f.txt")
	st, _ = a.fs.Lstat("f.txt")
	if err != nil || after.Sequence != before.Sequence || !index.VectorEqual(after.Version, before.Version) ||
		recorded != fsys.ChangeTime(st) {
		t.Fatalf("entry %v (was %v), change time %d, on disk %d, %v", after, before, recorded, fsys.ChangeTime(st), err)
	}
}

// TestPullKeepsUnseenReplacement: on b, a file took the place of another of
// the same size and the same date, and b has not scanned since. A newer
// version comes from a: b does not put it over a file it has never read.
// The scan that follows makes it b's change, and both are kept.
func TestPullKeepsUnseenReplacement(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a := newNode(t, "a", clock, Config{})
	b := newNode(t, "b", clock, Config{})
	at := clock.now()
	if err := a.fs.WriteFile("f.txt", []byte("AAAA"), at); err != nil {
		t.Fatal(err)
	}
	syncAll(t, a, b)

	if err := b.fs.WriteFile("other.txt", []byte("CCCC"), at); err != nil {
		t.Fatal(err)
	}
	b.fs.UserDo(func() error { return b.fs.Rename("other.txt", "f.txt") })
	a.write("f.txt", "DDDDDD")
	a.scan()
	send(t, a, b)
	if st := b.pull(newSource(a)); st.Applied != 0 || st.Deferred != 1 || b.read("f.txt") != "CCCC" {
		t.Fatalf("pull over a file never read: %+v, f.txt %q", st, b.read("f.txt"))
	}

	syncAll(t, a, b)
	assertSame(t, a, b)
	var contents []string
	for name, content := range liveTree(b) {
		if origin, isCopy := ConflictOrigin(name); name == "f.txt" || isCopy && origin == "f.txt" {
			contents = append(contents, content)
		}
	}
	slices.Sort(contents)
	if !slices.Equal(contents, []string{"CCCC", "DDDDDD"}) || b.read("f.txt") != "DDDDDD" {
		t.Fatalf("b: %v", liveTree(b))
	}
}

// TestPulledFileChangeTimeOnDisk: on a real filesystem, the change time
// recorded for a file a pull has just written is the one the file keeps:
// the scan that follows has nothing to read again.
func TestPulledFileChangeTimeOnDisk(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a := newNode(t, "a", clock, Config{})
	a.write("f.txt", "content")
	a.write("dir/large.bin", strings.Repeat("x", 2*index.BlockSize+5))
	a.scan()

	disk, err := fsys.NewBasicFS(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	db, err := index.Open(filepath.Join(t.TempDir(), "b.db"), index.Options{Synchronous: "OFF"})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	b := New(Config{ID: "f", MaxBlockParallelism: 1}, disk, db, identity.ComputeID([]byte("b"), nil), clock.now, nil)
	if err := b.Init(); err != nil {
		t.Fatal(err)
	}
	files, err := a.db.LocalSince(0, 1<<30)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.ApplyRemote(a.id, index.NewBatch(a.db.IndexID(), nil, files)); err != nil {
		t.Fatal(err)
	}
	if st, err := b.Pull(context.Background(), newSource(a)); err != nil || st.Applied != 3 {
		t.Fatalf("pull: %+v, %v", st, err)
	}
	recorded := map[string]int64{}
	for _, name := range []string{"f.txt", "dir/large.bin"} {
		st, err := disk.Lstat(name)
		if err != nil {
			t.Fatal(err)
		}
		if fsys.ChangeTime(st) == 0 {
			t.Skip("no change time on this filesystem")
		}
		_, ctime, err := db.LocalCtime(name)
		if err != nil || ctime != fsys.ChangeTime(st) {
			t.Fatalf("%s: recorded %d, on disk %d, %v", name, ctime, fsys.ChangeTime(st), err)
		}
		recorded[name] = ctime
	}
	if st, err := b.Scan(context.Background()); err != nil || st.Changed != 0 || st.Deleted != 0 {
		t.Fatalf("scan: %+v, %v", st, err)
	}
	for name, was := range recorded {
		if _, ctime, _ := db.LocalCtime(name); ctime != was {
			t.Fatalf("%s: change time %d after the scan, was %d", name, ctime, was)
		}
	}
}
