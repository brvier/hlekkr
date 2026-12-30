package engine

import (
	"os"
	"testing"
	"time"

	"hlekkr/core/index"
)

// counter names the counter of n's current index in version vectors.
func (n *tnode) counter() uint64 { return index.CounterID(n.id, n.db.IndexID()) }

// rejoin removes the folder from n and adds it again: the same device, a new
// index, and the given files, dated date.
func (n *tnode) rejoin(files map[string]string, date time.Time, others ...*tnode) {
	n.t.Helper()
	n.db.Close()
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := os.Remove(n.dbPath + suffix); err != nil && !os.IsNotExist(err) {
			n.t.Fatal(err)
		}
	}
	for name := range liveTree(n) {
		if err := n.fs.RemoveAll(name); err != nil {
			n.t.Fatal(err)
		}
	}
	for name, content := range files {
		if err := n.fs.WriteFile(name, []byte(content), date); err != nil {
			n.t.Fatal(err)
		}
	}
	n.open()
	if err := n.f.Init(); err != nil {
		n.t.Fatal(err)
	}
	for _, o := range others {
		if err := o.f.ResetRemote(n.id); err != nil {
			n.t.Fatal(err)
		}
	}
}

// TestOldFilesWithANewIndex: a device leaves the folder and comes back with
// an old backup of its files. What the group did since then is newer, also
// when that very device had done it.
func TestOldFilesWithANewIndex(t *testing.T) {
	for _, last := range []string{"a", "b"} {
		t.Run("last changed by "+last, func(t *testing.T) {
			clock := &testClock{t: time.Unix(1700000000, 0)}
			a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
			files := map[string]string{"report.txt": "january", "deleted.txt": "no longer wanted", "same.txt": "same"}
			for name, content := range files {
				b.write(name, content)
			}
			backup := clock.now()
			syncAll(t, a, b)
			clock.t = clock.t.Add(30 * 24 * time.Hour)
			w := map[string]*tnode{"a": a, "b": b}[last]
			w.write("report.txt", "february")
			if err := w.fs.Remove("deleted.txt"); err != nil {
				t.Fatal(err)
			}
			syncAll(t, a, b)

			clock.t = clock.t.Add(24 * time.Hour)
			b.rejoin(files, backup, a)
			syncAll(t, a, b)
			assertSame(t, a, b)
			noConflictCopy(t, a, b)
			if got := a.read("report.txt"); got != "february" {
				t.Fatalf("the old copy replaced the new version: %q", got)
			}
			if a.exists("deleted.txt") {
				t.Fatal("a file deleted since the backup came back")
			}
		})
	}
}

// TestNewWorkWithANewIndex: what was written outside of the folder meanwhile
// is not taken for an older version, even by a device whose clock is late.
func TestNewWorkWithANewIndex(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
	b.write("report.txt", "one")
	syncAll(t, a, b)
	b.clock = &testClock{t: clock.t.Add(-2 * time.Hour)}
	b.rejoin(map[string]string{"report.txt": "two, longer"}, clock.t.Add(time.Hour), a)
	syncAll(t, a, b)
	assertSame(t, a, b)
	if got := b.read("report.txt"); got != "two, longer" {
		t.Fatalf("report.txt = %q", got)
	}
	if got := conflictCopies(b); len(got) != 1 || b.read(got[0]) != "one" {
		t.Fatalf("conflict copies: %v", got)
	}
}

// TestCounterFollowsTheIndex: the counters of two indexes of one device never
// count for each other, and an entry goes on from the counters it has.
func TestCounterFollowsTheIndex(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
	b.write("f", "1")
	syncAll(t, a, b)
	before, _ := a.db.Local("f")
	b.rejoin(map[string]string{"f": "1"}, clock.now(), a)
	syncAll(t, a, b)
	clock.tick()
	b.write("f", "2")
	syncAll(t, a, b)
	after, _ := a.db.Local("f")
	if index.Compare(after.Version, before.Version) != index.Greater || len(after.Version.Counters) != 2 {
		t.Fatalf("version %v after %v", after.Version, before.Version)
	}
	if after.ModifiedBy != b.id.ShortID() {
		t.Fatalf("modified by %x, not by b", after.ModifiedBy)
	}
}
