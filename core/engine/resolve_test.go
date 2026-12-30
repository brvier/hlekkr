package engine

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

func conflictPair(t *testing.T) (a, b *tnode, copyName string) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a = newNode(t, "a", clock, Config{})
	b = newNode(t, "b", clock, Config{})
	a.write("dir/f.txt", "base")
	syncAll(t, a, b)
	a.write("dir/f.txt", "from a")
	b.write("dir/f.txt", "from b") // later: b wins
	a.scan()
	b.scan()
	syncAll(t, a, b)
	for name := range liveTree(a) {
		if IsConflictName(name) {
			copyName = name
		}
	}
	if copyName == "" {
		t.Fatal("no conflict copy")
	}
	return a, b, copyName
}

func TestResolveConflict(t *testing.T) {
	for _, tc := range []struct {
		keep    string
		want    map[string]string // expected live tree (besides the base dir)
		trashed []string
	}{
		{KeepOriginal, map[string]string{"dir/f.txt": "from b"}, []string{"from a"}},
		{KeepConflict, map[string]string{"dir/f.txt": "from a"}, []string{"from b"}},
		{KeepBoth, nil, nil},
	} {
		t.Run(tc.keep, func(t *testing.T) {
			a, b, copyName := conflictPair(t)
			kept, err := a.f.ResolveConflict(copyName, tc.keep)
			if err != nil {
				t.Fatal(err)
			}
			if !a.f.RescanNeeded() {
				t.Fatal("no rescan requested")
			}
			a.scan()
			syncAll(t, a, b)
			assertSame(t, a, b)
			tree := liveTree(b)
			for name := range tree {
				if IsConflictName(name) {
					t.Fatalf("conflict copy still there: %v", tree)
				}
			}
			if tc.keep == KeepBoth {
				if tree["dir/f.txt"] != "from b" || tree[kept] != "from a" || kept == "dir/f.txt" {
					t.Fatalf("both: kept %s, tree %v", kept, tree)
				}
				return
			}
			for name, content := range tc.want {
				if tree[name] != content {
					t.Fatalf("%s = %q, want %q (tree %v)", name, tree[name], content, tree)
				}
			}
			// Nothing deleted: what was discarded is in a's trash.
			for _, c := range tc.trashed {
				if !slices.Contains(trashContents(a), c) {
					t.Fatalf("%q not in the trash: %v", c, trashContents(a))
				}
			}
		})
	}
}

// TestSettledWhileEditedElsewhere: a conflict is settled by keeping the copy,
// while another device, away, goes on with the file. The two disagree again.
// The version that loses is what the copy holds, which the other device still
// has: the deletion of the copy, decided before, does not take it away, whether
// it comes with the rest or later. Once deleted after that, it is gone.
func TestSettledWhileEditedElsewhere(t *testing.T) {
	for _, c := range []struct {
		first string // the device that learns of the other's version first
		later bool   // the deletion of the copy comes once the conflict is settled
	}{{"a", false}, {"b", false}, {"b", true}} {
		t.Run(fmt.Sprintf("%s first, deletion later: %v", c.first, c.later), func(t *testing.T) {
			a, b, copyName := conflictPair(t)
			_, seq, err := b.db.RemoteState(a.id)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := a.f.ResolveConflict(copyName, KeepConflict); err != nil {
				t.Fatal(err)
			}
			a.scan()
			b.write("dir/f.txt", "from b, continued")
			b.scan()
			send(t, b, a)
			if c.first == "a" {
				a.pull(newSource(b))
			} else {
				changes, err := a.db.LocalSince(seq, 100)
				if err != nil {
					t.Fatal(err)
				}
				gone := slices.IndexFunc(changes, func(fi *pb.FileInfo) bool { return fi.Name == copyName })
				if gone < 1 || !changes[gone].Deleted || changes[gone-1].Name != "dir/f.txt" {
					t.Fatalf("changes of a: %v", changes)
				}
				if c.later { // as from a long scan
					changes = changes[:gone]
				}
				if _, err := b.f.ApplyRemote(a.id, index.NewBatch(a.db.IndexID(), &seq, changes)); err != nil {
					t.Fatal(err)
				}
				b.pull(newSource(a))
			}
			syncAll(t, a, b)
			settled(t, a, b)
			want := map[string]string{"dir": "<dir>", "dir/f.txt": "from b, continued", copyName: "from a"}
			if tree := liveTree(b); !maps.Equal(tree, want) {
				t.Fatalf("%v, want %v", tree, want)
			}
			b.remove(copyName)
			syncAll(t, a, b)
			settled(t, a, b)
			if len(conflictCopies(a)) != 0 {
				t.Fatalf("the copy comes back: %v", liveTree(a))
			}
		})
	}
}

