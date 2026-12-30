package engine

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// rename moves an entry as the user does.
func (n *tnode) rename(from, to string) {
	n.t.Helper()
	n.clock.tick()
	if err := n.fs.UserDo(func() error { return n.fs.Rename(from, to) }); err != nil {
		n.t.Fatal(err)
	}
}

// link makes a symbolic link as the user does.
func (n *tnode) link(target, name string) {
	n.t.Helper()
	if err := n.fs.UserDo(func() error {
		return errors.Join(n.fs.MkdirAll(parentOf(name), 0o755), n.fs.Symlink(target, name))
	}); err != nil {
		n.t.Fatal(err)
	}
}

// asked returns the numbers of files whose deletion n asked about.
func (n *tnode) asked() []int {
	out := []int{}
	for _, e := range n.events {
		if e.Type == EventMassDeletion {
			out = append(out, e.Count)
		}
	}
	return out
}

// counted returns how many deletions n counts within the hour.
func (n *tnode) counted() int {
	n.t.Helper()
	c, err := n.db.DeletionsSince(time.Unix(0, 0))
	if err != nil {
		n.t.Fatal(err)
	}
	return c
}

// album makes a directory on n with what a project or a year of photos holds:
// files of their own, some that are the same, empty ones and links.
func (n *tnode) album(dir string) {
	n.t.Helper()
	for i := range 12 {
		n.write(fmt.Sprintf("%s/%02d/photo.jpg", dir, i), fmt.Sprint("pixels of ", i))
		n.write(fmt.Sprintf("%s/%02d/LICENSE", dir, i), "the same everywhere")
		n.write(fmt.Sprintf("%s/%02d/notes/empty", dir, i), "")
		n.link("../../readme.txt", fmt.Sprintf("%s/%02d/notes/readme", dir, i))
	}
}

// TestMovedFilesNeedNoConfirmation: a directory renamed on one device, or put
// in another one, takes its new name on the others, whether they hear of it
// at once or of the new names first. No deletion is counted for it.
func TestMovedFilesNeedNoConfirmation(t *testing.T) {
	for name, move := range map[string]struct{ from, to string }{
		"renamed":              {"album", "photos"},
		"put in another":       {"album", "archive/2026/album"},
		"taken out of another": {"old/album", "album"},
	} {
		for _, together := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, together: %v", name, together), func(t *testing.T) {
				a, b := twoWith(t, Config{MassDeleteMax: 5}, "readme.txt", "old/other.txt", "archive/other.txt")
				a.album(move.from)
				syncAll(t, a, b)
				b.events = nil

				if !together {
					a.album(move.to)
					a.scan()
					send(t, a, b)
					b.pull(newSource(a))
					a.clock.tick()
					a.fs.UserDo(func() error { return a.fs.RemoveAll(move.from) })
				} else {
					a.fs.UserDo(func() error { return a.fs.MkdirAll(parentOf(move.to), 0o755) })
					a.rename(move.from, move.to)
				}
				syncAll(t, a, b)
				assertSame(t, a, b)
				if len(b.asked()) != 0 || b.counted() != 0 || len(b.fileErrors()) != 0 {
					t.Fatalf("asked about %v deletions, %d counted, errors %v", b.asked(), b.counted(), b.fileErrors())
				}

				// What is deleted next is judged as if nothing had moved.
				gone := []string{}
				for i := range 6 {
					gone = append(gone, fmt.Sprintf("%s/%02d/photo.jpg", move.to, i))
				}
				deleteOn(t, a, b, gone[:5]...)
				b.pull(newSource(a))
				deleteOn(t, a, b, gone[5])
				b.pull(newSource(a))
				if b.has(gone...) != 1 || !slices.Equal(b.asked(), []int{1}) {
					t.Fatalf("%d of them left, asked about %v", b.has(gone...), b.asked())
				}
			})
		}
	}
}

