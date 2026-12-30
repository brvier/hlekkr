package engine

import (
	"fmt"
	"testing"
	"time"

	"hlekkr/core/identity"
	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

// TestObtainable: what a device has can be received from it as long as it may
// give it; all the versions of a conflict are needed at once.
func TestObtainable(t *testing.T) {
	clock := &testClock{t: time.Unix(1_700_000_000, 0)}
	a, b, c := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{}), newNode(t, "c", clock, Config{})
	expect := func(what string, want bool, from ...*tnode) {
		t.Helper()
		var devices []identity.DeviceID
		for _, n := range from {
			devices = append(devices, n.id)
		}
		if got, err := b.f.Obtainable(devices, nil); err != nil || got != want {
			t.Errorf("%s: obtainable %v, %v; want %v", what, got, err, want)
		}
	}
	a.write("doc", "first")
	syncAll(t, a, b, c)
	expect("nothing is needed", false, a, c)

	a.write("new", "from a")
	a.scan()
	send(t, a, b)
	expect("a has it", true, a, c)
	expect("only a has it", false, c)
	expect("nobody is there", false)
	b.f.SetSourceFilter(func(_ identity.DeviceID, size int64) bool { return size < 3 })
	expect("too large for now", false, a, c)
	b.f.SetSourceFilter(nil)
	syncAll(t, a, b, c)

	a.write("doc", "changed by a")
	c.write("doc", "changed by c")
	a.scan()
	c.scan()
	send(t, a, b)
	send(t, c, b)
	expect("both versions", true, a, c)
	expect("the version of a alone", false, a)
	expect("the version of c alone", false, c)
	syncAll(t, a, b, c)

	if err := a.fs.Remove("new"); err != nil {
		t.Fatal(err)
	}
	a.scan()
	send(t, a, b)
	if _, deletions, _, err := b.db.NeedTotals(); err != nil || deletions != 1 {
		t.Fatalf("setup: %d deletions, %v", deletions, err)
	}
	expect("a deletion needs nobody", false, a, c)
}

// TestObtainableAmongMany: the one file that a device can give is found among
// all those it only has in an older version.
func TestObtainableAmongMany(t *testing.T) {
	clock := &testClock{t: time.Unix(1_700_000_000, 0)}
	b := newNode(t, "b", clock, Config{})
	a, c := identity.DeviceID{1}, identity.DeviceID{2}
	const files = 2*needPage + 50
	announce := func(dev identity.DeviceID, latest func(i int) bool) {
		t.Helper()
		var entries []*pb.FileInfo
		for i := range files {
			fi := &pb.FileInfo{Name: fmt.Sprintf("%04d", i), Type: pb.FileType_FILE, Size: 5, Sequence: uint64(i + 1),
				Version: &pb.Vector{Counters: []*pb.Counter{{Id: 7, Value: 1}}}, Blocks: []*pb.BlockInfo{{Size: 5, Hash: make([]byte, 32)}}}
			if latest(i) {
				fi.Version.Counters[0].Value, fi.Blocks[0].Hash[0] = 2, 1
			}
			entries = append(entries, fi)
		}
		if _, err := b.f.ApplyRemote(dev, index.NewBatch(dev[:8], nil, entries)); err != nil {
			t.Fatal(err)
		}
	}
	announce(a, func(int) bool { return true })
	announce(c, func(int) bool { return false })
	if n, _, _, err := b.db.NeedTotals(); err != nil || n != files {
		t.Fatalf("setup: %d files needed, %v", n, err)
	}
	if got, err := b.f.Obtainable([]identity.DeviceID{c}, nil); err != nil || got {
		t.Errorf("obtainable from c, which has none of it: %v, %v", got, err)
	}
	announce(c, func(i int) bool { return i == files-1 })
	if got, err := b.f.Obtainable([]identity.DeviceID{c}, nil); err != nil || !got {
		t.Errorf("not obtainable from c, which has the last one: %v, %v", got, err)
	}
}
