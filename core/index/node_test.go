package index

import (
	"bytes"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
)

func ver(counters ...uint64) *pb.Vector {
	v := &pb.Vector{}
	for i, n := range counters {
		if n > 0 {
			v.Counters = append(v.Counters, &pb.Counter{Id: uint64(i + 1), Value: n})
		}
	}
	return v
}

func keyID(fill byte) []byte { return bytes.Repeat([]byte{fill}, keyIDSize) }

func (d *DB) put(t *testing.T, dev identity.DeviceID, indexID string, prev *uint64, held []NodeEntry, files ...*pb.FileInfo) bool {
	t.Helper()
	var missed bool
	err := d.Update(func(tx *Tx) (err error) {
		if missed, err = tx.PutRemote(dev, NewBatch([]byte(indexID), prev, files)); err != nil {
			return err
		}
		return tx.PutNodeEntries(dev, held)
	})
	if err != nil {
		t.Fatal(err)
	}
	return missed
}

func (d *DB) reached(t *testing.T, dev identity.DeviceID) (seq uint64, noted bool) {
	t.Helper()
	_, seq, noted, err := d.NodeRead(dev)
	if err != nil {
		t.Fatal(err)
	}
	return seq, noted
}

// A batch that follows one that never came is kept without moving the point
// from which the index is asked again.
func TestMissedBatch(t *testing.T) {
	d, _ := openTest(t)
	dev := identity.DeviceID{1}
	file := func(name string, seq uint64) *pb.FileInfo { return &pb.FileInfo{Name: name, Sequence: seq} }
	if d.put(t, dev, "i", proto.Uint64(0), nil, file("a", 1), file("b", 4)) {
		t.Fatal("first batch reported as following a missed one")
	}
	if !d.put(t, dev, "i", proto.Uint64(6), nil, file("d", 9)) {
		t.Fatal("missed batch not noticed")
	}
	if _, seq, _ := d.RemoteState(dev); seq != 4 {
		t.Fatalf("index asked again from %d, want 4", seq)
	}
	if n, _ := d.RemoteCount(dev); n != 3 {
		t.Fatalf("%d entries, want the 3 received", n)
	}
	if d.put(t, dev, "i", proto.Uint64(4), nil, file("c", 6), file("d", 9)) {
		t.Fatal("batch sent again reported as following a missed one")
	}
	if seq, noted := d.reached(t, dev); seq != 9 || !noted {
		t.Fatalf("reached %d, complete %v", seq, noted)
	}
	// What was already received may be sent again.
	if d.put(t, dev, "i", proto.Uint64(0), nil, file("a", 1)) {
		t.Fatal("older batch reported as following a missed one")
	}
	if _, seq, _ := d.RemoteState(dev); seq != 9 {
		t.Fatalf("went back to %d", seq)
	}
	// A sender that does not say what it sent before: nothing is noticed,
	// and nothing is taken for complete any more.
	if d.put(t, dev, "i", nil, nil, file("e", 12)) {
		t.Fatal("batch of an earlier version reported as following a missed one")
	}
	if seq, noted := d.reached(t, dev); seq != 12 || noted {
		t.Fatalf("reached %d, complete %v", seq, noted)
	}
	// Entries left out of a batch count in how far it goes.
	b := Batch{IndexID: []byte("i"), Prev: proto.Uint64(12), Last: 20}
	if err := d.Update(func(tx *Tx) error { _, err := tx.PutRemote(dev, b); return err }); err != nil {
		t.Fatal(err)
	}
	if _, seq, _ := d.RemoteState(dev); seq != 20 {
		t.Fatalf("reached %d, want 20", seq)
	}
	// A new index starts from nothing.
	if !d.put(t, dev, "j", proto.Uint64(20), nil, file("z", 21)) {
		t.Fatal("a new index that does not start at its beginning went unnoticed")
	}
	if _, seq, _ := d.RemoteState(dev); seq != 0 {
		t.Fatalf("new index asked again from %d, want 0", seq)
	}
}

