package index

import (
	"testing"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
)

// What a device sends again may be older than what is kept of it: an entry
// never gives way to one numbered before it, but for a new index, where the
// numbers start again.
func TestOlderEntryDoesNotComeBack(t *testing.T) {
	d, _ := openTest(t)
	dev := identity.DeviceID{1}
	size := func(name string) int64 {
		t.Helper()
		fi, err := d.Remote(dev, name)
		if err != nil {
			t.Fatal(err)
		}
		return fi.GetSize()
	}
	d.put(t, dev, "i", proto.Uint64(0), nil, &pb.FileInfo{Name: "x", Sequence: 7, Size: 7}, &pb.FileInfo{Name: "y", Sequence: 8, Size: 8})
	d.put(t, dev, "i", proto.Uint64(0), nil, &pb.FileInfo{Name: "x", Sequence: 3, Size: 3}, &pb.FileInfo{Name: "z", Sequence: 4, Size: 4})
	if size("x") != 7 || size("z") != 4 {
		t.Fatalf("x is the entry numbered %d, z the one numbered %d", size("x"), size("z"))
	}
	d.put(t, dev, "i", proto.Uint64(8), nil, &pb.FileInfo{Name: "x", Sequence: 9, Size: 9})
	if size("x") != 9 {
		t.Fatalf("x stayed at the entry numbered %d", size("x"))
	}
	d.put(t, dev, "j", proto.Uint64(0), nil, &pb.FileInfo{Name: "x", Sequence: 1, Size: 1})
	if size("x") != 1 {
		t.Fatalf("x stayed at the entry numbered %d of the previous index", size("x"))
	}
}
