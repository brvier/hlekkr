package engine

import (
	"slices"
	"testing"
	"time"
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