// TestMovedAndDeletedTogether: only what is not here under another name is
// told and confirmed, and all of it waits for that.
func TestMovedAndDeletedTogether(t *testing.T) {
	moved, deleted := names("in/f", 0, 30), names("out/f", 0, 25)
	a, b := twoWith(t, Config{MassDeleteMax: 20}, append(append(names("other", 0, 60), moved...), deleted...)...)
	src := newSource(a)
	b.events = nil
	a.rename("in", "new")
	deleteOn(t, a, b, deleted...)
	for range 3 {
		b.pull(src)
	}
	if b.has(moved...) != 30 || b.has(deleted...) != 25 || b.has(names("new/f", 0, 30)...) != 30 {
		t.Fatalf("b: %v", liveTree(b))
	}
	if !slices.Equal(b.asked(), []int{25}) || b.status().PendingDeletions != 25 {
		t.Fatalf("asked about %v, %d pending", b.asked(), b.status().PendingDeletions)
	}
	if err := b.f.ConfirmDeletions(24); !errors.Is(err, ErrMorePending) {
		t.Fatalf("fewer were shown: %v", err)
	}
	if err := b.f.ConfirmDeletions(25); err != nil {
		t.Fatal(err)
	}
	b.pull(src)
	assertSame(t, a, b)
	if st := b.status(); st.PendingDeletions != 0 || b.f.confirmed != 0 || b.counted() != 0 {
		t.Fatalf("%+v, still allowed %d, counted %d", st, b.f.confirmed, b.counted())
	}
}

// TestDeletionsThatAreNoMoves: a file counts as moved for one name that
// holds, or is about to hold, what it held, and that stays.
func TestDeletionsThatAreNoMoves(t *testing.T) {
	files := names("f", 0, 12)
	fill := func(n *tnode, content func(name string) string) {
		for _, name := range files {
			n.write(name, content(name))
		}
	}
	own := func(name string) string { return "content of " + name }
	same := func(content string) func(string) string { return func(string) string { return content } }
	for name, tc := range map[string]struct {
		before, after func(a *tnode)
		asks          int
	}{
		"renamed and changed": {
			func(a *tnode) { fill(a, own) },
			func(a *tnode) {
				a.remove(files...)
				for _, name := range files {
					a.write("new/"+name, own(name)+", edited")
				}
			}, 12},
		"copies, fewer of which stay": {
			func(a *tnode) { fill(a, same("the same")) },
			func(a *tnode) { a.remove(files[:10]...) }, 8},
		"empty files, some of which stay": {
			func(a *tnode) { fill(a, same("")) },
			func(a *tnode) { a.remove(files[:10]...) }, 10},
		"copies deleted too": {
			func(a *tnode) {
				fill(a, own)
				for _, name := range files {
					a.write("copy/"+name, own(name))
				}
			},
			func(a *tnode) {
				a.remove(files...)
				a.fs.RemoveAll("copy")
			}, 24},
		"copies about to change": {
			func(a *tnode) {
				fill(a, own)
				for _, name := range files {
					a.write("copy/"+name, own(name))
				}
			},
			func(a *tnode) {
				a.remove(files...)
				for _, name := range files {
					a.write("copy/"+name, "something else")
				}
			}, 12},
		"half of the folder moved, the rest deleted": {
			func(a *tnode) {
				fill(a, own)
				for i := range 10 {
					a.write(fmt.Sprint("in/", i), fmt.Sprint(i))
				}
			},
			func(a *tnode) {
				a.rename("in", "new")
				a.remove(files...)
			}, 12},
	} {
		t.Run(name, func(t *testing.T) {
			// Six at most, or half of the 22 files of the last one.
			limit := 6
			if tc.asks == 12 && strings.HasPrefix(name, "half") {
				limit = 1000
			}
			a, b := twoWith(t, Config{MassDeleteMax: limit}, "other.txt")
			if limit == 1000 {
				a.remove("other.txt")
			}
			tc.before(a)
			syncAll(t, a, b)
			b.events = nil
			before := liveTree(b)
			a.clock.tick()
			a.fs.UserDo(func() error { tc.after(a); return nil })
			a.scan()
			send(t, a, b)
			for range 3 {
				b.pull(newSource(a))
			}
			if !slices.Equal(b.asked(), []int{tc.asks}) || b.status().PendingDeletions != tc.asks {
				t.Fatalf("asked about %v, %d pending, want %d", b.asked(), b.status().PendingDeletions, tc.asks)
			}
			for name := range before {
				if !b.exists(name) {
					t.Errorf("%s is gone, and nobody confirmed it", name)
				}
			}
		})
	}
}

