package model

import (
	"context"
	"maps"
	"slices"
	"testing"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
	"hlekkr/core/vault"
)

// texts lists the contents of a device's files, sorted: after a conflict,
// which one kept the name does not matter.
func (s *station) texts() []string { return slices.Sorted(maps.Values(s.files())) }

// step scans, pulls and looks at the node's entries once, without letting
// what follows arrive.
func (s *station) step() {
	s.g.t.Helper()
	if _, err := s.eng.Scan(context.Background()); err != nil {
		s.g.t.Fatal(err)
	}
	if _, err := s.eng.Pull(context.Background(), s.m); err != nil {
		s.g.t.Fatal(err)
	}
	s.m.CheckPurges("f")
}

// A device that renewed the key itself has read a file under the first key
// and not fetched it yet. Meanwhile another renewal, whose author is lost,
// moved the file under a third key and had the first one forgotten. The file
// is on the node, under a key the device has: it gets it.
func TestFileMovedToAnotherKeyIsReceived(t *testing.T) {
	k1, k2, k3 := mustKey(t, 1, 1), mustKey(t, 2, 5), mustKey(t, 3, 7)
	g := newGroup(t)
	a, b := g.add("a", k1), g.add("b", k1, k2, k3)
	a.write("x", "only on the node")
	a.connect(-1)
	g.trusted = []*station{a}
	g.settle()
	b.connect(-1)
	g.trusted = []*station{a, b}
	g.deliver()
	if ref, err := b.db.SealedRef(g.node.id, "x"); err != nil || ref == nil {
		t.Fatalf("setup: index not read (%v)", err)
	}
	b.disconnect()

	a.setKeys(k1, k2)
	g.settle()
	if got := g.kept(); got[1] != 0 || got[2] != 1 {
		t.Fatalf("setup: %v", got)
	}
	a.disconnect()
	g.trusted = []*station{b}

	b.connect(-1)
	g.settle()
	if got := b.files()["x"]; got != "only on the node" {
		t.Fatalf("files received: %q", b.files())
	}
}

// Both sides of a conflict are on the node under different keys, and the
// device reads the index again once it took them: the same entries as before
// are no regression.
func TestConflictAcrossKeysReadAgain(t *testing.T) {
	k1, k2, k3 := mustKey(t, 1, 1), mustKey(t, 2, 5), mustKey(t, 3, 7)
	g := newGroup(t)
	x, y := g.add("x", k1), g.add("y", k2)
	x.write("doc", "side x")
	y.write("doc", "side y")
	x.step()
	y.step()
	fx, _ := x.db.Local("doc")
	fy, _ := y.db.Local("doc")
	g.adopt(x, k1, fx)
	g.adopt(y, k2, fy)
	g.trusted = nil

	b := g.add("b", k1, k2)
	c := b.connect(-1)
	g.deliver()
	b.step() // takes the side under its current key, and asks for the other
	c.room = 0
	g.deliver()
	if ref, err := b.db.SealedRef(g.node.id, "doc"); err != nil || ref == nil || index.Compare(ref.Version, fx.Version) != index.Equal {
		t.Fatalf("setup: the other side is not the one retained: %+v (%v)", ref, err)
	}
	b.setKeys(k1, k2, k3)
	b.connect(-1)
	g.settle()
	if n := b.count("vault-tampered"); n != 0 {
		t.Fatalf("an honest node accused %d times: %+v", n, b.m.VaultPeers("f"))
	}
	if got := b.texts(); !slices.Equal(got, []string{"side x", "side y"}) {
		t.Fatalf("contents: %q", got)
	}
	if got := g.kept(); got[1]+got[2] != 0 {
		t.Fatalf("on the node: %v", got)
	}
}

