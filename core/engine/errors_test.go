package engine

import (
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"time"
)

// errorEvents counts the file errors n told about.
func (n *tnode) errorEvents() (count int) {
	for _, e := range n.events {
		if e.Type == EventFileError {
			count++
		}
	}
	return count
}

// TestPullErrorLeavesWithItsFile: the error of a file that could not be
// received does not outlive the wish for it: the file is renamed where it
// comes from, as the message asks, deleted there, or put here by hand.
func TestPullErrorLeavesWithItsFile(t *testing.T) {
	old := refusedChars
	refusedChars = `"*:<>?\|`
	t.Cleanup(func() { refusedChars = old })
	cases := map[string]func(a, b *tnode) error{
		"renamed": func(a, b *tnode) error { return a.fs.Rename("notes: v2.txt", "notes v2.txt") },
		"deleted": func(a, b *tnode) error { return a.fs.Remove("notes: v2.txt") },
		"came":    func(a, b *tnode) error { return b.fs.WriteFile("notes: v2.txt", []byte("draft"), b.clock.now()) },
	}
	for name, settle := range cases {
		t.Run(name, func(t *testing.T) {
			clock := &testClock{t: time.Unix(1700000000, 0)}
			a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
			a.write("notes: v2.txt", "draft")
			a.scan()
			send(t, a, b)
			b.pull(newSource(a))
			if errs := b.fileErrors(); len(errs) != 1 || errs[0].Name != "notes: v2.txt" {
				t.Fatalf("errors: %v", errs)
			}
			if err := settle(a, b); err != nil {
				t.Fatal(err)
			}
			clock.tick()
			for range 2 {
				a.scan()
				b.scan()
				send(t, a, b)
				b.pull(newSource(a))
			}
			if errs := b.fileErrors(); len(errs) != 0 {
				t.Fatalf("errors: %v", errs)
			}
		})
	}
}

// TestErrorsStayUntilSettled: a problem that lasts is told once and keeps the
// date it began, whatever scans and pulls find it again: a file the disk does
// not let go to the trash, whose path has the time of the pull in it, and a
// directory that cannot be read. After each scan, what could not be received
// is to be tried again.
func TestErrorsStayUntilSettled(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
	a.write("doc.txt", "one")
	a.write("private/key.txt", "key")
	syncAll(t, a, b)
	refused := true
	b.f = New(b.f.Config(), &unreadableFS{&failingFS{b.fs, func(op, name string) error {
		if refused && op == "rename" && (name == "doc.txt" || strings.HasPrefix(name, trashDir)) {
			return fs.ErrPermission
		}
		return nil
	}}, func(dir string) bool { return refused && dir == "private" }}, b.db, b.id, clock.now, func(e Event) { b.events = append(b.events, e) })
	a.write("doc.txt", "two")
	a.scan()
	send(t, a, b)

	shown := func() (list []string) {
		for _, e := range b.fileErrors() {
			list = append(list, fmt.Sprintln(e.Name, e.Message, e.Time))
		}
		return list
	}
	b.scan()
	b.pull(newSource(a))
	want := shown()
	if len(want) != 2 || !strings.HasPrefix(want[0], "doc.txt ") || !strings.HasPrefix(want[1], "private ") {
		t.Fatalf("errors: %q", want)
	}
	for range 3 {
		clock.t = clock.t.Add(time.Hour)
		b.scan()
		if got := shown(); !slices.Equal(got, want) {
			t.Fatalf("after a scan: %q, want %q", got, want)
		}
		if got := b.f.Refused(); len(got) != 1 || !got["private"] {
			t.Fatalf("refused after a scan: %v", got)
		}
		b.pull(newSource(a))
		if got := shown(); !slices.Equal(got, want) {
			t.Fatalf("after a pull: %q, want %q", got, want)
		}
		if got := b.f.Refused(); len(got) != 2 || !got["doc.txt"] || !got["private"] {
			t.Fatalf("refused after a pull: %v", got)
		}
	}
	if n := b.errorEvents(); n != 2 {
		t.Fatalf("told %d times, want once for each", n)
	}

	refused = false
	b.scan()
	b.pull(newSource(a))
	if errs := b.fileErrors(); len(errs) != 0 || b.read("doc.txt") != "two" {
		t.Fatalf("errors once settled: %v", errs)
	}
}

// TestScanErrorOfAFileReceived: a file nobody can read here is one again when
// the version of another device takes its place.
func TestScanErrorOfAFileReceived(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
	a.write("f.txt", "one")
	syncAll(t, a, b)
	tf := b.useTricky()
	tf.failOpen["f.txt"] = fs.ErrPermission
	b.write("f.txt", "changed")
	b.scan()
	if errs := b.fileErrors(); len(errs) != 1 {
		t.Fatalf("errors: %v", errs)
	}
	delete(tf.failOpen, "f.txt")
	a.write("f.txt", "changed")
	a.scan()
	send(t, a, b)
	b.pull(newSource(a))
	if errs := b.fileErrors(); len(errs) != 0 {
		t.Fatalf("errors: %v", errs)
	}
}

// unreadableFS refuses to list some directories.
type unreadableFS struct {
	*failingFS
	unreadable func(dir string) bool
}

func (u *unreadableFS) ReadDir(name string) ([]fs.FileInfo, error) {
	if u.unreadable(name) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrPermission}
	}
	return u.failingFS.ReadDir(name)
}