// TestMovedFilesWithoutANewPlace: a file does not leave its name before it is
// here under the other one. Where the other device's name cannot be, that is a
// deletion like any other, which the user is asked about.
func TestMovedFilesWithoutANewPlace(t *testing.T) {
	files := names("album/f", 0, 12)
	a, b := twoWith(t, Config{MassDeleteMax: 5}, append(files, "other.txt")...)
	b.events = nil
	refused := true
	b.failWhen(func(op, name string) error {
		if refused && op == "rename" && strings.HasPrefix(name, "photos/") && path.Base(name) != "f0000.txt" {
			return syscall.EINVAL
		}
		return nil
	})
	a.rename("album", "photos")
	a.scan()
	send(t, a, b)
	st := b.pull(newSource(a))
	if b.has(files...) != 11 || b.exists(files[0]) || !b.exists("photos/f0000.txt") || st.Failed != 11 || len(b.asked()) != 0 {
		t.Fatalf("%v, %+v, asked about %v", liveTree(b), st, b.asked())
	}
	if _, found := b.problems()["album"]; found {
		t.Errorf("an error on a directory that only waits: %v", b.problems())
	}
	for range 3 {
		b.pull(newSource(a))
	}
	if b.has(files...) != 11 || !slices.Equal(b.asked(), []int{11}) {
		t.Fatalf("%v, asked about %v", liveTree(b), b.asked())
	}
	// Once they can be there, nothing is asked any more.
	refused = false
	syncAll(t, a, b)
	assertSame(t, a, b)
	if b.status().PendingDeletions != 0 || len(b.fileErrors()) != 0 || b.counted() != 0 {
		t.Fatalf("%+v, counted %d", b.status(), b.counted())
	}
}

// TestMovedWhereTheOldNameIsInTheWay: a new name that cannot be there before
// the old one has gone is asked about, and then takes its place.
func TestMovedWhereTheOldNameIsInTheWay(t *testing.T) {
	for name, tc := range map[string]struct {
		old  func(i int) string
		move func(a *tnode)
	}{
		"the same but for its case": {
			func(i int) string { return fmt.Sprintf("Album/f%d", i) },
			func(a *tnode) { a.rename("Album", "album") }},
		"the directory it was in": {
			func(i int) string { return fmt.Sprintf("f%d/f%d", i, i) },
			func(a *tnode) {
				for i := range 12 {
					a.rename(fmt.Sprintf("f%d/f%d", i, i), "moving")
					a.fs.UserDo(func() error { return a.fs.Remove(fmt.Sprintf("f%d", i)) })
					a.rename("moving", fmt.Sprintf("f%d", i))
				}
			}},
	} {
		t.Run(name, func(t *testing.T) {
			var files []string
			for i := range 12 {
				files = append(files, tc.old(i))
			}
			a, b := twoWith(t, Config{MassDeleteMax: 5}, append(files, "other.txt")...)
			b.fs.FoldCase()
			b.f = New(b.f.Config(), b.fs, b.db, b.id, b.clock.now, b.f.emit)
			b.events = nil
			tc.move(a)
			a.scan()
			send(t, a, b)
			for range 3 {
				b.pull(newSource(a))
			}
			if b.has(files...) != 12 || !slices.Equal(b.asked(), []int{12}) {
				t.Fatalf("%v, asked about %v", liveTree(b), b.asked())
			}
			if err := b.f.ConfirmDeletions(12); err != nil {
				t.Fatal(err)
			}
			for range 3 {
				b.pull(newSource(a))
				b.scan()
			}
			assertSame(t, a, b)
			if st := b.status(); st.PendingDeletions != 0 || len(st.Errors) != 0 {
				t.Fatalf("%+v", st)
			}
		})
	}
}

// TestNewNameGoneMeanwhile: the user deletes here, while the folder is
// receiving, the files that have just come under their new names. Under the old
// ones they are the last that hold what they do: they stay, and are asked
// about.
func TestNewNameGoneMeanwhile(t *testing.T) {
	files := names("album/f", 0, 12)
	a, b := twoWith(t, Config{MassDeleteMax: 5}, append(files, "other.txt")...)
	a.rename("album", "a")
	a.write("z/last.jpg", "received after them")
	a.scan()
	send(t, a, b)
	b.events = nil
	src := &hookSource{source: newSource(a), hook: func() {
		if b.has(names("a/f", 0, 12)...) != 12 {
			t.Error("setup: not here yet")
		}
		b.fs.UserDo(func() error { return b.fs.RemoveAll("a") })
	}}
	for range 3 {
		b.pull(src)
		if b.has(files...) != 12 {
			t.Fatalf("deleted under both names: %v", liveTree(b))
		}
		b.scan()
		src.hook = func() {}
	}
	if !slices.Equal(b.asked(), []int{12}) || !b.exists("z/last.jpg") {
		t.Fatalf("asked about %v, %v", b.asked(), liveTree(b))
	}
}
