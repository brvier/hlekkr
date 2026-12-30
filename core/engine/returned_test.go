package engine

import (
	"crypto/sha256"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

// history returns the entry of a file that held these contents one after
// the other, "-" being a deletion.
func history(contents string) *pb.FileInfo {
	var fi *pb.FileInfo
	for _, c := range strings.Fields(contents) {
		next := &pb.FileInfo{Name: "f", Type: pb.FileType_FILE, Deleted: c == "-"}
		if !next.Deleted {
			h := sha256.Sum256([]byte(c))
			next.Size = int64(len(c))
			next.Blocks = []*pb.BlockInfo{{Hash: h[:], Size: uint32(len(c))}}
		}
		next.Ancestors = ancestorsAfter(fi, next)
		fi = next
	}
	return fi
}

// TestNotSuperseded: which concurrent versions are left, those another one
// was made from being out. A version that came back to a content it had left
// is only out against one that went the same way back.
func TestNotSuperseded(t *testing.T) {
	cases := []struct {
		name     string
		versions []string
		kept     []int
	}{
		{"untouched twin", []string{"X", "X Y"}, []int{1}},
		{"untouched twin of a deleted file", []string{"X", "X -"}, []int{1}},
		{"earlier state, merged, that comes back", []string{"X Y", "X Y Z"}, []int{1}},
		{"edit, merged, that comes back after its deletion", []string{"X Y", "X Y -"}, []int{1}},
		{"through a third one", []string{"X", "X Y", "Y Z"}, []int{2}},
		{"both changed", []string{"X Y", "X Z"}, []int{0, 1}},
		{"changed and deleted", []string{"X Y", "X -"}, []int{0, 1}},
		{"opposite changes", []string{"X Y", "Y X"}, []int{0, 1}},

		{"a change undone, and another change", []string{"X Y X", "X Y Z"}, []int{0, 1}},
		{"a change undone, and a deletion", []string{"X Y X", "X Y -"}, []int{0, 1}},
		{"a change undone, and the same change", []string{"X Y X", "X Y"}, []int{0, 1}},
		{"a change undone, and the untouched twin of the change", []string{"X Y X", "Y"}, []int{0}},
		{"restored, and an earlier deletion", []string{"X - X", "X -"}, []int{0, 1}},
		{"restored to an earlier state, and a deletion", []string{"X Y - X", "X Y -"}, []int{0, 1}},
		{"another way back", []string{"X Y X", "X W X Z"}, []int{0, 1}},
		{"nothing is made from a return by way of a third one", []string{"X Y X", "X W", "Y"}, []int{0, 1}},

		{"changed after the return", []string{"X Y X", "X Y X Z"}, []int{1}},
		{"deleted after the return", []string{"X Y X", "X Y X -"}, []int{1}},
		{"deleted after the restoration", []string{"X - X", "X - X -"}, []int{1}},
		{"restored twice", []string{"X - X - X", "X - X -"}, []int{0, 1}},
	}
	for _, c := range cases {
		for _, reversed := range []bool{false, true} {
			var cands []candidate
			for _, v := range c.versions {
				cands = append(cands, candidate{fi: history(v)})
			}
			all := slices.Clone(cands)
			if reversed {
				slices.Reverse(cands)
			}
			var kept []int
			for _, k := range notSuperseded(cands) {
				kept = append(kept, slices.IndexFunc(all, func(a candidate) bool { return a.fi == k.fi }))
			}
			slices.Sort(kept)
			if !slices.Equal(kept, c.kept) {
				t.Errorf("%s: %q leaves %v, want %v", c.name, c.versions, kept, c.kept)
			}
		}
	}
}

// TestReturnToAnEarlierContent: a file put back on purpose as it was, while
// another device changed it or deleted it, is not taken for the old copy of
// the other version: it wins by its date, or against a deletion, and what it
// wins over is kept.
func TestReturnToAnEarlierContent(t *testing.T) {
	cases := []struct {
		name   string
		b      func(b *tnode) // what b does, offline, after a
		a      func(a *tnode)
		copies []string
	}{
		{"against a change", func(b *tnode) { b.write("f.txt", "version 1") },
			func(a *tnode) { a.write("f.txt", "version 3") }, []string{"version 3"}},
		{"against a deletion", func(b *tnode) { b.write("f.txt", "version 1") },
			func(a *tnode) { a.fs.Remove("f.txt") }, nil},
		{"restored, against an earlier deletion", func(b *tnode) {
			b.fs.Remove("f.txt")
			b.scan()
			b.write("f.txt", "version 1")
		}, func(a *tnode) { a.fs.Remove("f.txt") }, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			clock := &testClock{t: time.Unix(1700000000, 0)}
			a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
			a.write("f.txt", "version 1")
			syncAll(t, a, b)
			a.write("f.txt", "version 2")
			syncAll(t, a, b)
			c.a(a)
			a.scan()
			clock.t = clock.t.Add(time.Hour)
			c.b(b)
			b.scan()
			syncAll(t, a, b)
			assertSame(t, a, b)
			if got := a.read("f.txt"); got != "version 1" {
				t.Fatalf("f.txt is %q", got)
			}
			var copies []string
			for _, name := range conflictCopies(a) {
				copies = append(copies, a.read(name))
			}
			if !slices.Equal(copies, c.copies) {
				t.Fatalf("conflict copies %q, want %q", copies, c.copies)
			}
		})
	}
}

