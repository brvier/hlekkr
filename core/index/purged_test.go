package index

import (
	"testing"

	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
)

// TestEntriesOfARetiredKeyAreForgotten: once a node retired a key, it no
// longer holds the files last read under it. They are no longer taken for
// its own, and whether they are needed is to be looked at again. What it
// presented is still held against it.
func TestEntriesOfARetiredKeyAreForgotten(t *testing.T) {
	d, path := openTest(t)
	node, other := identity.DeviceID{1}, identity.DeviceID{2}
	old, cur := make([]byte, keyIDSize), make([]byte, keyIDSize)
	old[0], cur[0] = 1, 2
	version := &pb.Vector{Counters: []*pb.Counter{{Id: 7, Value: 1}}}
	present := func(dev identity.DeviceID, name string, key []byte) {
		t.Helper()
		if err := d.Update(func(tx *Tx) error {
			if _, err := tx.PutRemote(dev, NewBatch([]byte("index"), nil, []*pb.FileInfo{{Name: name, Version: version}})); err != nil {
				return err
			}
			return tx.PutSealedRefs(dev, []SealedRef{{Name: name, KeyID: key, Version: version}})
		}); err != nil {
			t.Fatal(err)
		}
	}
	present(node, "purged", old)
	present(node, "sealed again", cur)
	present(other, "purged", old)
	expect := func(when string, dev identity.DeviceID, name string, held bool) {
		t.Helper()
		if fi, err := d.Remote(dev, name); err != nil || (fi != nil) != held {
			t.Errorf("%s: %q of node %d: %v, %v; held: %v", when, name, dev[0], fi, err, held)
		}
	}
	// settle leaves nothing to look at again, and returns what there was.
	settle := func() []string {
		t.Helper()
		names, err := d.DirtyNames(100)
		if err != nil {
			t.Fatal(err)
		}
		if err := d.Update(func(tx *Tx) error {
			for _, n := range names {
				if err := tx.SetNeed(n, nil); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return names
	}
	settle()

	if err := d.RetireNodeKeys(node, [][]byte{old}); err != nil {
		t.Fatal(err)
	}
	expect("key retired", node, "purged", false)
	expect("key retired", node, "sealed again", true)
	expect("key retired by another node", other, "purged", true)
	if names := settle(); len(names) != 1 || names[0] != "purged" {
		t.Errorf("to be looked at again: %q", names)
	}
	if ref, err := d.SealedRef(node, "purged"); err != nil || ref == nil {
		t.Errorf("what the node presented is forgotten: %v, %v", ref, err)
	}
	present(node, "purged", cur)
	if err := d.RetireNodeKeys(node, [][]byte{old}); err != nil {
		t.Fatal(err)
	}
	expect("sealed again after that", node, "purged", true)

	// An index whose version 0.14.4 already recorded the retired key.
	present(other, "sealed again", cur)
	if err := d.SetMeta(retiredMeta(other), old); err != nil {
		t.Fatal(err)
	}
	d.Close()
	d, err := Open(path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := d.RetireNodeKeys(other, [][]byte{old}); err != nil {
		t.Fatal(err)
	}
	expect("key retired in version 0.14.4", other, "purged", false)
	expect("key retired in version 0.14.4", other, "sealed again", true)

	// A node removed, then added again with its keys retired as before.
	if err := d.Update(func(tx *Tx) error { return tx.DropRemote(other) }); err != nil {
		t.Fatal(err)
	}
	present(other, "purged", old)
	if err := d.RetireNodeKeys(other, [][]byte{old}); err != nil {
		t.Fatal(err)
	}
	expect("node added again", other, "purged", false)
	if keys, err := d.NodeRetired(other); err != nil || len(keys) != 1 {
		t.Errorf("node added again: retired keys %x, %v", keys, err)
	}
}