// Two devices that each settled a conflict with what they knew of it can
// give the same version to two different contents (engine.sameEntry). Under
// two keys, both are on the node: neither stands in for the other.
func TestSameVersionOtherContentIsNotFoundAgain(t *testing.T) {
	k1, k2 := mustKey(t, 1, 1), mustKey(t, 2, 5)
	g := newGroup(t)
	x, y := g.add("x", k1), g.add("y", k2)
	x.write("doc", "content x")
	y.write("doc", "content y")
	x.step()
	y.step()
	fx, _ := x.db.Local("doc")
	fy, _ := y.db.Local("doc")
	merged := index.Merge(fx.Version, fy.Version)
	fx.Version, fy.Version = merged, merged
	g.adopt(x, k1, fx)
	g.adopt(y, k2, fy)
	g.trusted = nil

	b := g.add("b", k1, k2)
	b.connect(-1)
	g.settle()
	if got := b.texts(); !slices.Equal(got, []string{"content x", "content y"}) {
		t.Fatalf("contents: %q", got)
	}
	if got := g.kept(); got[1] != 0 {
		t.Fatalf("on the node: %v", got)
	}
}

// The node held a file under one key, and an earlier state of it under
// another. It lost its store, and only that earlier state came back: a
// device that never fetched the first one takes what there is.
func TestEarlierStateUnderAnotherKeyAfterNodeWasRebuilt(t *testing.T) {
	k1, k2 := mustKey(t, 1, 1), mustKey(t, 2, 5)
	g := newGroup(t)
	x := g.add("x", k1)
	x.write("doc", "first state")
	x.step()
	first, _ := x.db.Local("doc")
	x.write("doc", "second state")
	x.step()
	second, _ := x.db.Local("doc")
	g.adopt(x, k1, second)
	g.trusted = nil
	b := g.add("b", k1, k2)
	b.connect(-1)
	g.deliver() // the index only: b fetches nothing
	b.disconnect()

	x.write("doc", "first state")
	g.replaceStore()
	g.adopt(x, k2, first)
	b.connect(-1)
	g.settle()
	if got := b.files()["doc"]; got != "first state" {
		t.Fatalf("files received: %q", b.files())
	}
}

// A device that knew part of a conflict only settles that part, under the
// same key: the node moves forward, whatever it holds under another key.
func TestPartlySettledConflictIsNoRegression(t *testing.T) {
	k1, k2 := mustKey(t, 1, 1), mustKey(t, 2, 5)
	g := newGroup(t)
	x, y := g.add("x", k1), g.add("y", k2)
	x.write("doc", "one")
	x.step()
	first, _ := x.db.Local("doc")
	x.write("doc", "two")
	x.step()
	second, _ := x.db.Local("doc")
	y.write("doc", "side y")
	y.step()
	side, _ := y.db.Local("doc")
	g.trusted = nil

	b := g.add("b", k1, k2)
	c := b.connect(-1)
	c.room = 0 // nothing b makes reaches the node
	for _, e := range []struct {
		from *station
		key  *vault.Key
		fi   *pb.FileInfo
	}{{x, k1, second}, {y, k2, side}} {
		g.adopt(e.from, e.key, e.fi)
		g.node.m.LocalIndexChanged("f")
		g.deliver()
		b.step()
	}
	// y had met the first state of x only.
	partly := proto.Clone(side).(*pb.FileInfo)
	partly.Version = index.Merge(first.Version, side.Version)
	g.adopt(y, k2, partly)
	g.node.m.LocalIndexChanged("f")
	g.deliver()
	if ref, err := b.db.SealedRef(g.node.id, "doc"); err != nil || ref == nil || index.Compare(ref.Version, partly.Version) != index.Equal {
		t.Fatalf("the entry the node moved to is not the one retained: %+v (%v)", ref, err)
	}
	if n := b.count("vault-tampered"); n != 0 {
		t.Fatalf("an honest node accused %d times: %+v", n, b.m.VaultPeers("f"))
	}
}

