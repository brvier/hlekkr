package engine

import (
	"maps"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"hlekkr/core/brand"
)

func errorNames(t *testing.T, n *tnode) []string {
	t.Helper()
	status, err := n.f.Status()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range status.Errors {
		if !strings.Contains(e.Message, "case-insensitive") {
			t.Fatalf("%s: unexpected error: %+v", e.Name, e)
		}
		names = append(names, e.Name)
	}
	slices.Sort(names)
	return names
}

// TestCaseVariantsOnCaseSensitiveFS: two names that differ only by case are
// two files on a case-sensitive filesystem, which receives both.
func TestCaseVariantsOnCaseSensitiveFS(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a := newNode(t, "a", clock, Config{})
	b := newNode(t, "b", clock, Config{})
	a.write("build/Python", "binary")
	a.write("build/python", "directory? no, a file")
	a.write("Lib/one.txt", "one")
	a.write("lib/two.txt", "two")
	syncAll(t, a, b)
	assertSame(t, a, b)
	if got := errorNames(t, b); len(got) != 0 {
		t.Fatalf("errors on a case-sensitive filesystem: %v", got)
	}
	if b.read("build/Python") != "binary" || b.read("lib/two.txt") != "two" {
		t.Fatal("wrong content")
	}
}

// TestCaseCollisionOnCaseInsensitiveFS: on a case-insensitive filesystem a
// name that would land on an entry of another case goes into a visible
// error, and the entry on disk is neither overwritten nor written into.
func TestCaseCollisionOnCaseInsensitiveFS(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a := newNode(t, "a", clock, Config{})
	b := newNode(t, "b", clock, Config{})
	b.fs.FoldCase()
	b.write("notes/Todo.txt", "b's own")
	b.write("Photos/b.jpg", "b's photo")
	a.write("notes/todo.txt", "a's own")
	a.write("photos/a.jpg", "a's photo")
	a.write("same/Readme", "upper")
	a.write("same/README", "capitals")
	syncAll(t, a, b)

	want := []string{"notes/todo.txt", "photos", "photos/a.jpg", "same/Readme"}
	if got := errorNames(t, b); !slices.Equal(got, want) {
		t.Fatalf("errors = %v, want %v", got, want)
	}
	if b.read("notes/Todo.txt") != "b's own" || b.read("same/README") != "capitals" {
		t.Fatal("an entry of another case was overwritten")
	}
	if got := liveTree(b)["Photos/a.jpg"]; got != "" {
		t.Fatalf("a's photo written into b's Photos: %q", got)
	}
	if got := trashContents(b); len(got) != 0 {
		t.Fatalf("trash = %v, want nothing", got)
	}
	// The other device keeps everything it has: nothing was deleted there.
	if a.read("notes/todo.txt") != "a's own" || a.read("same/Readme") != "upper" {
		t.Fatal("a lost a file")
	}
}

// TestDiskThatDoesNotTellAboutCase: a disk that fails when it is asked whether
// it tells the cases apart may be one that does not. What is in "Photos"
// elsewhere would go into "photos" here, and leave every device with it. If it
// does tell them apart, what was refused is received once it answers.
func TestDiskThatDoesNotTellAboutCase(t *testing.T) {
	for _, folds := range []bool{true, false} {
		clock := &testClock{t: time.Unix(1700000000, 0)}
		a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
		if folds {
			b.fs.FoldCase()
		}
		a.write("Photos/a.jpg", "a's photo")
		b.write("photos/b.jpg", "b's photo")
		a.scan()
		b.scan()
		send(t, a, b)
		failing := true
		b.failWhen(func(op, name string) error {
			if failing && op == "lstat" && name == strings.ToUpper(brand.MountMarker) {
				return syscall.EIO
			}
			return nil
		})
		for range 2 {
			b.pull(newSource(a))
			switch got, errs := liveTree(b), errorNames(t, b); {
			case folds && (len(got) != 2 || got["photos/b.jpg"] != "b's photo" || !slices.Equal(errs, []string{"Photos", "Photos/a.jpg"})),
				!folds && !failing && (len(got) != 4 || got["Photos/a.jpg"] != "a's photo" || len(errs) != 0):
				t.Fatalf("folds %v, failing %v: %v, errors %v", folds, failing, got, errs)
			}
			failing = false
		}
	}
}