func TestNodeKeys(t *testing.T) {
	d, _ := openTest(t)
	dev, other := identity.DeviceID{1}, identity.DeviceID{2}
	old, cur, foreign := keyID(1), keyID(2), keyID(3)
	id := 0
	e := func(key []byte, gen uint32, state NodeState, name string, v *pb.Vector) NodeEntry {
		id++
		return NodeEntry{FileID: []byte(fmt.Sprint(id)), KeyID: key, Generation: gen, State: state, Name: name, Version: v}
	}
	with := func(content string, e NodeEntry) NodeEntry {
		e.Content = []byte(content)
		return e
	}
	list := func(entries []NodeEntry) (out []string) {
		for _, e := range entries {
			var counters []string
			for _, c := range e.Version.Counters {
				counters = append(counters, fmt.Sprint(c.Value))
			}
			out = append(out, fmt.Sprintf("%s %s %s", e.Name, strings.Join(counters, ","), e.Content))
		}
		return out
	}
	find := func(keep []byte) map[string]NodeKey {
		t.Helper()
		list, err := d.NodeKeys(dev, keep)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]NodeKey{}
		for _, k := range list {
			out[string(k.ID)] = k
		}
		return out
	}
	d.put(t, dev, "i", proto.Uint64(0), []NodeEntry{
		e(old, 1, NodeRead, "same", ver(1)), e(cur, 2, NodeRead, "same", ver(1)),
		e(old, 1, NodeRead, "newer now", ver(1)), e(cur, 2, NodeRead, "newer now", ver(2)),
	})
	if k := find(cur)[string(old)]; k.Missing != 0 || k.States[NodeRead] != 2 || k.Generation != 1 {
		t.Fatalf("everything found again: %+v", k)
	}
	if _, ok := find(cur)[string(cur)]; ok {
		t.Fatal("the key to keep is listed")
	}
	d.put(t, dev, "i", proto.Uint64(0), []NodeEntry{
		e(old, 1, NodeRead, "alone", ver(1)),
		e(old, 1, NodeRead, "older now", ver(3)), e(cur, 2, NodeRead, "older now", ver(2)),
		with("one", e(old, 1, NodeRead, "conflict", ver(1, 1))), with("two", e(cur, 2, NodeRead, "conflict", ver(2))),
		e(old, 1, NodeRead, "deleted twice", ver(1, 1)), e(cur, 2, NodeRead, "deleted twice", ver(2)),
		with("one", e(old, 1, NodeRead, "merged apart", ver(4))), with("two", e(cur, 2, NodeRead, "merged apart", ver(4))),
		with("one", e(old, 1, NodeRead, "a file alone", ver(4))),
		e(old, 1, NodeIgnored, "too late", ver(5)),
		e(old, 1, NodeFailed, "", ver(5)),
		e(foreign, 1, NodeUnknownKey, "", ver(5)),
	})
	keys := find(cur)
	if k := keys[string(old)]; k.Missing != 8 || k.Stuck != 3 {
		t.Fatalf("old key: %+v", k)
	}
	// Both sides of a conflict, and what nothing but this device can say
	// again: the version of a deletion covers both.
	if got, want := list(keys[string(old)].Crossed), []string{"conflict 1,1 one", "conflict 2 two", "merged apart 4 one", "merged apart 4 two"}; !slices.Equal(got, want) {
		t.Fatalf("in conflict: %q, want %q", got, want)
	}
	if got, want := list(keys[string(old)].Deletions), []string{"alone 1 ", "deleted twice 2,1 ", "older now 3 "}; !slices.Equal(got, want) {
		t.Fatalf("deletions: %q, want %q", got, want)
	}
	if k := keys[string(foreign)]; k.Missing != 1 || k.Stuck != 0 || k.States[NodeUnknownKey] != 1 {
		t.Fatalf("unknown key: %+v", k)
	}
	// Another node holding it proves nothing about this one.
	d.put(t, other, "i", proto.Uint64(0), []NodeEntry{e(cur, 2, NodeRead, "alone", ver(1))})
	if k := find(cur)[string(old)]; k.Missing != 8 {
		t.Fatalf("entries of another node taken into account: %+v", k)
	}

	// The keys the node retired are forgotten with what they sealed, and
	// remembered whatever happens to its index.
	if err := d.RetireNodeKeys(dev, [][]byte{old, []byte("short"), old}); err != nil {
		t.Fatal(err)
	}
	if _, ok := find(cur)[string(old)]; ok {
		t.Fatal("entries of a retired key still counted")
	}
	d.put(t, dev, "another index", proto.Uint64(0), nil)
	if r, _ := d.NodeRetired(dev); len(r) != 1 || !bytes.Equal(r[0], old) {
		t.Fatalf("retired keys: %x", r)
	}
	if k := find(cur); len(k) != 0 {
		t.Fatalf("entries of the former index: %v", k)
	}
	if err := d.Update(func(tx *Tx) error { return tx.DropRemote(dev) }); err != nil {
		t.Fatal(err)
	}
	if r, _ := d.NodeRetired(dev); len(r) != 0 {
		t.Fatal("keys of a removed node remembered")
	}
}