// A device restored from the node has no trace of the files deleted before
// it came. It changes the key: the deletions move to the new one too, and
// the old key is forgotten.
func TestDeletionsFollowTheKeyChangeOfARestoredDevice(t *testing.T) {
	k1, k2 := mustKey(t, 1, 1), mustKey(t, 2, 5)
	g := newGroup(t)
	a, away := g.add("a", k1), g.add("away", k1)
	a.write("kept", "still there")
	a.write("deleted", "known to the device that is away")
	a.connect(-1)
	away.connect(-1)
	g.settle()
	away.disconnect()
	if err := a.fs.Remove("deleted"); err != nil {
		t.Fatal(err)
	}
	g.settle()
	a.disconnect()
	g.trusted = nil

	b := g.add("b", k1)
	b.connect(-1)
	g.settle()
	if got := b.files(); len(got) != 1 {
		t.Fatalf("setup: restored %q", got)
	}
	b.setKeys(k1, k2)
	g.settle()
	if got := g.kept(); got[1] != 0 || got[2] != 2 {
		t.Fatalf("on the node: %v", got)
	}
	if ct, _ := g.store().Counts(); ct.Blocks != 1 {
		t.Fatalf("%d blocks left on the node", ct.Blocks)
	}

	// The deletion is still known: the file does not come back.
	away.setKeys(k1, k2)
	away.connect(-1)
	g.trusted = []*station{b, away}
	g.settle()
	if got := b.files(); len(got) != 1 {
		t.Fatalf("a deleted file came back: %q", got)
	}
	if got := away.files(); len(got) != 1 {
		t.Fatalf("the deletion did not reach the device that was away: %q", got)
	}
}

// A device that leaves out some names never sends them under a new key. When
// it alone is left, their entries under the old key are kept, and said to be.
func TestExcludedNamesKeepTheirKeyAndAreCounted(t *testing.T) {
	k1, k2 := mustKey(t, 1, 1), mustKey(t, 2, 5)
	g := newGroup(t)
	a, b := g.add("a", k1), g.addExcluding("b", []string{"*.iso"}, k1)
	a.write("notes", "taken by both")
	a.write("disk.iso", "only a and the node have it")
	a.connect(-1)
	b.connect(-1)
	g.settle()
	a.disconnect()
	g.trusted = []*station{b}
	if vp := b.m.VaultPeers("f")[0]; vp.PurgeBlocked != 0 {
		t.Fatalf("before any key change: %+v", vp)
	}
	b.setKeys(k1, k2)
	g.settle()
	if got := g.kept(); got[1] != 2 || got[2] != 1 {
		t.Fatalf("on the node: %v", got)
	}
	if vp := b.m.VaultPeers("f")[0]; vp.PurgeBlocked != 1 {
		t.Fatalf("the device does not say what it leaves under the old key: %+v", vp)
	}

	// Another device takes it, and finishes the job.
	c := g.add("c", k1, k2)
	c.connect(-1)
	g.settle()
	if got := c.files()["disk.iso"]; got != "only a and the node have it" {
		t.Fatalf("files received: %q", c.files())
	}
	if got := g.kept(); got[1] != 0 || got[2] != 2 {
		t.Fatalf("on the node at the end: %v", got)
	}
	if vp := b.m.VaultPeers("f")[0]; vp.PurgeBlocked != 0 {
		t.Fatalf("still counted: %+v", vp)
	}
}

// Two devices that never meet hold different contents under the same
// version. The node keeps the first one it gets, and would refuse the other
// for ever: whichever wins, everyone ends with it, and with a copy of the
// one that lost.
func TestSameVersionOtherContentThroughTheNode(t *testing.T) {
	for _, first := range []string{"a", "b"} {
		t.Run(first+" first", func(t *testing.T) {
			k := mustKey(t, 1, 1)
			g := newGroup(t)
			a, b := g.add("a", k), g.add("b", k)
			a.write("doc", "content a")
			b.write("doc", "content b")
			a.step()
			b.step()
			fa, _ := a.db.Local("doc")
			fb, _ := b.db.Local("doc")
			merged := index.Merge(fa.Version, fb.Version)
			for s, fi := range map[*station]*pb.FileInfo{a: fa, b: fb} {
				fi.Version = merged
				if err := s.db.Update(func(tx *index.Tx) error { return tx.PutLocal(fi) }); err != nil {
					t.Fatal(err)
				}
			}
			one, other := a, b
			if first == "b" {
				one, other = b, a
			}
			one.connect(-1)
			g.settle()
			other.connect(-1)
			g.settle()
			for _, s := range []*station{a, b} {
				if got := s.texts(); !slices.Equal(got, []string{"content a", "content b"}) {
					t.Fatalf("%s: contents %q", s.name, got)
				}
			}
			if a.files()["doc"] != b.files()["doc"] {
				t.Fatalf("still different: %q and %q", a.files()["doc"], b.files()["doc"])
			}
			for _, s := range []*station{a, b} {
				if needs, err := s.db.Needs(); err != nil || len(needs) != 0 {
					t.Fatalf("%s: still needs %+v (%v)", s.name, needs, err)
				}
			}
		})
	}
}

