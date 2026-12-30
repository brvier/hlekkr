//go:build darwin

package engine

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/text/unicode/norm"

	"hlekkr/core/fsys"
)

// TestDecomposedNames: an accented name that an application on a Mac wrote
// decomposed goes to the others composed, comes back changed, and is
// deleted, all of it on the one file of the Mac's disk
// (docs/DECISIONS.md D67).
func TestDecomposedNames(t *testing.T) {
	root := t.TempDir()
	disk, err := fsys.NewBasicFS(root)
	if err != nil {
		t.Fatal(err)
	}
	clock := &testClock{t: time.Unix(1700000000, 0)}
	mac := newNode(t, "mac", clock, Config{})
	mac.newIndex() // the one it has knows another directory
	mac.f = New(Config{ID: "f", MaxBlockParallelism: 1}, disk, mac.db, mac.id, clock.now,
		func(e Event) { mac.events = append(mac.events, e) })
	if err := mac.f.Init(); err != nil {
		t.Fatal(err)
	}
	other := newNode(t, "other", clock, Config{})
	// Enough beside it for the deletion of one file not to be a massive one.
	for _, beside := range []string{"a.txt", "b.txt", "c.txt", "d.txt"} {
		other.write(beside, beside)
	}

	const dir, name = "Été", "Été/Reçu à garder.txt"
	onDisk := filepath.Join(root, norm.NFD.String(name))
	if onDisk == filepath.Join(root, name) {
		t.Fatal("the name has no decomposed form")
	}
	if err := os.Mkdir(filepath.Dir(onDisk), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(onDisk, []byte("one"), 0o644); err != nil {
		t.Fatal(err)
	}
	if same, err := os.Lstat(filepath.Join(root, name)); err != nil || same.Size() != 3 {
		t.Skip("this disk tells the two forms of a name apart")
	}

	syncAll(t, mac, other)
	if st, err := mac.f.Status(); err != nil || len(st.Errors) != 0 {
		t.Fatalf("errors: %v, %v", st.Errors, err)
	}
	if got := other.read(name); got != "one" {
		t.Fatalf("other: %q", got)
	}
	if st := mac.scan(); st.Changed != 0 || st.Deleted != 0 {
		t.Fatalf("a second scan sees changes: %+v", st)
	}

	// Changed elsewhere: the same file, not a second one beside it.
	other.write(name, "two, longer")
	syncAll(t, mac, other)
	if b, err := os.ReadFile(onDisk); err != nil || string(b) != "two, longer" {
		t.Fatalf("on the Mac: %q, %v", b, err)
	}
	if entries, err := os.ReadDir(filepath.Join(root, dir)); err != nil || len(entries) != 1 {
		t.Fatalf("on the Mac: %v, %v", entries, err)
	}

	// Deleted on the Mac.
	if err := os.Remove(onDisk); err != nil {
		t.Fatal(err)
	}
	syncAll(t, mac, other)
	if other.exists(name) {
		t.Fatal("the deletion did not reach the other device")
	}
}