// Asking a node for its index again is not forgotten before the index was
// read, and an index read by an earlier version counts as not noted.
func TestNodeReadIsDurable(t *testing.T) {
	d, p := openTest(t)
	dev := identity.DeviceID{1}
	d.put(t, dev, "i", proto.Uint64(0), nil, &pb.FileInfo{Name: "x", Sequence: 5})
	if seq, noted := d.reached(t, dev); seq != 5 || !noted {
		t.Fatalf("read up to %d, noted %v", seq, noted)
	}
	if err := d.RereadNode(dev); err != nil {
		t.Fatal(err)
	}
	d.Close()
	d, err := Open(p, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if id, seq, _ := d.RemoteState(dev); seq != 0 || string(id) != "i" {
		t.Fatalf("after a restart: asked again from %d of %q", seq, id)
	}
	if n, _ := d.RemoteCount(dev); n != 1 {
		t.Fatal("the entries were dropped")
	}
	d.put(t, dev, "i", proto.Uint64(0), nil, &pb.FileInfo{Name: "x", Sequence: 5})
	d.Close()

	// Version 0.14.4 opens the database, receives an update and leaves.
	raw, err := sql.Open("sqlite3", "file:"+p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`UPDATE remote_state SET max_sequence=6`); err != nil {
		t.Fatal(err)
	}
	raw.Close()
	if d, err = Open(p, Options{}); err != nil {
		t.Fatal(err)
	}
	if seq, noted := d.reached(t, dev); seq != 6 || noted {
		t.Fatalf("read by an earlier version up to %d, noted %v", seq, noted)
	}
	d.Close()

	// A database that version made.
	if raw, err = sql.Open("sqlite3", "file:"+p); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`ALTER TABLE remote_state DROP COLUMN noted; DROP TABLE node_entries; DROP TABLE unsent`); err != nil {
		t.Fatal(err)
	}
	raw.Close()
	if d, err = Open(p, Options{}); err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if seq, noted := d.reached(t, dev); seq != 6 || noted {
		t.Fatalf("database of an earlier version: up to %d, noted %v", seq, noted)
	}
}

func TestUnsent(t *testing.T) {
	d, _ := openTest(t)
	a, b := identity.DeviceID{1}, identity.DeviceID{2}
	at := time.Unix(1_800_000_000, 0)
	for _, name := range []string{"x", "y", "z"} {
		if err := d.Update(func(tx *Tx) error { return tx.PutLocal(&pb.FileInfo{Name: name}) }); err != nil {
			t.Fatal(err)
		}
	}
	last := func(dev identity.DeviceID) uint64 {
		t.Helper()
		seq, err := d.LastSendable(dev)
		if err != nil {
			t.Fatal(err)
		}
		return seq
	}
	if last(a) != 3 {
		t.Fatalf("last entry to send: %d", last(a))
	}
	d.SetUnsent(a, "z", "unreadable", at)
	d.SetUnsent(a, "z", "too large", at.Add(time.Hour))
	d.SetUnsent(b, "z", "unreadable", at.Add(time.Hour))
	d.SetUnsent(b, "x", "unreadable", at.Add(time.Hour))
	if last(a) != 2 || last(b) != 2 {
		t.Fatalf("last entry to send: %d and %d, want 2", last(a), last(b))
	}
	both := []identity.DeviceID{a, b}
	list, err := d.Unsent(both, 10)
	if err != nil || len(list) != 2 || list[0].Name != "x" || list[1].Name != "z" || !list[1].Since.Equal(at) {
		t.Fatalf("not sent: %+v, %v", list, err)
	}
	if list, err := d.Unsent(both, 1); err != nil || len(list) != 1 || list[0].Name != "x" {
		t.Fatalf("the first one not sent: %+v, %v", list, err)
	}
	if list, err := d.Unsent([]identity.DeviceID{a}, 10); err != nil || len(list) != 1 || list[0].Name != "z" {
		t.Fatalf("not sent to the only device the folder is shared with: %+v, %v", list, err)
	}
	if list, err := d.Unsent(nil, 10); err != nil || len(list) != 0 {
		t.Fatalf("not sent, for a folder that is shared with nobody: %+v, %v", list, err)
	}
	if list, _ := d.UnsentTo(a); len(list) != 1 || list[0].Reason != "too large" {
		t.Fatalf("not sent to a: %+v", list)
	}
	d.SetUnsent(a, "z", "", at)
	if list, _ := d.UnsentTo(a); len(list) != 0 || last(a) != 3 {
		t.Fatalf("still not sent to a: %+v", list)
	}
	// The device may take up the index from where it was, once the folder is
	// shared with it again.
	if err := d.Update(func(tx *Tx) error { return tx.DropRemote(b) }); err != nil {
		t.Fatal(err)
	}
	if list, _ := d.UnsentTo(b); len(list) != 2 || last(b) != 2 {
		t.Fatalf("not sent to a device that was removed: %+v", list)
	}
}
