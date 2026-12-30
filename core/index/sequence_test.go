package index

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
)

var me = identity.DeviceID{1}

// What a transaction wrote is on the disk when it ends, macOS included, where
// a plain fsync does not say so.
func TestWritesReachTheDisk(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "f.db"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	for pragma, want := range map[string]int{"synchronous": 2, "fullfsync": 1, "checkpoint_fullfsync": 1} {
		var got int
		if err := d.db.QueryRow("PRAGMA " + pragma).Scan(&got); err != nil || got != want {
			t.Errorf("%s is %d, want %d (%v)", pragma, got, want, err)
		}
	}
}

// timeline is a database whose file can be copied and put back, on a clock
// set by the test.
type timeline struct {
	t    *testing.T
	path string
	now  time.Time
	d    *DB
}

func newTimeline(t *testing.T) *timeline {
	l := &timeline{t: t, path: filepath.Join(t.TempDir(), "f.db"), now: time.Unix(1_800_000_000, 0)}
	t.Cleanup(func() { l.d.Close() })
	l.open()
	return l
}

func (l *timeline) open() {
	l.t.Helper()
	l.now = l.now.Add(time.Minute)
	var err error
	if l.d, err = Open(l.path, Options{Synchronous: "OFF", Now: func() time.Time { return l.now }}); err != nil {
		l.t.Fatal(err)
	}
}

// saved closes the database, returns its file and opens it again.
func (l *timeline) saved() []byte {
	l.t.Helper()
	l.d.Close()
	b, err := os.ReadFile(l.path)
	if err != nil {
		l.t.Fatal(err)
	}
	l.open()
	return b
}

func (l *timeline) putBack(b []byte) {
	l.t.Helper()
	l.d.Close()
	if err := os.WriteFile(l.path, b, 0o600); err != nil {
		l.t.Fatal(err)
	}
	l.open()
}

// put writes entries as changes of this device, and returns their numbers.
func (l *timeline) put(names ...string) (given []uint64) {
	l.t.Helper()
	l.now = l.now.Add(time.Second)
	if err := l.d.Update(func(tx *Tx) error {
		for _, name := range names {
			prev, err := tx.Local(name)
			if err != nil {
				return err
			}
			fi := &pb.FileInfo{Name: name, Version: Update(prev.GetVersion(), CounterID(me, l.d.IndexID()), l.now.Unix())}
			if err := tx.PutLocal(fi); err != nil {
				return err
			}
			given = append(given, fi.Sequence)
		}
		return nil
	}); err != nil {
		l.t.Fatal(err)
	}
	return given
}

// lost asks the database as if nothing had shown yet that it went back.
func (l *timeline) lost(received uint64) bool {
	l.t.Helper()
	before := *l.d.numbers.Load()
	before.since = 0
	l.d.numbers.Store(&before)
	lost, err := l.d.Lost(received)
	if err != nil {
		l.t.Fatal(err)
	}
	return lost
}

// A database put back to an earlier state gives none of the numbers it gave
// since, and knows by any of them that it went back, before and after it
// gave others. None of those it remembers says so.
func TestNumbersAreNeverGivenTwice(t *testing.T) {
	l := newTimeline(t)
	known := []uint64{0}
	known = append(known, l.put("a", "b")...)
	l.d.Close()
	l.open()
	known = append(known, l.put("c")...)
	known = append(known, l.put("a", "d")...)
	backup := l.saved()
	forgotten := l.put("a", "e", "f")
	l.d.Close()
	l.open()
	forgotten = append(forgotten, l.put("g")...)
	for _, n := range slices.Concat(known, forgotten) {
		if l.lost(n) {
			t.Fatalf("number %d taken for a lost one while nothing is", n)
		}
	}

	l.putBack(backup)
	check := func(when string) {
		t.Helper()
		for _, n := range forgotten {
			if !l.lost(n) {
				t.Errorf("%s: number %d, given then forgotten, goes unnoticed", when, n)
			}
		}
		for _, n := range known {
			if l.lost(n) {
				t.Errorf("%s: number %d taken for a lost one", when, n)
			}
		}
	}
	check("put back")
	// More entries than were forgotten: the numbers would have caught up.
	again := l.put("a", "b", "c", "d", "e", "f", "g", "h")
	for _, n := range again {
		if slices.Contains(forgotten, n) {
			t.Errorf("number %d given twice", n)
		}
	}
	known = append(known, again...)
	check("after other changes")
	l.d.Close()
	l.open()
	known = append(known, l.put("a")...)
	check("one run later")
}