// TestBelowAFileOnADiskThatIgnoresCase: a directory takes the place of a file
// that the user has just changed, on a disk where every name is first looked
// for in its directory. What the directory is to hold waits with it, and is no
// error.
func TestBelowAFileOnADiskThatIgnoresCase(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
	b.fs.FoldCase()
	a.write("x", "a file")
	a.scan()
	send(t, a, b)
	b.pull(newSource(a))
	a.fs.RemoveAll("x")
	a.write("x/1.txt", "one")
	a.write("x/sub/2.txt", "two")
	a.scan()
	send(t, a, b)
	b.write("x", "changed here")
	if st := b.pull(newSource(a)); st.Failed != 0 || st.Deferred != 4 {
		t.Fatalf("pull %+v: %v", st, fileErrors(b))
	}
	b.scan()
	if st := b.pull(newSource(a)); st.Failed+st.Deferred != 0 || len(errorNames(t, b)) != 0 {
		t.Fatalf("pull %+v: %v", st, fileErrors(b))
	}
	if got := liveTree(b); got["x/sub/2.txt"] != "two" || len(got) != 5 {
		t.Fatalf("b: %v", got)
	}
}

// TestConflictBelowAnotherCase: a conflict on a file whose directory this
// device only has in another case is no reason to write in that one. The copy
// would then show up there on every other device.
func TestConflictBelowAnotherCase(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a := newNode(t, "a", clock, Config{})
	b := newNode(t, "b", clock, Config{})
	mac := newNode(t, "mac", clock, Config{})
	mac.fs.FoldCase()
	mac.write("photos/own.jpg", "of the mac")
	a.write("Photos/list.txt", "written on a")
	clock.tick()
	b.write("Photos/list.txt", "written on b")
	for _, n := range []*tnode{a, b, mac} {
		n.scan()
	}
	send(t, a, mac)
	send(t, b, mac)
	mac.pull(newSource(a, b))

	if got, want := liveTree(mac), map[string]string{"photos": "<dir>", "photos/own.jpg": "of the mac"}; !maps.Equal(got, want) {
		t.Fatalf("the mac holds %v, want %v", got, want)
	}
	if got, want := errorNames(t, mac), []string{"Photos", "Photos/list.txt"}; !slices.Equal(got, want) {
		t.Fatalf("errors = %v, want %v", got, want)
	}
}

// TestConflictBelowAnotherCaseOnAFailingDisk: a disk that does not say what it
// holds under a name does not say either that nothing collides with it.
func TestConflictBelowAnotherCaseOnAFailingDisk(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
	mac := newNode(t, "mac", clock, Config{})
	mac.fs.FoldCase()
	mac.write("photos/own.jpg", "of the mac")
	a.write("Photos/list.txt", "written on a")
	clock.tick()
	b.write("Photos/list.txt", "written on b")
	for _, n := range []*tnode{a, b, mac} {
		n.scan()
	}
	send(t, a, mac)
	send(t, b, mac)
	failed := false
	mac.failWhen(func(op, name string) error {
		if failed || op != "lstat" || name != "Photos/list.txt" {
			return nil
		}
		failed = true
		return syscall.EIO
	})
	for range 2 {
		mac.pull(newSource(a, b))
		if got, want := liveTree(mac), map[string]string{"photos": "<dir>", "photos/own.jpg": "of the mac"}; !failed || !maps.Equal(got, want) {
			t.Fatalf("the mac holds %v, want %v", got, want)
		}
	}
	if got, want := errorNames(t, mac), []string{"Photos", "Photos/list.txt"}; !slices.Equal(got, want) {
		t.Fatalf("errors = %v, want %v", got, want)
	}
}
