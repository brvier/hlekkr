package vault

import (
	"bytes"
	"fmt"
	"slices"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
)

// deviceNumber returns the ID of a device that a test numbers.
func deviceNumber(i int) identity.DeviceID {
	return identity.ComputeID([]byte(fmt.Sprint("device ", i)), nil)
}

// recordOf returns the record of a sheet that lists nodes and says which ones
// have it, or does not say.
func recordOf(t *testing.T, sheet byte, said bool, nodes ...identity.DeviceID) *pb.RecoveryRecord {
	t.Helper()
	var list []*pb.SheetNode
	for _, id := range nodes {
		list = append(list, &pb.SheetNode{DeviceId: id[:]})
	}
	r, err := Record(NewSheet(bytes.Repeat([]byte{sheet}, 32), nil, list, time.Unix(1700000000+int64(sheet), 0)))
	if err != nil {
		t.Fatal(err)
	}
	if said {
		r.HeldBy = &pb.DeviceList{}
	}
	return r
}

// TestHoldersOfARecordAddUp: what the devices tell each other of the nodes
// that have a record adds up, and only what is new counts as a change, or they
// would tell each other for ever. The records in use elsewhere stay as they
// are.
func TestHoldersOfARecordAddUp(t *testing.T) {
	one, two, stranger := deviceNumber(1), deviceNumber(2), deviceNumber(3)
	made := recordOf(t, 1, true, one, two)
	with := func(ids ...[]byte) *pb.RecoveryRecord {
		r := proto.Clone(made).(*pb.RecoveryRecord)
		r.HeldBy = &pb.DeviceList{Ids: ids}
		return r
	}
	silent := recordOf(t, 1, false, one, two) // from a device of version 0.14.4

	set, changed := MergeRecords(nil, made)
	if !changed || len(set) != 1 || set[0].HeldBy == nil || HeldBy(set[0], one) {
		t.Fatalf("a sheet just made: %v, changed %v", set, changed)
	}
	for _, step := range []struct {
		what    string
		add     *pb.RecoveryRecord
		changes bool
		holders []identity.DeviceID
	}{
		{"the same", made, false, nil},
		{"a device that does not say", silent, false, nil},
		{"one node", with(one[:]), true, []identity.DeviceID{one}},
		{"an earlier copy", made, false, []identity.DeviceID{one}},
		{"the other node, named twice", with(two[:], two[:]), true, []identity.DeviceID{one, two}},
		{"both", with(two[:], one[:]), false, []identity.DeviceID{one, two}},
		{"one that the sheet does not list", with(stranger[:]), false, []identity.DeviceID{one, two}},
		{"what is no device", with(nil, []byte("short")), false, []identity.DeviceID{one, two}},
	} {
		was, before := set[0], proto.Clone(set[0])
		next, changed := MergeRecords(set, step.add)
		if changed != step.changes || len(next) != 1 || len(next[0].HeldBy.GetIds()) != len(step.holders) {
			t.Fatalf("%s: %v, changed %v", step.what, next[0].HeldBy, changed)
		}
		for _, id := range step.holders {
			if !HeldBy(next[0], id) {
				t.Errorf("%s: %s is not among the nodes that have it", step.what, id.Short())
			}
		}
		if !proto.Equal(was, before) {
			t.Errorf("%s: the record known before was changed in place", step.what)
		}
		set = next
	}

	// A record that did not say does from the first device that knows, and
	// one that is received for the first time is checked as well.
	if set, changed := MergeRecords([]*pb.RecoveryRecord{silent}, made); !changed || set[0].HeldBy == nil {
		t.Errorf("a record that did not say: %v, changed %v", set[0].HeldBy, changed)
	}
	if set, _ := MergeRecords(nil, with(stranger[:], one[:], one[:], []byte("short"))); len(set) != 1 || len(set[0].HeldBy.Ids) != 1 || !HeldBy(set[0], one) {
		t.Errorf("a record received with holders: %v", set)
	}
}

// TestHoldersNeverRefuseARecord: a record that is refused is a sheet that
// opens nothing. Whatever is said of its holders, it is taken, and what is
// kept of them stays small.
func TestHoldersNeverRefuseARecord(t *testing.T) {
	r := recordOf(t, 1, true) // a sheet of version 0.14.4 lists no node
	r.HeldBy.Ids = [][]byte{nil, []byte("short")}
	for i := range 5000 {
		id := deviceNumber(i)
		r.HeldBy.Ids = append(r.HeldBy.Ids, id[:])
	}
	set, changed := MergeRecords(nil, r)
	if !changed || len(set) != 1 {
		t.Fatalf("%d records, changed %v", len(set), changed)
	}
	if n := len(set[0].HeldBy.Ids); n == 0 || n > 100 {
		t.Errorf("%d holders kept", n)
	}
	if first := deviceNumber(0); !bytes.Equal(set[0].HeldBy.Ids[0], first[:]) {
		t.Errorf("%x is kept, which is no device", set[0].HeldBy.Ids[0])
	}
	if _, changed := MergeRecords(set, r); changed {
		t.Error("the same again is a change")
	}
}

// TestLatestSheetOfAFolder: of the sheets that cover a key, the latest is the
// one to look at: an older one may have been thrown away.
func TestLatestSheetOfAFolder(t *testing.T) {
	k := testKey(t, "docs", 1, 3)
	var records []*pb.RecoveryRecord
	for i := range 3 {
		r := recordOf(t, byte(i+1), true, deviceNumber(1))
		if i < 2 {
			r.Keys = []*pb.CoveredKey{{Folder: "docs", KeyId: k.ID}}
		}
		records, _ = MergeRecords(records, r)
	}
	want := recordOf(t, 2, true).Ed25519Public
	if got := Covering(records, "docs", k.ID); got == nil || !slices.Equal(got.Ed25519Public, want) {
		t.Errorf("got the sheet of %v", got.GetCreatedNs())
	}
	if got := Covering(records, "photos", k.ID); got != nil {
		t.Errorf("a sheet for a folder that none covers: %v", got.GetCreatedNs())
	}
}
