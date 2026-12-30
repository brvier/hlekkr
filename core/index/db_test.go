package index

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
)

// fromOne: at this clock, sequence numbers follow each other from 1.
func fromOne() time.Time { return time.Unix(0, 0) }

func openTest(t *testing.T) (*DB, string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "f.db")
	d, err := Open(p, Options{Synchronous: "OFF", Now: fromOne})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d, p
}

func TestLocalSequenceAndReopen(t *testing.T) {
	d, p := openTest(t)
	id := d.IndexID()
	err := d.Update(func(tx *Tx) error {
		for _, n := range []string{"a", "b", "c"} {
			fi := &pb.FileInfo{Name: n, Size: 1, Blocks: []*pb.BlockInfo{{Hash: []byte("h-" + n), Size: 1}}}
			if err := tx.PutLocal(fi); err != nil {
				return err
			}
		}
		return tx.PutLocal(&pb.FileInfo{Name: "a", Size: 2})
	})
	if err != nil {
		t.Fatal(err)
	}
	if d.Sequence() != 4 {
		t.Fatalf("sequence = %d, want 4", d.Sequence())
	}
	since, err := d.LocalSince(2, 10)
	if err != nil || len(since) != 2 || since[0].Name != "c" || since[1].Name != "a" {
		t.Fatalf("LocalSince(2) = %v, %v", since, err)
	}
	locs, _ := d.BlockLocations([]byte("h-b"))
	if len(locs) != 1 || locs[0].Name != "b" {
		t.Fatalf("block locations = %v", locs)
	}
	if locs, _ := d.BlockLocations([]byte("h-a")); len(locs) != 0 {
		t.Fatalf("stale block location kept: %v", locs)
	}
	// A failed transaction must not advance the sequence.
	d.Update(func(tx *Tx) error {
		tx.PutLocal(&pb.FileInfo{Name: "z"})
		return errTest
	})
	if d.Sequence() != 4 {
		t.Fatalf("rolled back transaction advanced the sequence to %d", d.Sequence())
	}
	d.Close()
	d2, err := Open(p, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer d2.Close()
	if d2.Sequence() != 4 || string(d2.IndexID()) != string(id) {
		t.Fatal("state lost across reopen")
	}
	if fi, _ := d2.Local("z"); fi != nil {
		t.Fatal("rolled back entry persisted")
	}
}

// TestStartingWith: the files that begin with a block, however many blocks are
// asked for, and not those that hold it further on or that are about to change.
func TestStartingWith(t *testing.T) {
	d, _ := openTest(t)
	block := func(hash string) *pb.BlockInfo { return &pb.BlockInfo{Hash: []byte(hash), Size: 1} }
	var hashes, want []string
	err := d.Update(func(tx *Tx) error {
		for i := range 1200 {
			name, hash := fmt.Sprintf("file %04d", i), fmt.Sprint("hash ", i)
			hashes, want = append(hashes, hash), append(want, name)
			if err := tx.PutLocal(&pb.FileInfo{Name: name, Size: 1, Blocks: []*pb.BlockInfo{block(hash)}}); err != nil {
				return err
			}
		}
		return errors.Join(
			tx.PutLocal(&pb.FileInfo{Name: "copy", Size: 2, Blocks: []*pb.BlockInfo{block("hash 700"), block("end")}}),
			tx.PutLocal(&pb.FileInfo{Name: "further on", Size: 2, Blocks: []*pb.BlockInfo{block("start"), block("hash 700")}}),
			tx.PutLocal(&pb.FileInfo{Name: "gone", Deleted: true}),
			tx.PutLocal(&pb.FileInfo{Name: "to change", Size: 1, Blocks: []*pb.BlockInfo{block("hash 700")}}),
			tx.SetNeed("to change", &Need{Name: "to change"}))
	})
	if err != nil {
		t.Fatal(err)
	}
	want = append([]string{"copy"}, want...)
	if names, err := d.StartingWith(append(hashes, "hash 700", "nowhere")); err != nil || !slices.Equal(names, want) {
		t.Fatalf("%d names, want %d, %v", len(names), len(want), err)
	}
	if names, err := d.StartingWith(nil); err != nil || len(names) != 0 {
		t.Fatalf("%v, %v", names, err)
	}
}

type testErr string

func (e testErr) Error() string { return string(e) }

const errTest = testErr("abort")

func TestRemoteIndexReset(t *testing.T) {
	d, _ := openTest(t)
	var dev identity.DeviceID
	dev[0] = 1
	put := func(indexID string, files ...*pb.FileInfo) {
		t.Helper()
		if err := d.Update(func(tx *Tx) error {
			_, err := tx.PutRemote(dev, NewBatch([]byte(indexID), nil, files))
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	put("one", &pb.FileInfo{Name: "x", Sequence: 5}, &pb.FileInfo{Name: "y", Sequence: 7})
	if id, seq, _ := d.RemoteState(dev); string(id) != "one" || seq != 7 {
		t.Fatalf("remote state = %s %d", id, seq)
	}
	put("one", &pb.FileInfo{Name: "x", Sequence: 9})
	if _, seq, _ := d.RemoteState(dev); seq != 9 {
		t.Fatalf("max sequence = %d, want 9", seq)
	}
	put("two", &pb.FileInfo{Name: "z", Sequence: 1})
	if n, _ := d.RemoteCount(dev); n != 1 {
		t.Fatalf("index reset kept %d entries, want 1", n)
	}
	dirty, _ := d.DirtyNames(10)
	if len(dirty) != 3 {
		t.Fatalf("dirty = %v, want x, y, z", dirty)
	}
}

func TestNeedTotals(t *testing.T) {
	d, _ := openTest(t)
	if f, del, b, err := d.NeedTotals(); err != nil || f != 0 || del != 0 || b != 0 {
		t.Fatalf("empty: %d %d %d %v", f, del, b, err)
	}
	err := d.Update(func(tx *Tx) error {
		for _, n := range []struct {
			name string
			need Need
		}{{"a", Need{Bytes: 10}}, {"b", Need{Bytes: 32}}, {"c", Need{Deletion: true}}, {"d", Need{Deletion: true}}, {"e", Need{Deletion: true}}} {
			if err := tx.SetNeed(n.name, &n.need); err != nil {
				return err
			}
		}
		return tx.SetNeed("b", nil)
	})
	if err != nil {
		t.Fatal(err)
	}
	f, del, b, err := d.NeedTotals()
	if err != nil || f != 1 || del != 3 || b != 10 {
		t.Fatalf("totals: %d %d %d %v", f, del, b, err)
	}
	needs, _ := d.Needs()
	if len(needs) != f+del {
		t.Fatalf("Needs lists %d items, totals %d", len(needs), f+del)
	}
}

// TestNeedSources: a need tells the devices that it can come from.
func TestNeedSources(t *testing.T) {
	d, _ := openTest(t)
	a, b, c := identity.DeviceID{1}, identity.DeviceID{2}, identity.DeviceID{3}
	want := map[string]Sources{"nobody": SourcesOf(), "one": SourcesOf(a), "same": SourcesOf(a), "two": SourcesOf(b, a)}
	err := d.Update(func(tx *Tx) error {
		for name, s := range want {
			if err := tx.SetNeed(name, &Need{Bytes: 1, Sources: s}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	needs, err := d.Needs()
	if err != nil || len(needs) != len(want) {
		t.Fatalf("%v, %v", needs, err)
	}
	for _, n := range needs {
		if n.Sources != want[n.Name] || n.Sources.Has(a) != (n.Name != "nobody") || n.Sources.Has(b) != (n.Name == "two") || n.Sources.Has(c) {
			t.Errorf("%s: from %x", n.Name, n.Sources)
		}
	}
}

// TestNeedsFrom: what a device is a source of is counted, by size, and again
// from nothing in a database made by an earlier version, which did not say.
func TestNeedsFrom(t *testing.T) {
	d, path := openTest(t)
	a, b, c := identity.DeviceID{1}, identity.DeviceID{2}, identity.DeviceID{3}
	set := func(name string, need *Need) {
		t.Helper()
		if err := d.Update(func(tx *Tx) error { return tx.SetNeed(name, need) }); err != nil {
			t.Fatal(err)
		}
	}
	check := func(dev identity.DeviceID, limit int64, within, beyond int) {
		t.Helper()
		if w, o, err := d.NeedsFrom(dev, limit); err != nil || w != within || o != beyond {
			t.Errorf("from %x up to %d bytes: %d, larger %d, %v; want %d and %d", dev[0], limit, w, o, err, within, beyond)
		}
	}
	set("x", &Need{Bytes: 10, Sources: SourcesOf(a, b)})
	set("y", &Need{Bytes: 20, Sources: SourcesOf(b)})
	set("z", &Need{Deletion: true, Sources: SourcesOf(b)})
	check(a, 0, 1, 0)
	check(b, 0, 3, 0)
	check(b, 10, 2, 1)
	check(c, 0, 0, 0)
	set("x", &Need{Bytes: 30, Sources: SourcesOf(b)})
	set("z", nil)
	check(a, 0, 0, 0)
	check(b, 25, 1, 1)

	if _, err := d.db.Exec(`ALTER TABLE need DROP COLUMN sources`); err != nil {
		t.Fatal(err)
	}
	d.Close()
	d, err := Open(path, Options{Synchronous: "OFF"})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	check(b, 0, 0, 0)
	if names, err := d.DirtyNames(10); err != nil || !slices.Equal(names, []string{"x", "y"}) {
		t.Fatalf("to look at again: %v, %v", names, err)
	}
}

// TestLocalCtime: the change time of an entry's file is kept beside it,
// read with it, and set alone without a new sequence number.
func TestLocalCtime(t *testing.T) {
	d, _ := openTest(t)
	put := func(name string, ctime int64) {
		t.Helper()
		err := d.Update(func(tx *Tx) error { return tx.PutLocalCtime(&pb.FileInfo{Name: name, Size: 1}, ctime) })
		if err != nil {
			t.Fatal(err)
		}
	}
	put("a", 42)
	put("b", 0)
	if fi, ctime, err := d.LocalCtime("a"); err != nil || fi == nil || fi.Sequence != 1 || ctime != 42 {
		t.Fatalf("a: %v, %d, %v", fi, ctime, err)
	}
	if fi, ctime, err := d.LocalCtime("missing"); err != nil || fi != nil || ctime != 0 {
		t.Fatalf("missing: %v, %d, %v", fi, ctime, err)
	}
	if err := d.Update(func(tx *Tx) error { return tx.SetCtime("b", 7) }); err != nil {
		t.Fatal(err)
	}
	if d.Sequence() != 2 {
		t.Fatalf("sequence %d after a change time alone, want 2", d.Sequence())
	}
	got := map[string]int64{}
	if err := d.LocalAllCtime(func(fi *pb.FileInfo, ctime int64) error {
		got[fi.Name] = ctime
		return nil
	}); err != nil || len(got) != 2 || got["a"] != 42 || got["b"] != 7 {
		t.Fatalf("all: %v, %v", got, err)
	}
	// An entry written without one forgets the one it had.
	if err := d.Update(func(tx *Tx) error { return tx.PutLocal(&pb.FileInfo{Name: "a", Size: 2}) }); err != nil {
		t.Fatal(err)
	}
	if _, ctime, _ := d.LocalCtime("a"); ctime != 0 {
		t.Fatalf("a after PutLocal: change time %d", ctime)
	}
}

// TestOpenAddsColumns: a database made before the change time was kept
// opens, keeps its entries and gains the column.
func TestOpenAddsColumns(t *testing.T) {
	d, p := openTest(t)
	if err := d.Update(func(tx *Tx) error { return tx.PutLocal(&pb.FileInfo{Name: "a", Size: 1}) }); err != nil {
		t.Fatal(err)
	}
	if _, err := d.db.Exec(`DROP INDEX local_deletions; ALTER TABLE local DROP COLUMN ctime`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := d.LocalCtime("a"); err == nil {
		t.Fatal("the column is still there")
	}
	d.Close()

	d, err := Open(p, Options{Synchronous: "OFF"})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if fi, ctime, err := d.LocalCtime("a"); err != nil || fi == nil || fi.Size != 1 || ctime != 0 {
		t.Fatalf("a: %v, %d, %v", fi, ctime, err)
	}
	if d.Sequence() != 1 {
		t.Fatalf("sequence %d, want 1", d.Sequence())
	}
}
