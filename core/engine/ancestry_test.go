package engine

import (
	"bytes"
	"slices"
	"strings"
	"testing"
	"time"

	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

// twins gives every node the same files with the same dates, as another
// tool would have copied them, and lets each node index its own copy: the
// state of a folder that existed on both sides before it was shared.
func twins(t *testing.T, clock *testClock, files map[string]string, nodes ...*tnode) {
	t.Helper()
	clock.tick()
	for _, n := range nodes {
		for name, content := range files {
			if err := n.fs.WriteFile(name, []byte(content), clock.now()); err != nil {
				t.Fatal(err)
			}
		}
		n.scan()
	}
}

func conflictCopies(n *tnode) []string {
	var out []string
	for name := range liveTree(n) {
		if IsConflictName(name) {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

func noConflictCopy(t *testing.T, nodes ...*tnode) {
	t.Helper()
	for _, n := range nodes {
		if c := conflictCopies(n); len(c) > 0 {
			t.Fatalf("%s: conflict copies %v", n.fs.Root(), c)
		}
	}
}

// TestTwinChangedBeforeFirstExchange: two devices start with the same
// folder; one changes, deletes and replaces entries before they have
// exchanged anything. The other holds exactly what these changes were made
// from: it takes them, with no conflict copy and no file coming back. Seen
// on 2026-12-10: 210 conflict copies of older states and a deleted file
// back, in a folder edited on one device only.
func TestTwinChangedBeforeFirstExchange(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a := newNode(t, "a", clock, Config{})
	b := newNode(t, "b", clock, Config{})
	twins(t, clock, map[string]string{
		"edited.txt": "old", "deleted.txt": "gone on b", "kept.txt": "same",
		"dir/inside.txt": "inside", "replaced": "a file, then a directory",
	}, a, b)
	for _, n := range []*tnode{a, b} {
		if err := n.fs.Symlink("kept.txt", "link"); err != nil {
			t.Fatal(err)
		}
		n.scan()
	}

	b.write("edited.txt", "new")
	for _, name := range []string{"deleted.txt", "dir", "link", "replaced"} {
		if err := b.fs.RemoveAll(name); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.fs.Symlink("edited.txt", "link"); err != nil {
		t.Fatal(err)
	}
	b.write("replaced/now.txt", "a directory")
	b.scan()
	want := liveTree(b)

	syncAll(t, a, b)
	noConflictCopy(t, a, b)
	assertSame(t, a, b)
	if got := liveTree(a); len(got) != len(want) || got["edited.txt"] != "new" || got["link"] != "-> edited.txt" || got["replaced/now.txt"] != "a directory" {
		t.Fatalf("a: %v, want %v", got, want)
	}
	// What a held is in its trash, not lost.
	trash := trashContents(a)
	for _, content := range []string{"old", "gone on b", "inside", "a file, then a directory"} {
		if !slices.Contains(trash, content) {
			t.Fatalf("a's trash lacks %q: %v", content, trash)
		}
	}
	la, _ := a.db.Local("edited.txt")
	lb, _ := b.db.Local("edited.txt")
	if !sameEntry(la, lb) || !index.VectorEqual(la.Version, lb.Version) ||
		index.Get(la.Version, a.counter()) == 0 || index.Get(la.Version, b.counter()) == 0 {
		t.Fatalf("entries: a %v, b %v", la, lb)
	}
}

// TestTwinChangedAfterOneSidedMerge: one device has already merged the two
// copies when the other, which has not heard of it yet, changes the file.
func TestTwinChangedAfterOneSidedMerge(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a := newNode(t, "a", clock, Config{})
	b := newNode(t, "b", clock, Config{})
	twins(t, clock, map[string]string{"edited.txt": "old", "deleted.txt": "gone on b"}, a, b)
	send(t, b, a)
	a.pull(newSource(b))

	b.write("edited.txt", "new")
	if err := b.fs.Remove("deleted.txt"); err != nil {
		t.Fatal(err)
	}
	syncAll(t, a, b)
	noConflictCopy(t, a, b)
	assertSame(t, a, b)
	if a.read("edited.txt") != "new" || a.exists("deleted.txt") {
		t.Fatalf("a: %v", liveTree(a))
	}
}

// TestTwinChangedSeveralTimes: the file changes again and again on one
// device while the other is behind (a journal that grows). What comes back
// from the other, an earlier state under a merged version, is one of the
// states the latest was made from.
func TestTwinChangedSeveralTimes(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a := newNode(t, "a", clock, Config{})
	b := newNode(t, "b", clock, Config{})
	twins(t, clock, map[string]string{"journal": "1"}, a, b)
	b.write("journal", "12")
	b.scan()
	b.write("journal", "123")
	b.scan()
	send(t, b, a)
	a.pull(newSource(b))
	if a.read("journal") != "123" {
		t.Fatalf("a: %v", liveTree(a))
	}
	b.write("journal", "1234")
	b.scan()
	b.write("journal", "12345")
	syncAll(t, a, b)
	noConflictCopy(t, a, b)
	assertSame(t, a, b)
	if a.read("journal") != "12345" {
		t.Fatalf("a: %v", liveTree(a))
	}
}

// TestStaleTwinTouchedLaterDoesNotWin: the untouched copy has the newer
// date (a tool rewrote it as it was). The date decides between two
// changes, not between a change and what it was made from.
func TestStaleTwinTouchedLaterDoesNotWin(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a := newNode(t, "a", clock, Config{})
	b := newNode(t, "b", clock, Config{})
	twins(t, clock, map[string]string{"f.txt": "old"}, a, b)
	b.write("f.txt", "new")
	b.scan()
	clock.tick()
	if err := a.fs.Chtimes("f.txt", clock.now()); err != nil {
		t.Fatal(err)
	}
	syncAll(t, a, b)
	noConflictCopy(t, a, b)
	if a.read("f.txt") != "new" || b.read("f.txt") != "new" {
		t.Fatalf("a %q, b %q", a.read("f.txt"), b.read("f.txt"))
	}
}

// TestBothTwinsChangedConflict: both devices changed their copy. Each was
// made from the same content, neither from the other: a conflict, as ever.
func TestBothTwinsChangedConflict(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a := newNode(t, "a", clock, Config{})
	b := newNode(t, "b", clock, Config{})
	twins(t, clock, map[string]string{"f.txt": "common"}, a, b)
	a.write("f.txt", "from a")
	b.write("f.txt", "from b")
	syncAll(t, a, b)
	assertSame(t, a, b)
	copies := conflictCopies(a)
	if len(copies) != 1 || a.read("f.txt") != "from b" || a.read(copies[0]) != "from a" {
		t.Fatalf("a: %v", liveTree(a))
	}
}

// TestDifferentTwinsConflict: the two copies already differed. Nothing
// tells which was made from which.
func TestDifferentTwinsConflict(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a := newNode(t, "a", clock, Config{})
	b := newNode(t, "b", clock, Config{})
	a.write("f.txt", "a's own")
	b.write("f.txt", "b's own")
	syncAll(t, a, b)
	assertSame(t, a, b)
	if copies := conflictCopies(a); len(copies) != 1 || a.read("f.txt") != "b's own" || a.read(copies[0]) != "a's own" {
		t.Fatalf("a: %v", liveTree(a))
	}
}

// TestOppositeChangesConflict: each device made the change the other
// undid. Each version was made from the content of the other: nothing
// tells which came last, both are kept.
func TestOppositeChangesConflict(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a := newNode(t, "a", clock, Config{})
	b := newNode(t, "b", clock, Config{})
	a.write("f.txt", "one")
	b.write("f.txt", "two")
	a.scan()
	b.scan()
	a.write("f.txt", "two")
	b.write("f.txt", "one")
	syncAll(t, a, b)
	assertSame(t, a, b)
	if copies := conflictCopies(a); len(copies) != 1 || a.read("f.txt") != "one" || a.read(copies[0]) != "two" {
		t.Fatalf("a: %v", liveTree(a))
	}
}

// TestAncestorsOfAnEntry: a new file has none; each change adds what the
// file held before; a change of date alone adds nothing; the list keeps
// where it began and the latest states.
func TestAncestorsOfAnEntry(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a := newNode(t, "a", clock, Config{})
	entry := func() *pb.FileInfo {
		t.Helper()
		a.scan()
		fi, err := a.db.Local("f.txt")
		if err != nil || fi == nil {
			t.Fatalf("entry: %v, %v", fi, err)
		}
		return fi
	}
	a.write("f.txt", "state 0")
	first := entry()
	if len(first.Ancestors) != 0 || len(ContentDigest(first)) != 32 {
		t.Fatalf("new file: ancestors %x, digest %x", first.Ancestors, ContentDigest(first))
	}
	clock.tick()
	if err := a.fs.Chtimes("f.txt", clock.now()); err != nil {
		t.Fatal(err)
	}
	if touched := entry(); len(touched.Ancestors) != 0 || !bytes.Equal(ContentDigest(touched), ContentDigest(first)) {
		t.Fatalf("date changed: ancestors %x", touched.Ancestors)
	}

	digests := [][]byte{ContentDigest(first)}
	var last *pb.FileInfo
	for i := 1; i <= 2*MaxAncestors; i++ {
		a.write("f.txt", "state "+strings.Repeat("+", i))
		last = entry()
		digests = append(digests, ContentDigest(last))
	}
	n := len(digests)
	want := append([][]byte{digests[0]}, digests[n-MaxAncestors:n-1]...)
	if !slices.EqualFunc(last.Ancestors, want, bytes.Equal) {
		t.Fatalf("ancestors after %d changes: %d digests, want the first and the %d before the last", n-1, len(last.Ancestors), MaxAncestors-1)
	}

	if err := a.fs.Remove("f.txt"); err != nil {
		t.Fatal(err)
	}
	gone := entry()
	if !gone.Deleted || ContentDigest(gone) != nil || !bytes.Equal(gone.Ancestors[len(gone.Ancestors)-1], digests[n-1]) {
		t.Fatalf("deleted: %v", gone)
	}
	a.write("f.txt", "back")
	if back := entry(); !slices.EqualFunc(back.Ancestors, gone.Ancestors, bytes.Equal) {
		t.Fatalf("created again: ancestors %x, want those of the deletion", back.Ancestors)
	}
}

// TestContentDigest: the digest tells contents apart and nothing else.
func TestContentDigest(t *testing.T) {
	block := func(b byte, size uint32) *pb.BlockInfo {
		return &pb.BlockInfo{Hash: bytes.Repeat([]byte{b}, 32), Size: size}
	}
	file := &pb.FileInfo{Name: "a", Type: pb.FileType_FILE, Size: 5, Blocks: []*pb.BlockInfo{block(1, 5)}}
	same := &pb.FileInfo{Name: "b", Type: pb.FileType_FILE, Size: 5, Blocks: []*pb.BlockInfo{block(1, 5)},
		ModifiedNs: 7, Permissions: 0o600, ModifiedBy: 3, Sequence: 9, Ancestors: [][]byte{{1}},
		Version: &pb.Vector{Counters: []*pb.Counter{{Id: 1, Value: 2}}}}
	if !bytes.Equal(ContentDigest(file), ContentDigest(same)) {
		t.Fatal("name, date, permissions, author, version or ancestors change the digest")
	}
	others := map[string]*pb.FileInfo{
		"other block": {Type: pb.FileType_FILE, Size: 5, Blocks: []*pb.BlockInfo{block(2, 5)}},
		"other size":  {Type: pb.FileType_FILE, Size: 4, Blocks: []*pb.BlockInfo{block(1, 4)}},
		"two blocks":  {Type: pb.FileType_FILE, Size: 5, Blocks: []*pb.BlockInfo{block(1, 3), block(1, 2)}},
		"empty file":  {Type: pb.FileType_FILE},
		"directory":   {Type: pb.FileType_DIRECTORY},
		"link":        {Type: pb.FileType_SYMLINK, SymlinkTarget: "a"},
		"other link":  {Type: pb.FileType_SYMLINK, SymlinkTarget: "b"},
	}
	seen := map[string]string{string(ContentDigest(file)): "file"}
	for what, fi := range others {
		d := string(ContentDigest(fi))
		if prev, dup := seen[d]; dup {
			t.Fatalf("%s and %s have the same digest", what, prev)
		}
		seen[d] = what
	}
	if ContentDigest(&pb.FileInfo{Type: pb.FileType_FILE, Deleted: true}) != nil || ContentDigest(nil) != nil {
		t.Fatal("a deleted entry has a digest")
	}
}

// TestValidateRemoteAncestors: ancestors are 32-byte digests, in bounded
// number.
func TestValidateRemoteAncestors(t *testing.T) {
	entry := func(ancestors ...[]byte) *pb.FileInfo {
		return &pb.FileInfo{Name: "f", Type: pb.FileType_FILE, Ancestors: ancestors,
			Version: &pb.Vector{Counters: []*pb.Counter{{Id: 1, Value: 1}}}}
	}
	digest := bytes.Repeat([]byte{1}, 32)
	if err := ValidateRemote(entry(digest, digest)); err != nil {
		t.Fatal(err)
	}
	if ValidateRemote(entry(digest[:31])) == nil {
		t.Fatal("short digest accepted")
	}
	many := make([][]byte, maxAncestorsAccepted+1)
	for i := range many {
		many[i] = digest
	}
	if ValidateRemote(entry(many...)) == nil {
		t.Fatal("too many ancestors accepted")
	}
}

// TestDeletionAfterEditBeatsItsReturn: a deletes a file that b, unaware,
// edits: the edit wins on a, under a merged version. Meanwhile b deletes
// what it had edited. The edit that comes back from a is what b's deletion
// was made from: the file stays deleted, everywhere. Before D62 it came
// back, as an edit concurrent with a deletion.
func TestDeletionAfterEditBeatsItsReturn(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	alone := Config{MassDeleteRatio: 2} // the only file may go
	a := newNode(t, "a", clock, alone)
	b := newNode(t, "b", clock, alone)
	c := newNode(t, "c", clock, alone)
	b.write("x", "base")
	syncAll(t, a, b, c)
	src := newSource(a, b, c)

	a.fs.UserDo(func() error { return a.fs.Remove("x") })
	clock.tick()
	a.scan()
	send(t, a, c)
	c.pull(src)

	b.write("x", "edited")
	b.scan()
	send(t, b, a)
	a.pull(src)
	if a.read("x") != "edited" {
		t.Fatal("a: the edit must win over its deletion")
	}

	clock.tick()
	b.fs.UserDo(func() error { return b.fs.Remove("x") })
	b.scan()
	send(t, b, c)
	c.pull(src)

	syncAll(t, a, b, c)
	assertSame(t, a, b)
	assertSame(t, a, c)
	if a.exists("x") || len(conflictCopies(a)) != 0 {
		t.Fatalf("a: %v", liveTree(a))
	}
}
