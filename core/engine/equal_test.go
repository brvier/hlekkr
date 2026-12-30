package engine

import (
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"hlekkr/core/fsys"
	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

// equalVersions gives two devices different contents under the same version
// of "x", as two conflicts settled from different partial views do. first is
// written earlier: the other one wins.
func equalVersions(t *testing.T, clock *testClock, first, second *tnode) (v *pb.Vector) {
	t.Helper()
	for _, n := range []*tnode{first, second} {
		clock.tick()
		n.write("x", "from "+n.fs.Root())
		n.scan()
		fi, err := n.db.Local("x")
		if err != nil {
			t.Fatal(err)
		}
		v = index.Merge(v, fi.Version)
	}
	for _, n := range []*tnode{first, second} {
		fi, _ := n.db.Local("x")
		fi.Version = v
		if err := n.db.Update(func(tx *index.Tx) error { return tx.PutLocal(fi) }); err != nil {
			t.Fatal(err)
		}
	}
	return v
}

// An untrusted node keeps the entry it has when it is given another one
// under the same version. The device that meets it settles the conflict with
// a version that the node will take, whichever side wins, and needs nothing
// any more.
func TestEqualVersionsAgainstANodeThatKeepsItsOwn(t *testing.T) {
	for _, late := range []string{"device", "node"} {
		t.Run(late+" wins", func(t *testing.T) {
			clock := &testClock{t: time.Unix(1700000000, 0)}
			held := newNode(t, "held", clock, Config{}) // what the node holds
			b := newNode(t, "b", clock, Config{})
			first, second := held, b
			if late == "node" {
				first, second = b, held
			}
			v := equalVersions(t, clock, first, second)
			send(t, held, b)
			src := newSource(held)
			b.pull(src)
			b.scan()
			fi, _ := b.db.Local("x")
			if index.Compare(fi.Version, v) != index.Greater {
				t.Fatalf("settled under %v, which the node takes for the entry it has", fi.Version)
			}
			if needs, err := b.db.Needs(); err != nil || len(needs) != 0 {
				t.Fatalf("still needs %+v (%v)", needs, err)
			}
			got := slices.Sorted(maps.Values(liveTree(b)))
			if len(got) != 2 {
				t.Fatalf("both contents must be kept: %q", got)
			}
			if st := b.pull(src); st.Applied != 0 {
				t.Fatalf("settled again: %+v", st)
			}
		})
	}
}

// Every device that settles such a conflict makes a version of its own, at
// the same time as the others. They hold the same content by then: this ends
// there.
func TestEqualVersionsSettledByEveryDevice(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	var nodes []*tnode
	for i := range 5 {
		nodes = append(nodes, newNode(t, fmt.Sprintf("n%d", i), clock, Config{}))
	}
	equalVersions(t, clock, nodes[0], nodes[1])
	src := newSource(nodes...)
	for _, n := range nodes {
		for _, o := range nodes[:2] {
			if o != n {
				send(t, o, n)
			}
		}
	}
	for _, n := range nodes {
		n.pull(src)
	}
	syncAll(t, nodes...)
	for _, n := range nodes[1:] {
		assertSame(t, nodes[0], n)
	}
	if got := liveTree(nodes[0]); len(got) != 2 {
		t.Fatalf("both contents must be kept, once: %q", got)
	}
}

// Two devices that have the same file under the same version, but for its
// permissions, agree on those of the winner: only a receive-only folder keeps
// its own.
func TestEqualVersionsOfOtherPermissions(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a := newNode(t, "a", clock, Config{SyncPermissions: true})
	b := newNode(t, "b", clock, Config{SyncPermissions: true})
	a.write("x", "v1")
	syncAll(t, a, b)
	b.chmod("x", 0o600)
	st, err := b.fs.Lstat("x")
	if err != nil {
		t.Fatal(err)
	}
	theirs, fi := a.entry("x"), b.entry("x")
	fi.Permissions = permOf(st.Mode())
	if !wins(theirs, fi) {
		t.Fatal("the entry of b wins")
	}
	if err := b.db.Update(func(tx *index.Tx) error { return tx.PutLocalCtime(fi, fsys.ChangeTime(st)) }); err != nil {
		t.Fatal(err)
	}
	send(t, a, b)
	b.pull(newSource(a))
	if got := b.mode("x"); permOf(got) != theirs.Permissions {
		t.Errorf("b has %v, and its entry %v", got, b.entry("x"))
	}
	syncAll(t, a, b)
	if ea, eb := a.entry("x"), b.entry("x"); !sameEntry(ea, theirs) || !sameEntry(eb, theirs) || a.mode("x") != b.mode("x") {
		t.Errorf("a: %v, %v; b: %v, %v", a.mode("x"), ea, b.mode("x"), eb)
	}
}
