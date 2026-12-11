package index

import (
	"path/filepath"
	"testing"

	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
)

func openTest(t *testing.T) (*DB, string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "f.db")
	d, err := Open(p, Options{Synchronous: "OFF"})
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

type testErr string

func (e testErr) Error() string { return string(e) }

const errTest = testErr("abort")

func TestRemoteIndexReset(t *testing.T) {
	d, _ := openTest(t)
	var dev identity.DeviceID
	dev[0] = 1
	put := func(indexID string, files ...*pb.FileInfo) {
		t.Helper()
		if err := d.Update(func(tx *Tx) error { return tx.PutRemote(dev, []byte(indexID), files) }); err != nil {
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

func TestNeededFrom(t *testing.T) {
	d, _ := openTest(t)
	var a, b, c identity.DeviceID
	a[0], b[0], c[0] = 1, 2, 3
	err := d.Update(func(tx *Tx) error {
		if err := tx.PutLocal(&pb.FileInfo{Name: "x", Size: 1}); err != nil {
			return err
		}
		for _, dev := range []identity.DeviceID{a, b} {
			if err := tx.PutRemote(dev, []byte("idx"), []*pb.FileInfo{{Name: "x", Size: 2}, {Name: "y", Size: 3}, {Name: "z", Size: 4}}); err != nil {
				return err
			}
		}
		if err := tx.SetNeed("x", &Need{Bytes: 2}); err != nil {
			return err
		}
		return tx.SetNeed("y", &Need{Bytes: 3})
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := d.NeededFrom([]identity.DeviceID{b, c})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Name != "x" || got[1].Name != "y" {
		t.Fatalf("names: %+v", got)
	}
	if got[0].Local == nil || got[0].Local.Size != 1 || got[1].Local != nil {
		t.Fatalf("local entries: %+v %+v", got[0].Local, got[1].Local)
	}
	for _, e := range got {
		if len(e.Remotes) != 1 || e.Remotes[0].Device != b {
			t.Fatalf("%s: remotes %+v", e.Name, e.Remotes)
		}
	}
	if got, _ := d.NeededFrom(nil); got != nil {
		t.Fatal("no device, entries returned")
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
	if _, err := d.db.Exec(`ALTER TABLE local DROP COLUMN ctime`); err != nil {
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