// A file was deleted on one side and changed on the other, by devices that
// are lost, each under its own key. A device restored with both keys has no
// entry of it, which is all there is to do about the deletion: the file comes
// back, whichever key is the current one.
func TestFileChangedAndDeletedAcrossKeysIsReceived(t *testing.T) {
	k1, k2 := mustKey(t, 1, 1), mustKey(t, 2, 5)
	for _, tc := range []struct {
		name          string
		changed, gone *vault.Key
	}{{"deletion under the current key", k1, k2}, {"file under the current key", k2, k1}} {
		t.Run(tc.name, func(t *testing.T) {
			g := newGroup(t)
			x, y := g.add("x", tc.changed), g.add("y", tc.gone)
			x.write("doc", "before")
			x.step()
			before, _ := x.db.Local("doc")
			gone := &pb.FileInfo{Name: "doc", Type: pb.FileType_FILE, Deleted: true,
				Version: index.Update(before.Version, y.id.ShortID(), g.now.Unix()), ModifiedBy: y.id.ShortID()}
			x.write("doc", "changed since")
			x.step()
			changed, _ := x.db.Local("doc")
			g.adopt(x, tc.changed, changed)
			g.adopt(y, tc.gone, gone)
			g.trusted = nil

			b := g.add("b", k1, k2)
			b.connect(-1)
			g.settle()
			if got := b.files()["doc"]; got != "changed since" {
				t.Fatalf("files received: %q", b.files())
			}
			if got := g.kept(); got[1] != 0 || got[2] != 1 {
				t.Fatalf("on the node: %v", got)
			}
			if n := b.count("vault-tampered"); n != 0 {
				t.Fatalf("an honest node accused %d times", n)
			}
		})
	}
}

// Two devices deleted the same file, each under its own key, and are lost.
// Neither deletion includes the other: the one that replaces both does.
func TestDeletionsInConflictAcrossKeysBecomeOne(t *testing.T) {
	k1, k2 := mustKey(t, 1, 1), mustKey(t, 2, 5)
	g := newGroup(t)
	x, y := g.add("x", k1), g.add("y", k2)
	deleted := func(s *station) *pb.FileInfo {
		return &pb.FileInfo{Name: "doc", Type: pb.FileType_FILE, Deleted: true,
			Version: index.Update(nil, s.id.ShortID(), g.now.Unix()), ModifiedBy: s.id.ShortID()}
	}
	g.adopt(x, k1, deleted(x))
	g.adopt(y, k2, deleted(y))
	g.trusted = nil

	b := g.add("b", k1, k2)
	b.connect(-1)
	g.settle()
	if got := g.kept(); got[1] != 0 || got[2] != 1 {
		t.Fatalf("on the node: %v", got)
	}
	both := index.Merge(deleted(x).Version, deleted(y).Version)
	fi, err := b.db.Remote(g.node.id, "doc")
	if err != nil || fi == nil || !fi.Deleted || index.Compare(fi.Version, both) == index.Lesser || index.Compare(fi.Version, both) == index.Concurrent {
		t.Fatalf("the deletion left: %v (%v)", fi, err)
	}
}
