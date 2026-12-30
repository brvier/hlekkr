package engine

import (
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"hlekkr/core/fsys"
	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
)

// longNames are names that leave no room, or not much, for what a conflict
// copy adds to them.
var longNames = []string{
	strings.Repeat("n", 235) + ".txt",
	strings.Repeat("é", 120) + ".odt",
	strings.Repeat("語", 85),
	"M. " + strings.Repeat("Dupont écrit ", 17) + ".",
	"." + strings.Repeat("b", 254),
	strings.Repeat("a", 218) + ".txt", // has room for the name of a copy, but not for the second one of the same date
	strings.Repeat("a", 219) + ".txt",
}

// TestConflictNames: every name of a conflict copy can be given to a file,
// says what it is a copy of, and is the same on every device. Those of names
// that are not too long are the ones earlier versions give.
func TestConflictNames(t *testing.T) {
	n := newNode(t, "n", &testClock{t: time.Unix(1700000000, 0)}, Config{})
	loser := &pb.FileInfo{ModifiedBy: 0x1234567890abcdef, ModifiedNs: time.Date(2026, 1, 2, 3, 4, 5, 6, time.UTC).UnixNano()}
	author := identity.ShortString(loser.ModifiedBy)
	names := map[string]string{ // to that of its first copy
		"report.pdf":             "report.conflict-" + author + "-20260102-030405.pdf",
		"Makefile":               "Makefile.conflict-" + author + "-20260102-030405",
		".bashrc":                ".bashrc.conflict-" + author + "-20260102-030405",
		"dir/archive.tar.gz":     "dir/archive.tar.conflict-" + author + "-20260102-030405.gz",
		strings.Repeat("a", 222): strings.Repeat("a", 222) + ".conflict-" + author + "-20260102-030405",
	}
	for _, name := range longNames {
		names["dir/"+name] = ""
	}
	for name := range names {
		n.write(name, "text")
	}
	for name, first := range names {
		if copyName := ConflictName(name, loser); first != "" && copyName != first {
			t.Errorf("copy of %s: %s, want %s", name, copyName, first)
		}
		seen := map[string]bool{}
		for i := range maxCopyNames {
			copyName := conflictNameN(name, loser, i)
			if base := path.Base(copyName); len(base) > 255 || !utf8.ValidString(base) || !fsys.ValidName(copyName) {
				t.Fatalf("copy %d of %s: no file can be called %s (%d bytes)", i, name, copyName, len(base))
			}
			if path.Dir(copyName) != path.Dir(name) || seen[copyName] || !IsConflictName(copyName) {
				t.Fatalf("copy %d of %s: %s", i, name, copyName)
			}
			seen[copyName] = true
			if origin, err := n.f.conflictOrigin(copyName); err != nil || origin != name {
				t.Fatalf("%s is a copy of %q (%v), want %s", copyName, origin, err, name)
			}
		}
	}
}

// TestNamesThatOnlyLookLikeConflicts: a file of the user is no conflict
// because its name has the word.
func TestNamesThatOnlyLookLikeConflicts(t *testing.T) {
	n := newNode(t, "n", &testClock{t: time.Unix(1700000000, 0)}, Config{})
	for _, name := range []string{
		"src/merge.conflict-resolver.js", "notes.conflict-", "a.conflict-ABCDEFG-20261301-000000.txt",
		"a.conflict-ABCDEFG-20261201-000000-copy.txt", ".conflict-ABCDEFG-20261201-000000",
	} {
		n.write(name, "text")
		if IsConflictName(name) {
			t.Errorf("%s is taken for a conflict copy", name)
		}
	}
	n.scan()
	if st, err := n.f.Status(); err != nil || len(st.Conflicts) != 0 {
		t.Fatalf("conflicts: %v %v", st.Conflicts, err)
	}
}

func readDisk(t *testing.T, dir, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestConflictOnALongName: two devices settle a conflict on a file whose name
// leaves no room for the one of the copy, and the copy is known for what it
// is, even next to another file whose name starts the same.
func TestConflictOnALongName(t *testing.T) {
	a, da := onDisk(t, "a", Config{})
	b, db := onDisk(t, "b", Config{})
	b.clock = a.clock
	long := strings.Repeat("é", 118)
	names := []string{long + "1.txt", long + "2.txt"}
	for _, name := range names {
		makeAll(t, da, map[string]string{name: "from a: " + name})
		makeAll(t, db, map[string]string{name: "from b: " + name})
	}
	syncAll(t, a, b)
	for _, n := range []*tnode{a, b} {
		if errs := n.fileErrors(); len(errs) != 0 {
			t.Fatalf("errors: %v", errs)
		}
		st, err := n.f.Status()
		if err != nil || len(st.Conflicts) != 2 {
			t.Fatalf("conflicts: %q %v", st.Conflicts, err)
		}
	}
	st, _ := a.f.Status()
	for i, copyName := range st.Conflicts {
		info, err := a.f.Conflict(copyName)
		if err != nil || !info.OriginalExists {
			t.Fatalf("%s: %+v %v", copyName, info, err)
		}
		kept, lost := readDisk(t, da, info.Original), readDisk(t, da, copyName)
		if strings.TrimPrefix(kept, "from a: ") == kept {
			kept, lost = lost, kept
		}
		if kept != "from a: "+info.Original || lost != "from b: "+info.Original {
			t.Fatalf("%s has %q and its copy %q", info.Original, kept, lost)
		}
		// One is settled for the copy, the other for the file.
		keep, want := KeepConflict, readDisk(t, da, copyName)
		if i == 1 {
			keep, want = KeepOriginal, readDisk(t, da, info.Original)
		}
		if name, err := a.f.ResolveConflict(copyName, keep); err != nil || name != info.Original {
			t.Fatalf("resolved: %q %v", name, err)
		}
		if got := readDisk(t, da, info.Original); got != want {
			t.Fatalf("%s: %q, want %q", keep, got, want)
		}
	}
	syncAll(t, a, b)
	for _, name := range names {
		if readDisk(t, da, name) != readDisk(t, db, name) {
			t.Fatalf("%s differs", name)
		}
	}
	if st := b.status(); len(st.Conflicts) != 0 {
		t.Fatalf("conflicts left: %q", st.Conflicts)
	}
}
