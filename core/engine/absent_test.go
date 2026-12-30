package engine

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"hlekkr/core/fsys"
)

// TestDiskGoneDuringScan: whatever the moment the disk is unmounted, or comes
// back, during a scan, nothing is recorded of the directory under it.
func TestDiskGoneDuringScan(t *testing.T) {
	for _, used := range []bool{false, true} {
		for _, away := range []int{1 << 30, 1, 5} { // operations before it is back
			t.Run(fmt.Sprintf("used=%v,away=%d", used, away), func(t *testing.T) {
				clock := &testClock{t: time.Unix(1700000000, 0)}
				n := newNode(t, "n", clock, Config{})
				for i := range 4 {
					n.write(fmt.Sprintf("dir%d/file.txt", i), "x")
					n.write(fmt.Sprintf("top%d.txt", i), "x")
				}
				n.scan()
				seq := n.db.Sequence()
				bare := bareMount(t, clock, used)
				failed, done := 0, false
				for at := 1; !done; at++ {
					count := 0
					view := &diskFS{FS: n.fs}
					view.before = func(string, string) {
						switch count++; count {
						case at:
							view.FS = bare
						case at + away:
							view.FS = n.fs
						}
					}
					n.through(view)
					_, err := n.f.Scan(context.Background())
					switch {
					case errors.Is(err, ErrRootMissing):
						failed++
						if st := n.status(); st.State != StateError || !st.RootMissing {
							t.Fatalf("disk gone at operation %d: status %+v", at, st)
						}
					case err != nil:
						t.Fatal(err)
					}
					list, err := n.db.LocalSince(seq, 100)
					if err != nil {
						t.Fatal(err)
					}
					for _, fi := range list {
						// A file seen under the disk, which came back before
						// the end, is one the next scan misses.
						if away == 1<<30 || fi.Name != "stray.txt" {
							t.Fatalf("disk gone at operation %d: recorded %v", at, fi)
						}
					}
					done = count < at
				}
				if failed == 0 {
					t.Fatal("no scan has seen the disk go")
				}
				// The disk is there again: the folder goes on.
				n.through(n.fs)
				n.scan()
				n.write("top0.txt", "changed")
				n.remove("top1.txt")
				if st := n.scan(); st.Changed != 1 || st.Deleted != 1 {
					t.Fatalf("scan: %+v", st)
				}
			})
		}
	}
}

// TestBackBeforeTheEndOfTheScan: a file missing from the listing of its
// directory, and there again when the scan ends, was not deleted.
func TestBackBeforeTheEndOfTheScan(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	n := newNode(t, "n", clock, Config{})
	n.write("doc.txt", "text")
	n.write("gone.txt", "text")
	n.write("dir/x", "x")
	n.scan()
	n.fs.Rename("doc.txt", "doc.tmp")
	n.remove("gone.txt")
	n.through(&diskFS{FS: n.fs, before: func(op, name string) {
		if op == "readdir" && name == "dir" { // the root was read before it
			n.fs.Rename("doc.tmp", "doc.txt")
		}
	}})
	if st := n.scan(); st.Deleted != 1 || !n.f.RescanNeeded() {
		t.Fatalf("scan: %+v", st)
	}
	if fi := n.entry("doc.txt"); fi.Deleted {
		t.Fatal("recorded as deleted")
	}
}

// TestCaseOfADirectoryChanged: where the filesystem does not tell the cases
// apart, the files of a directory renamed that way have left their names,
// which still lead to them.
func TestCaseOfADirectoryChanged(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
	a.fs.FoldCase()
	a.write("Dir/x.txt", "x")
	a.write("Other.txt", "o")
	syncAll(t, a, b)
	if err := a.fs.Rename("Dir", "dir"); err != nil {
		t.Fatal(err)
	}
	if err := a.fs.Rename("Other.txt", "other.txt"); err != nil {
		t.Fatal(err)
	}
	if st := a.scan(); st.Deleted != 3 || a.f.RescanNeeded() {
		t.Fatalf("scan: %+v", st)
	}
	b.restart(func(c *Config) { c.MassDeleteRatio = 2 })
	syncAll(t, a, b)
	assertSame(t, a, b)
}

// TestWrongAnswersOfTheDisk: a disk that fails when a missing file is looked
// for again does not make it deleted.
func TestWrongAnswersOfTheDisk(t *testing.T) {
	n := newNode(t, "n", &testClock{t: time.Unix(1700000000, 0)}, Config{})
	n.write("a.txt", "a")
	n.write("b.txt", "b")
	n.scan()
	n.remove("a.txt")
	n.failWhen(func(op, name string) error {
		if op == "lstat" && name == "a.txt" {
			return syscall.EIO
		}
		return nil
	})
	if st := n.scan(); st.Deleted != 0 {
		t.Fatalf("scan: %+v", st)
	}
	if errs := n.fileErrors(); len(errs) != 1 || errs[0].Name != "a.txt" {
		t.Fatalf("errors: %+v", errs)
	}
	n.through(n.fs)
	if st := n.scan(); st.Deleted != 1 {
		t.Fatalf("scan: %+v", st)
	}
}

// hidingFS is a storage that does not list some of the files it holds: on
// Android, those of the other applications once its permission is withdrawn.
type hidingFS struct {
	fsys.FS
	hidden func(base string) bool
}

func (h *hidingFS) ReadDir(name string) ([]fs.FileInfo, error) {
	entries, err := h.FS.ReadDir(name)
	return slices.DeleteFunc(entries, func(e fs.FileInfo) bool { return h.hidden(e.Name()) }), err
}

// TestFilesNotListed: a file that is there and that its directory does not
// list is not taken for a deleted one.
func TestFilesNotListed(t *testing.T) {
	for _, folds := range []bool{false, true} {
		t.Run(fmt.Sprintf("folds=%v", folds), func(t *testing.T) {
			n := newNode(t, "phone", &testClock{t: time.Unix(1700000000, 0)}, Config{})
			if folds {
				n.fs.FoldCase()
			}
			for _, name := range []string{"note.txt", "DCIM/one.jpg", "DCIM/two.jpg", "DCIM/album/three.jpg", "gone.txt"} {
				n.write(name, "content of "+name)
			}
			n.scan()
			view := &hidingFS{FS: n.fs, hidden: func(base string) bool { return strings.HasSuffix(base, ".jpg") }}
			n.through(view)
			n.remove("gone.txt")
			if st := n.scan(); st.Deleted != 1 || st.Changed != 0 {
				t.Fatalf("scan: %+v", st)
			}
			if n.f.RescanNeeded() {
				t.Fatal("scanned again for nothing")
			}
			errs := n.problems()
			if len(errs) != 2 || errs["DCIM/"] == "" || errs["DCIM/album/"] == "" {
				t.Fatalf("errors: %v", errs)
			}
			view.hidden = func(string) bool { return false }
			if st := n.scan(); st.Deleted+st.Changed != 0 || len(n.fileErrors()) != 0 {
				t.Fatalf("listed again: %+v, errors %v", st, n.problems())
			}
		})
	}
}
