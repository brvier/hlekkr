//go:build darwin || (linux && !android)

package fsys

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"
)

// TestDevice: what is on another filesystem is told from what is beside it,
// whichever way it was read.
func TestDevice(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "d"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "f"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	b, err := NewBasicFS(dir)
	if err != nil {
		t.Fatal(err)
	}
	root, err := b.Lstat(".")
	if err != nil || Device(root) == 0 {
		t.Fatalf("root: %v, %v", root, err)
	}
	list, err := b.ReadDir(".")
	if err != nil || len(list) != 2 {
		t.Fatalf("%v, %v", list, err)
	}
	for _, e := range list {
		st, err := b.Lstat(e.Name())
		if err != nil || Device(e) != Device(root) || Device(st) != Device(root) {
			t.Fatalf("%s: %d and %d, the root %d (%v)", e.Name(), Device(e), Device(st), Device(root), err)
		}
	}
	other, err := os.Lstat("/dev")
	if err != nil {
		t.Skip(err)
	}
	if Device(other) == Device(root) || Device(other) == 0 {
		t.Fatalf("/dev: %d, the root %d", Device(other), Device(root))
	}

	// A filesystem that does not say is on none.
	st, err := fs.Stat(fstest.MapFS{"f": {}}, "f")
	if err != nil || Device(st) != 0 {
		t.Fatalf("%d, %v", Device(st), err)
	}
}