// TestReturnMergedWithAnUntouchedCopy: a file deleted, then put back with its
// date, meets the copy that another device never touched, and the deletion
// that a third one made of its own. The two copies hold the same, and either
// may give the merged entry: that the file was put back on purpose is not
// forgotten, and the earlier deletion does not take it away.
func TestReturnMergedWithAnUntouchedCopy(t *testing.T) {
	for _, first := range []string{"a", "b"} { // the author with the highest identifier wins
		for _, change := range []string{"", "version 2"} {
			t.Run(fmt.Sprintf("put back by %s, the third one has %q", first, change), func(t *testing.T) {
				clock := &testClock{t: time.Unix(1700000000, 0)}
				alone := Config{MassDeleteRatio: 2} // the only file may go
				nodes := map[string]*tnode{"a": newNode(t, "a", clock, alone), "b": newNode(t, "b", clock, alone)}
				back, untouched, third := nodes[first], nodes[map[string]string{"a": "b", "b": "a"}[first]], newNode(t, "c", clock, alone)
				twins(t, clock, map[string]string{"f.txt": "version 1"}, back, untouched, third)
				date := clock.now()

				clock.tick()
				third.fs.Remove("f.txt")
				if change != "" {
					third.write("f.txt", change)
				}
				third.scan()
				back.fs.Remove("f.txt")
				back.scan()
				if err := back.fs.WriteFile("f.txt", []byte("version 1"), date); err != nil {
					t.Fatal(err)
				}
				back.scan()

				src := newSource(back, untouched, third)
				send(t, untouched, back)
				back.pull(src)
				send(t, third, back)
				back.pull(src)
				syncAll(t, back, untouched, third)
				assertSame(t, back, untouched)
				assertSame(t, back, third)
				held := slices.Collect(maps.Values(liveTree(third)))
				if !slices.Contains(held, "version 1") || change != "" && third.read("f.txt") != change {
					t.Fatalf("what was put back is gone: %v, trash %v", liveTree(third), trashContents(back))
				}
			})
		}
	}
}

// TestDeletedAgainAfterItsReturn: a file restored, merged by another device,
// then deleted again stays deleted when the merged version comes back.
func TestDeletedAgainAfterItsReturn(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	alone := Config{MassDeleteRatio: 2} // the only file may go
	a, b := newNode(t, "a", clock, alone), newNode(t, "b", clock, alone)
	b.write("x", "content")
	syncAll(t, a, b)
	a.fs.Remove("x")
	a.scan()
	b.fs.Remove("x")
	b.scan()
	b.write("x", "content")
	b.scan()
	send(t, b, a)
	a.pull(newSource(b))
	if a.read("x") != "content" {
		t.Fatal("a: the restored file must win over its deletion")
	}
	clock.tick()
	b.fs.Remove("x")
	b.scan()
	syncAll(t, a, b)
	assertSame(t, a, b)
	if a.exists("x") || len(conflictCopies(a)) != 0 {
		t.Fatalf("a: %v", liveTree(a))
	}
}

// TestEqualVersionsOfOtherRules: a device that decides by the rules of an
// earlier version kept the other side of a conflict under the same merged
// version, and never sees a reason to change it. The one that holds the
// winner gives it a version of its own: the other follows, and what it held
// is a conflict copy everywhere.
func TestEqualVersionsOfOtherRules(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
	a.write("f.txt", "version 1")
	syncAll(t, a, b)
	a.write("f.txt", "version 2")
	syncAll(t, a, b)
	b.write("f.txt", "version 3")
	b.scan()
	theirs, _ := b.db.Local("f.txt")
	a.write("f.txt", "version 1")
	a.scan()
	ours, _ := a.db.Local("f.txt")

	// Each hears of the other's version and settles the conflict: a by the
	// date, b by taking its own version for the later one.
	src := newSource(a, b)
	send(t, b, a)
	a.pull(src)
	a.scan()
	theirs.Version = index.Merge(ours.Version, theirs.Version)
	if err := b.db.Update(func(tx *index.Tx) error { return tx.PutLocal(theirs) }); err != nil {
		t.Fatal(err)
	}
	if ours, _ = a.db.Local("f.txt"); !index.VectorEqual(ours.Version, theirs.Version) || sameContent(ours, theirs) {
		t.Fatalf("a holds %v, b %v", ours, theirs)
	}
	send(t, b, a)
	for range 3 {
		a.pull(src)
		a.scan()
	}
	last, _ := a.db.Local("f.txt")
	if index.Compare(last.Version, theirs.Version) != index.Greater {
		t.Fatalf("a's version %v does not replace %v", last.Version, theirs.Version)
	}
	if st, _ := a.f.Status(); st.NeedFiles != 0 {
		t.Fatalf("a still needs %d files", st.NeedFiles)
	}
	syncAll(t, a, b)
	assertSame(t, a, b)
	copies := conflictCopies(a)
	if len(copies) != 1 || a.read("f.txt") != "version 1" || a.read(copies[0]) != "version 3" {
		t.Fatalf("a: %v", liveTree(a))
	}
	if n := fmt.Sprint(trashContents(b)); !strings.Contains(n, "version 3") {
		t.Fatalf("b's trash: %s", n)
	}
}