// TestCrashWhileChoosing cuts the choice of a conflict copy before each of its
// changes to the disk. The content the user chose is in the folder afterwards,
// on every device: neither name was missing for a scan to spread it.
func TestCrashWhileChoosing(t *testing.T) {
	for _, fsKind := range filesystems {
		t.Run(fsKind.name, func(t *testing.T) {
			for cut := 1; ; cut++ {
				a, b, copyName := conflictPair(t)
				fsKind.setup(b.fs)
				chosen := b.read(copyName)
				b.fs.CrashAfter(cut)
				if !crashes(t, func() {
					if _, err := b.f.ResolveConflict(copyName, KeepConflict); err != nil {
						t.Fatal(err)
					}
				}) {
					if cut == 1 {
						t.Fatal("nothing to cut")
					}
					return
				}
				b.powerCut()
				if err := b.f.CleanReserved(); err != nil {
					t.Fatal(err)
				}
				syncAll(t, a, b)
				assertSame(t, a, b)
				if !slices.Contains(slices.Collect(maps.Values(liveTree(a))), chosen) {
					t.Fatalf("cut %d: the content chosen has left the folder: %v, trash %q", cut, liveTree(a), trashContents(b))
				}
			}
		})
	}
}

// TestChoiceBetweenWhatWasShown: a choice does not take away what the user
// saved since the last scan, which they had not seen when they chose.
func TestChoiceBetweenWhatWasShown(t *testing.T) {
	for _, keep := range []string{KeepOriginal, KeepConflict} {
		t.Run(keep, func(t *testing.T) {
			a, _, copyName := conflictPair(t)
			discarded := map[string]string{KeepOriginal: copyName, KeepConflict: "dir/f.txt"}[keep]
			a.write(discarded, "saved just now")
			before := liveTree(a)
			if _, err := a.f.ResolveConflict(copyName, keep); err == nil || !strings.Contains(err.Error(), discarded+" has just been changed") {
				t.Fatalf("the choice takes it away: %v", err)
			}
			if !maps.Equal(liveTree(a), before) || !a.f.RescanNeeded() {
				t.Fatalf("something moved: %v", liveTree(a))
			}
			a.scan()
			if _, err := a.f.ResolveConflict(copyName, keep); err != nil {
				t.Fatalf("once it is known: %v", err)
			}
		})
	}
	// Nothing is taken away: both stay, whatever they hold by now.
	a, _, copyName := conflictPair(t)
	a.write(copyName, "saved just now")
	if _, err := a.f.ResolveConflict(copyName, KeepBoth); err != nil {
		t.Fatal(err)
	}
}

func TestResolveConflictRejects(t *testing.T) {
	a, _, copyName := conflictPair(t)
	for _, name := range []string{"dir/f.txt", ".hlekkr/trash/x.conflict-ABCDEFG-20260101-000000", "../x", copyName + "x"} {
		if _, err := a.f.ResolveConflict(name, KeepOriginal); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if _, err := a.f.ResolveConflict(copyName, "neither"); err == nil {
		t.Error("unknown choice accepted")
	}
	if orig, plain, err := splitConflictName("a/b.tar.conflict-ABCDEFG-20260101-120000.gz"); err != nil ||
		orig != "a/b.tar.gz" || plain != "a/b.tar.ABCDEFG-20260101-120000.gz" {
		t.Fatalf("split: %s %s %v", orig, plain, err)
	}
}
