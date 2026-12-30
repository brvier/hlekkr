package index

import (
	"bytes"
	"fmt"
	"slices"
	"testing"
	"time"

	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
)

// TestNodeLacks: what a node may never have been sent is looked for among the
// entries it has passed, by pages, and nothing that is known not to be for it.
func TestNodeLacks(t *testing.T) {
	d, _ := openTest(t)
	dev, other := identity.DeviceID{1}, identity.DeviceID{2}
	local := func(name string, invalid bool, counters ...uint64) {
		t.Helper()
		err := d.Update(func(tx *Tx) error {
			return tx.PutLocal(&pb.FileInfo{Name: name, Version: ver(counters...), Invalid: invalid, Size: int64(len(name))})
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	held := func(name string, state NodeState, key byte, counters ...uint64) NodeEntry {
		return NodeEntry{FileID: append([]byte(name), key), KeyID: keyID(key), Generation: uint32(key), State: state, Name: name, Version: ver(counters...)}
	}
	local("never sent", false, 1)
	local("same", false, 1)
	local("behind", false, 2)
	local("ahead", false, 1)
	local("in conflict", false, 2)
	local("under the former key only", false, 1)
	local("refused", false, 2)
	local("invalid", true, 1)
	local("noted", false, 1)
	local("noted for another", false, 1)
	local("too large for now", false, 1)
	last := d.Sequence()
	local("not reached yet", false, 1)
	if err := d.Update(func(tx *Tx) error {
		if err := tx.PutNodeEntries(dev, []NodeEntry{
			held("same", NodeRead, 2, 1), held("behind", NodeRead, 2, 1), held("ahead", NodeRead, 2, 2),
			held("in conflict", NodeRead, 2, 1, 1), held("under the former key only", NodeRead, 1, 1),
			held("refused", NodeFailed, 2, 1),
		}); err != nil {
			return err
		}
		return tx.PutNodeEntries(other, []NodeEntry{held("never sent", NodeRead, 2, 1)})
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_800_000_000, 0)
	for name, to := range map[string]identity.DeviceID{"noted": dev, "noted for another": other} {
		if err := d.SetUnsent(to, name, "unreadable", now); err != nil {
			t.Fatal(err)
		}
	}
	within := func(fi *pb.FileInfo) bool { return fi.Name != "too large for now" }
	want := []string{"never sent", "behind", "under the former key only", "refused", "noted for another"}
	for _, limit := range []int{1, 2, 3, 100} {
		t.Run(fmt.Sprintf("pages of %d", limit), func(t *testing.T) {
			var got []string
			pages := 0
			for page := (Lacking{}); ; {
				var err error
				if page, err = d.NodeLacks(dev, keyID(2), page.Next, last, limit, within); err != nil {
					t.Fatal(err)
				}
				got = append(got, page.Names...)
				if pages++; page.Next == 0 {
					break
				}
			}
			if !slices.Equal(got, want) {
				t.Errorf("lacking: %q, want %q", got, want)
			}
			if looked := 10; pages > looked/limit+1 { // all but the noted one
				t.Errorf("%d pages", pages)
			}
		})
	}
}

// TestLackingLargeFiles: what is sent again is written in transactions of a
// bounded size, whatever that of the files.
func TestLackingLargeFiles(t *testing.T) {
	d, _ := openTest(t)
	blocks := make([]*pb.BlockInfo, pageBytes/64) // more than half a page
	for i := range blocks {
		blocks[i] = &pb.BlockInfo{Hash: bytes.Repeat([]byte{byte(i), byte(i >> 8)}, 16), Size: 1 << 20}
	}
	const files = 5
	for i := range files {
		if err := d.Update(func(tx *Tx) error {
			return tx.PutLocal(&pb.FileInfo{Name: fmt.Sprintf("video-%d", i), Version: ver(1), Blocks: blocks})
		}); err != nil {
			t.Fatal(err)
		}
	}
	found := 0
	for page := (Lacking{}); ; {
		var err error
		if page, err = d.NodeLacks(identity.DeviceID{1}, keyID(1), page.Next, d.Sequence(), 100, func(*pb.FileInfo) bool { return true }); err != nil {
			t.Fatal(err)
		}
		if len(page.Names) > 2 {
			t.Errorf("a page of %d large files", len(page.Names))
		}
		if found += len(page.Names); page.Next == 0 {
			break
		}
	}
	if found != files {
		t.Errorf("%d files found lacking, want %d", found, files)
	}
}

// TestSentOutlivesTheShare: which index a device was sent, with a note of what it
// was not, is known for as long as the device may remember that index: also when
// the folder is no longer shared with it.
func TestSentOutlivesTheShare(t *testing.T) {
	d, p := openTest(t)
	dev := identity.DeviceID{1}
	known := func() string {
		t.Helper()
		s, err := d.SentTo(dev)
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%q %d", s.IndexID, s.Limit)
	}
	if got := known(); got != `"" 0` {
		t.Fatalf("of a device that was sent nothing: %s", got)
	}
	for _, s := range []Sent{{IndexID: []byte("one"), Limit: 5 << 40}, {IndexID: []byte("one")}, {IndexID: []byte("two")}} {
		if err := d.SetSentTo(dev, s); err != nil {
			t.Fatal(err)
		}
		if got, want := known(), fmt.Sprintf("%q %d", s.IndexID, s.Limit); got != want {
			t.Fatalf("%s, want %s", got, want)
		}
	}
	d.Close()
	d, err := Open(p, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := d.Update(func(tx *Tx) error { return tx.DropRemote(dev) }); err != nil {
		t.Fatal(err)
	}
	if got := known(); got != `"two" 0` {
		t.Errorf("after a restart, once the folder is no longer shared with the device: %s", got)
	}
}
