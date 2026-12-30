package engine

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"hlekkr/core/fsys"
)

// onDisk has the folder of n on a real filesystem, and returns its root.
func (n *tnode) onDisk() string {
	n.t.Helper()
	root := n.t.TempDir()
	disk, err := fsys.NewBasicFS(root)
	if err != nil {
		n.t.Fatal(err)
	}
	cfg := n.f.Config()
	n.newIndex()
	n.f = New(cfg, disk, n.db, n.id, n.clock.now, func(e Event) { n.events = append(n.events, e) })
	if err := n.f.Init(); err != nil {
		n.t.Fatal(err)
	}
	return root
}

// below lists what a directory of a real disk holds, the reserved directory
// left out.
func below(t *testing.T, root string) (names []string) {
	t.Helper()
	err := filepath.WalkDir(root, func(path string, _ os.DirEntry, err error) error {
		if name := strings.TrimPrefix(path, root+"/"); path != root && !isReserved(name) {
			names = append(names, name)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return names
}

func fileErrors(n *tnode) (out []string) {
	for _, e := range n.events {
		if e.Type == EventFileError {
			out = append(out, e.Name+": "+e.Message)
		}
	}
	return out
}

// TestReplacedOnDisk: a directory that holds others becomes a file or a link,
// then a directory again. It takes one pull each time, which leaves nothing to
// do and nothing for the next scan to find.
func TestReplacedOnDisk(t *testing.T) {
	for _, kind := range []string{"file", "link"} {
		t.Run(kind, func(t *testing.T) {
			clock := &testClock{t: time.Unix(1700000000, 0)}
			a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
			root := b.onDisk()
			directory := func() {
				a.write("x/1.txt", "one")
				a.write("x/sub/2.txt", "two")
			}
			other := func() { a.write("x", "a file") }
			if kind == "link" {
				other = func() { clock.tick(); a.fs.Symlink("target", "x") }
			}
			for step, change := range []func(){directory, other, directory, other} {
				a.fs.RemoveAll("x")
				change()
				a.scan()
				send(t, a, b)
				st := b.pull(newSource(a))
				if s, err := b.f.Status(); err != nil || st.Failed+st.Deferred != 0 || len(s.Errors) != 0 || s.NeedFiles+s.NeedDeletions != 0 {
					t.Fatalf("step %d: pull %+v, errors %v, %v", step, st, s.Errors, err)
				}
				if st := b.scan(); st.Changed+st.Deleted != 0 {
					t.Fatalf("step %d: the scan finds %+v", step, st)
				}
				want := []string{"x"}
				if step%2 == 0 {
					want = []string{"x", "x/1.txt", "x/sub", "x/sub/2.txt"}
				}
				if got := below(t, root); !slices.Equal(got, want) {
					t.Fatalf("step %d: %v", step, got)
				}
			}
			if told := fileErrors(b); len(told) != 0 {
				t.Fatalf("errors told: %v", told)
			}
		})
	}
}

// TestBelowWhatWaits: a directory takes the place of a file, or of a link,
// that the user has just changed: it waits for a scan. What it holds waits
// with it, and is no error.
func TestBelowWhatWaits(t *testing.T) {
	for _, kind := range []string{"file", "link"} {
		t.Run(kind, func(t *testing.T) {
			clock := &testClock{t: time.Unix(1700000000, 0)}
			a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
			root := b.onDisk()
			if kind == "link" {
				a.fs.Symlink("target", "x")
			} else {
				a.write("x", "a file")
			}
			a.scan()
			send(t, a, b)
			b.pull(newSource(a))

			a.fs.RemoveAll("x")
			a.write("x/1.txt", "one")
			a.write("x/sub/2.txt", "two")
			a.scan()
			send(t, a, b)
			x := filepath.Join(root, "x")
			os.Remove(x)
			var err error
			if kind == "link" {
				err = os.Symlink("another target", x)
			} else {
				err = os.WriteFile(x, []byte("changed here"), 0o644)
			}
			if err != nil {
				t.Fatal(err)
			}
			if st := b.pull(newSource(a)); st.Failed != 0 || st.Deferred != 4 {
				t.Fatalf("pull %+v: %v", st, fileErrors(b))
			}
			b.scan()
			st := b.pull(newSource(a))
			if s, err := b.f.Status(); err != nil || st.Failed+st.Deferred != 0 || len(s.Errors) != 0 || s.NeedFiles+s.NeedDeletions != 0 {
				t.Fatalf("pull %+v, errors %v, %v", st, s.Errors, err)
			}
			got := below(t, root)
			copies := slices.DeleteFunc(slices.Clone(got), func(name string) bool { return !IsConflictName(name) })
			if len(got) != 5 || len(copies) != 1 {
				t.Fatalf("b: %v", got)
			}
			if told := fileErrors(b); len(told) != 0 {
				t.Fatalf("errors told: %v", told)
			}
		})
	}
}

// TestBelowWhatIsNoDirectory: a device that only sends goes on writing in a
// directory that is a file here, or a link. Nothing can be put there: the
// error says what is in the way, and nothing is received for nothing.
func TestBelowWhatIsNoDirectory(t *testing.T) {
	for _, kind := range []string{"file", "link"} {
		t.Run(kind, func(t *testing.T) {
			clock := &testClock{t: time.Unix(1700000000, 0)}
			a, b := newNode(t, "a", clock, Config{Type: SendOnly}), newNode(t, "b", clock, Config{})
			root := b.onDisk()
			a.write("x/1.txt", "one")
			a.scan()
			send(t, a, b)
			b.pull(newSource(a))
			x := filepath.Join(root, "x")
			os.RemoveAll(x)
			var err error
			if kind == "link" {
				err = os.Symlink("target", x)
			} else {
				err = os.WriteFile(x, []byte("a file"), 0o644)
			}
			if err != nil {
				t.Fatal(err)
			}
			b.scan()
			a.write("x/2.txt", "two")
			a.write("x/sub/3.txt", "three")
			a.scan()
			send(t, a, b)
			src := newSource(a)
			b.pull(src)
			s, err := b.f.Status()
			if err != nil || len(s.Errors) == 0 || src.calls != 0 {
				t.Fatalf("errors %v, %d blocks asked, %v", s.Errors, src.calls, err)
			}
			for _, e := range s.Errors {
				if !strings.Contains(e.Message, "parent x is not a directory") {
					t.Errorf("%s: %s", e.Name, e.Message)
				}
			}
			if err := os.Remove(x); err != nil {
				t.Fatal(err)
			}
			b.scan()
			b.pull(src)
			b.scan()
			b.pull(src)
			if s, err := b.f.Status(); err != nil || len(s.Errors) != 0 || s.NeedFiles != 0 {
				t.Fatalf("once the way is clear: errors %v, %d needed, %v", s.Errors, s.NeedFiles, err)
			}
			if got := fmt.Sprint(below(t, root)); got != "[x x/2.txt x/sub x/sub/3.txt]" {
				t.Fatalf("b: %v", got)
			}
		})
	}
}
