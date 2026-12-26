package engine

import (
	"slices"
	"strings"
	"testing"
	"time"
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