// A database of version 0.14.4 numbers its entries from 1, and does so again
// if that version comes back.
func TestNumbersOfAnEarlierVersion(t *testing.T) {
	l := newTimeline(t)
	// As before: the clock is not looked at.
	before := func(names ...string) []uint64 {
		n := *l.d.numbers.Load()
		n.first = 1
		l.d.numbers.Store(&n)
		return l.put(names...)
	}
	known := before("a", "b", "c")
	if !slices.Equal(known, []uint64{1, 2, 3}) {
		t.Fatalf("numbers %v", known)
	}
	if _, err := l.d.db.Exec(`DROP TABLE left_out`); err != nil {
		t.Fatal(err)
	}
	l.d.Close()
	l.open()
	known = append(known, l.put("a", "d")...)
	l.d.Close()
	l.open()
	known = append(known, before("e", "f")...)
	l.d.Close()
	l.open()
	known = append(known, l.put("g")...)
	for _, n := range known {
		if l.lost(n) {
			t.Errorf("number %d taken for a lost one", n)
		}
	}
	if !l.lost(4) || !l.lost(known[6]+1) {
		t.Error("a number that was never given goes unnoticed")
	}
}

func (l *timeline) version(name string) *pb.Vector {
	l.t.Helper()
	fi, err := l.d.Local(name)
	if err != nil || fi == nil {
		l.t.Fatalf("%s: %v, %v", name, fi, err)
	}
	return fi.Version
}

// Renew gives the index a new identity, and the versions given since the
// database went back a count of their own: they no longer include those that
// were forgotten.
func TestRenew(t *testing.T) {
	for _, when := range []string{"in the same run", "one run later", "with a late clock", "with later numbers meanwhile"} {
		t.Run(when, func(t *testing.T) {
			l := newTimeline(t)
			l.put("a", "b", "c")
			late := when != "in the same run" && when != "one run later"
			if when == "with later numbers meanwhile" {
				l.now = l.now.Add(-time.Hour) // the numbers of the runs follow each other
			}
			backup := l.saved()
			id := l.d.IndexID()
			received := l.put("a", "b", "d")[2]
			forgotten := l.version("a")

			if late {
				l.now = l.now.Add(-time.Hour)
			}
			l.putBack(backup)
			kept := l.version("b")
			if late {
				l.put("a")
			} else {
				l.now = l.now.Add(time.Hour)
				l.put("a")
				if Compare(l.version("a"), forgotten) != Greater {
					t.Fatal("the change made since does not replace the forgotten one: nothing to test")
				}
			}
			if when == "one run later" {
				l.d.Close()
				l.open()
				l.put("c")
			}
			if l.lost(l.d.Sequence()) {
				t.Fatal("a number it gave taken for a lost one")
			}
			if ok, err := l.d.Renew(me); ok || err != nil {
				t.Fatalf("renewed without a reason: %v, %v", ok, err)
			}
			if !l.lost(received) {
				t.Fatal("a forgotten number goes unnoticed")
			}
			if when == "with later numbers meanwhile" {
				l.put("a", "e", "f", "g")
				if l.d.Sequence() <= received {
					t.Fatalf("up to %d, short of %d", l.d.Sequence(), received)
				}
			}
			if err := l.d.Update(func(tx *Tx) error { return tx.SetNeed("a", nil) }); err != nil {
				t.Fatal(err)
			}
			seq := l.d.Sequence()
			if ok, err := l.d.Renew(me); !ok || err != nil {
				t.Fatalf("not renewed: %v, %v", ok, err)
			}
			check := func() {
				t.Helper()
				if bytes.Equal(l.d.IndexID(), id) || l.d.Sequence() != seq {
					t.Errorf("index %x, up to %d", l.d.IndexID(), l.d.Sequence())
				}
				if o := Compare(l.version("a"), forgotten); o != Concurrent {
					t.Errorf("the change made since is %v to the forgotten one", o)
				}
				if Compare(l.version("b"), kept) != Equal {
					t.Error("the version of an entry unchanged since moved")
				}
				if l.lost(seq) || l.lost(0) {
					t.Error("a number of the new index taken for a lost one")
				}
			}
			check()
			if dirty, _ := l.d.DirtyNames(100); !slices.Contains(dirty, "a") {
				t.Errorf("what is needed is not looked at again: %v", dirty)
			}
			if l.lost(received) {
				t.Error("the new index counts as gone back")
			}
			if ok, err := l.d.Renew(me); ok || err != nil {
				t.Errorf("renewed twice: %v, %v", ok, err)
			}
			l.d.Close()
			l.now = l.now.Add(3 * time.Hour)
			l.open()
			check()
			// Later changes go on from there.
			before := l.version("a")
			l.put("a", "b")
			if Compare(l.version("a"), before) != Greater || Compare(l.version("a"), forgotten) != Concurrent {
				t.Errorf("a changed again: %v after %v", l.version("a"), before)
			}
			if Compare(l.version("b"), kept) != Greater {
				t.Errorf("b changed: %v after %v", l.version("b"), kept)
			}
		})
	}
}
