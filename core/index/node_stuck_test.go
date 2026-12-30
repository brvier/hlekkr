package index

import (
	"bytes"
	"testing"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
)

// TestStuckEntries: an entry that a node only has under a former key is stuck
// when this device has nothing at least as recent to send under the current one,
// and is not about to take it.
func TestStuckEntries(t *testing.T) {
	dev := identity.DeviceID{1}
	old, cur := keyID(1), keyID(2)
	file := func(counters ...uint64) *pb.FileInfo {
		return &pb.FileInfo{Name: "doc", Version: ver(counters...), Blocks: []*pb.BlockInfo{{Hash: bytes.Repeat([]byte{1}, 32), Size: 1}}}
	}
	invalid := func(counters ...uint64) *pb.FileInfo {
		fi := file(counters...)
		fi.Invalid = true
		return fi
	}
	for _, tc := range []struct {
		name string
		here *pb.FileInfo // what this device has, against version 2 on the node
		// under the current key, and the one of the two that is retained
		current, retained *pb.FileInfo
		need, dirty       bool
		stuck             int
	}{
		{name: "nothing here", stuck: 1},
		{name: "nothing here yet", need: true},
		{name: "not looked at yet", dirty: true},
		{name: "the same here", here: file(2)},
		{name: "a later one here", here: file(3)},
		{name: "an earlier one here", here: file(1), stuck: 1},
		{name: "an earlier one here, about to be replaced", here: file(1), need: true},
		{name: "another one here", here: file(1, 1), stuck: 1},
		{name: "invalid here", here: invalid(2), stuck: 1},
		{name: "invalid here, about to be replaced", here: invalid(1), need: true},
		{name: "an earlier one under the current key, a later one here", here: file(3), current: file(1)},
		{name: "an earlier one under the current key and here", here: file(1), current: file(1), stuck: 1},
		{name: "in conflict, nothing here", current: file(1, 1), retained: file(2), stuck: 1},
		{name: "in conflict, one about to be taken", current: file(1, 1), retained: file(2), need: true},
		{name: "in conflict, the other one to be read again", here: file(1, 1), current: file(1, 1), retained: file(1, 1)},
		{name: "in conflict, the other one read and not taken", here: file(1, 1), current: file(1, 1), retained: file(2), stuck: 1},
		{name: "in conflict, settled here", here: file(2, 1), current: file(1, 1), retained: file(2)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, _ := openTest(t)
			held := []NodeEntry{{FileID: []byte("old"), KeyID: old, Generation: 1, State: NodeRead, Name: "doc", Version: ver(2), Content: []byte("two")}}
			if tc.current != nil {
				held = append(held, NodeEntry{FileID: []byte("cur"), KeyID: cur, Generation: 2, State: NodeRead, Name: "doc", Version: tc.current.Version, Content: []byte("other")})
			}
			retained := file(2)
			if tc.retained != nil {
				retained = tc.retained
			}
			retained.Sequence = 1
			d.put(t, dev, "i", proto.Uint64(0), held, retained)
			err := d.Update(func(tx *Tx) error {
				if tc.here != nil {
					if err := tx.PutLocal(tc.here); err != nil {
						return err
					}
				}
				var need *Need
				if tc.need {
					need = &Need{Name: "doc"}
				}
				if err := tx.SetNeed("doc", need); err != nil {
					return err
				}
				if tc.dirty {
					return tx.markDirty("doc")
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			keys, err := d.NodeKeys(dev, cur)
			if err != nil || len(keys) != 1 {
				t.Fatalf("%+v, %v", keys, err)
			}
			if k := keys[0]; k.Missing != 1 || k.Stuck != tc.stuck || len(k.Deletions) != 0 {
				t.Errorf("missing %d, stuck %d, want 1 and %d", k.Missing, k.Stuck, tc.stuck)
			}
		})
	}
}

// TestVersionOf: the version of an entry and its validity are read without the
// rest of it.
func TestVersionOf(t *testing.T) {
	for _, fi := range []*pb.FileInfo{
		{},
		{Name: "doc", Type: pb.FileType_FILE, Size: 3 << 20, ModifiedNs: 1, Permissions: 0o644, Version: ver(1, 2), Sequence: 9,
			Blocks:     []*pb.BlockInfo{{Hash: bytes.Repeat([]byte{7}, 32), Size: 1 << 20}, {Hash: bytes.Repeat([]byte{12}, 32), Size: 3}},
			ModifiedBy: 4, Invalid: true, Ancestors: [][]byte{bytes.Repeat([]byte{12, 1}, 16)}},
		{Name: "gone", Deleted: true, Version: ver(0, 5)},
		{Name: "link", Type: pb.FileType_SYMLINK, SymlinkTarget: "to", Invalid: true},
	} {
		b, err := marshal(fi)
		if err != nil {
			t.Fatal(err)
		}
		v, valid, err := versionOf(b)
		if err != nil || valid == fi.Invalid || Compare(v, fi.Version) != Equal {
			t.Errorf("%q: %v, valid %v, %v", fi.Name, v, valid, err)
		}
		if len(b) > 0 {
			if _, _, err := versionOf(b[:len(b)-1]); err == nil {
				t.Errorf("%q: read although it is cut short", fi.Name)
			}
		}
	}
}
