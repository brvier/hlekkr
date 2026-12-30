package engine

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"hlekkr/core/brand"
	"hlekkr/core/fsys"
	"hlekkr/core/identity"
	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

// filesystems are the two ways a file is replaced: in one step where the
// filesystem can swap two entries, one after the other elsewhere.
var filesystems = []struct {
	name  string
	setup func(*fsys.MemFS)
}{
	{"swap", func(*fsys.MemFS) {}},
	{"no swap", (*fsys.MemFS).NoExchange},
}

// has reports whether n holds content anywhere: in the folder, in a conflict
// copy or in the trash.
func has(n *tnode, content string) bool {
	return slices.Contains(slices.Collect(maps.Values(liveTree(n))), content) || slices.Contains(trashContents(n), content)
}

// crashes runs fn and reports whether an injected crash cut it.
func crashes(t *testing.T, fn func()) (crashed bool) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			if r != fsys.ErrCrash {
				panic(r)
			}
			crashed = true
		}
	}()
	fn()
	return false
}

// TestCrashDuringReplacement cuts a pull before each of its changes to the
// disk. Whatever the cut, the next scan must not take the name for deleted,
// what the user had must still be somewhere, and the pull must end as if
// nothing had happened.
func TestCrashDuringReplacement(t *testing.T) {
	const old = "what the user had"
	cases := []struct {
		name string
		base func(n *tnode)
		next func(n *tnode)
		keep bool // old must still exist at the end, wherever it is
	}{
		{"file by file", func(n *tnode) { n.write("d/f", old) }, func(n *tnode) { n.write("d/f", "new") }, true},
		{"file by symlink", func(n *tnode) { n.write("d/f", old) }, func(n *tnode) {
			n.fs.Remove("d/f")
			n.fs.Symlink("target", "d/f")
		}, true},
		{"file by directory", func(n *tnode) { n.write("d/f", old) }, func(n *tnode) {
			n.fs.Remove("d/f")
			n.write("d/f/inside", "new")
		}, true},
		{"symlink by file", func(n *tnode) { n.fs.Mkdir("d", 0o755); n.fs.Symlink("target", "d/f") }, func(n *tnode) {
			n.fs.Remove("d/f")
			n.write("d/f", "new")
		}, false},
		{"directory by file", func(n *tnode) { n.write("d/f/inside", old) }, func(n *tnode) {
			n.fs.RemoveAll("d/f")
			n.write("d/f", "new")
		}, true},
		{"deletion", func(n *tnode) { n.write("d/f", old); n.write("d/g", "other") }, func(n *tnode) { n.fs.Remove("d/f") }, true},
	}
	for _, fsKind := range filesystems {
		for _, c := range cases {
			t.Run(fsKind.name+"/"+c.name, func(t *testing.T) {
				for cut := 1; ; cut++ {
					clock := &testClock{t: time.Unix(1700000000, 0)}
					a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
					fsKind.setup(b.fs)
					c.base(a)
					syncAll(t, a, b)
					before := liveTree(b)
					c.next(a)
					a.scan()
					send(t, a, b)
					clock.tick()

					b.fs.CrashAfter(cut)
					if !crashes(t, func() { b.pull(newSource(a)) }) {
						b.fs.CrashAfter(0)
						if cut == 1 {
							t.Fatal("nothing to cut")
						}
						syncAll(t, a, b)
						assertSame(t, a, b)
						return
					}
					b.fs.Crash()
					b.db.Close()
					b.open()
					if cut%2 == 0 { // the daemon does it first, unless the disk came back later
						if err := b.f.CleanReserved(); err != nil {
							t.Fatal(err)
						}
					}
					b.scan()
					want := liveTree(a)
					for name, content := range before {
						if _, still := want[name]; !still || content == "<dir>" && fsKind.name == "no swap" {
							continue // see replaceDir
						}
						fi, err := b.db.Local(name)
						if err != nil || fi == nil || fi.Deleted {
							t.Fatalf("cut %d: %s taken for deleted: %v %v", cut, name, fi, err)
						}
					}
					if c.keep && !has(b, old) {
						t.Fatalf("cut %d: the former content is gone: %v", cut, liveTree(b))
					}
					syncAll(t, a, b)
					assertSame(t, a, b)
					if fmt.Sprint(liveTree(b)) != fmt.Sprint(want) {
						t.Fatalf("cut %d: %v, want %v", cut, liveTree(b), want)
					}
					if c.keep && !has(b, old) {
						t.Fatalf("cut %d: the former content is gone in the end", cut)
					}
				}
			})
		}
	}
}

// TestCrashDuringConflict is the same for a conflict that the local version
// loses: both versions are in the folder in the end, on both devices.
func TestCrashDuringConflict(t *testing.T) {
	for _, fsKind := range filesystems {
		t.Run(fsKind.name, func(t *testing.T) {
			for cut := 1; ; cut++ {
				clock := &testClock{t: time.Unix(1700000000, 0)}
				a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
				fsKind.setup(b.fs)
				a.write("f.txt", "base")
				syncAll(t, a, b)
				b.write("f.txt", "work of b")
				a.write("f.txt", "work of a, the newest")
				a.scan()
				b.scan()
				send(t, a, b)

				b.fs.CrashAfter(cut)
				crashed := crashes(t, func() { b.pull(newSource(a)) })
				b.fs.CrashAfter(0)
				if crashed {
					b.fs.Crash()
					b.db.Close()
					b.open()
					b.scan()
					if fi, err := b.db.Local("f.txt"); err != nil || fi.Deleted {
						t.Fatalf("cut %d: taken for deleted: %v %v", cut, fi, err)
					}
				}
				syncAll(t, a, b)
				assertSame(t, a, b)
				got := slices.Sorted(maps.Values(liveTree(b)))
				if fmt.Sprint(got) != "[work of a, the newest work of b]" {
					t.Fatalf("cut %d: %v", cut, liveTree(b))
				}
				if !crashed {
					return
				}
			}
		})
	}
}

// hookSource lets something happen while a block is being received.
type hookSource struct {
	*source
	hook func()
}

func (h *hookSource) Fetch(ctx context.Context, devs []identity.DeviceID, folder, name string, off int64, size uint32, hash []byte) ([]byte, error) {
	if h.hook != nil {
		h.hook()
	}
	return h.source.Fetch(ctx, devs, folder, name, off, size, hash)
}

// TestUserWritesWhileReceiving: what the user writes under a name that is
// being received is not lost, and not only in the trash.
func TestUserWritesWhileReceiving(t *testing.T) {
	for _, fsKind := range filesystems {
		for _, base := range []string{"", "v1"} {
			t.Run(fmt.Sprintf("%s/base %q", fsKind.name, base), func(t *testing.T) {
				clock := &testClock{t: time.Unix(1700000000, 0)}
				a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
				fsKind.setup(b.fs)
				if base != "" {
					a.write("report.odt", base)
					syncAll(t, a, b)
				}
				a.write("report.odt", "version of a")
				a.scan()
				send(t, a, b)
				st := b.pull(&hookSource{source: newSource(a), hook: func() { b.write("report.odt", "work of b") }})
				if st.Applied != 0 || st.Deferred != 1 || !b.f.RescanNeeded() {
					t.Fatalf("pull: %+v", st)
				}
				if got := b.read("report.odt"); got != "work of b" {
					t.Fatalf("the file holds %q", got)
				}
				syncAll(t, a, b)
				assertSame(t, a, b)
				got := slices.Sorted(maps.Values(liveTree(a)))
				if fmt.Sprint(got) != "[version of a work of b]" {
					t.Fatalf("in the end: %v", liveTree(a))
				}
			})
		}
	}
}

// racingFS lets the user act just before entries are moved.
type racingFS struct {
	fsys.FS
	act func(op, from, to string)
}

func (r *racingFS) RenameNoReplace(from, to string) error {
	r.act("rename", from, to)
	return r.FS.RenameNoReplace(from, to)
}

func (r *racingFS) Exchange(from, to string) error {
	r.act("exchange", from, to)
	return r.FS.Exchange(from, to)
}

func (r *racingFS) Chtimes(name string, mtime time.Time) error {
	r.act("chtimes", name, "")
	return r.FS.Chtimes(name, mtime)
}

// TestUserWritesAtTheLastMoment: a file written after the pull looked at it
// for the last time, and before it moves it, is put back.
func TestUserWritesAtTheLastMoment(t *testing.T) {
	for _, fsKind := range filesystems {
		for _, deleted := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/deleted %v", fsKind.name, deleted), func(t *testing.T) {
				clock := &testClock{t: time.Unix(1700000000, 0)}
				a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
				fsKind.setup(b.fs)
				a.write("f.txt", "v1")
				a.write("other.txt", "so that the folder is not empty")
				syncAll(t, a, b)
				if deleted {
					a.fs.Remove("f.txt")
				} else {
					a.write("f.txt", "v2 of a")
				}
				a.scan()
				send(t, a, b)
				done := false
				cfg := b.f.Config()
				b.f = New(cfg, &racingFS{b.fs, func(op, from, to string) {
					if !done && (from == "f.txt" || to == "f.txt") {
						done = true
						b.write("f.txt", "work of b")
					}
				}}, b.db, b.id, clock.now, nil)
				st := b.pull(newSource(a))
				if !done || st.Applied != 0 || b.read("f.txt") != "work of b" {
					t.Fatalf("done %v, pull %+v, file %q", done, st, b.read("f.txt"))
				}
				b.open()
				syncAll(t, a, b)
				assertSame(t, a, b)
				tree := slices.Collect(maps.Values(liveTree(a)))
				if !slices.Contains(tree, "work of b") || !deleted && !slices.Contains(tree, "v2 of a") {
					t.Fatalf("in the end: %v", liveTree(a))
				}
			})
		}
	}
}

// TestUserWritesTwiceAtTheLastMoment: the user saves the file just before it
// is replaced, then again before the pull puts back what it moved. Both are
// kept in the folder: the second is a conflict copy.
func TestUserWritesTwiceAtTheLastMoment(t *testing.T) {
	for _, dir := range []bool{false, true} {
		t.Run(fmt.Sprintf("in place of a directory %v", dir), func(t *testing.T) {
			clock := &testClock{t: time.Unix(1700000000, 0)}
			a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
			a.write("other.txt", "so that the folder is not empty")
			first := func() { b.write("report", "first save") }
			if dir {
				a.fs.UserDo(func() error { return a.fs.Mkdir("report", 0o755) })
				first = func() { b.write("report/inside", "first save") }
			} else {
				a.write("report", "v1")
			}
			syncAll(t, a, b)
			a.fs.RemoveAll("report")
			a.write("report", "v2 of a")
			a.scan()
			send(t, a, b)
			swaps := 0
			b.use(func(f fsys.FS) fsys.FS {
				return &racingFS{f, func(op, _, _ string) {
					if op != "exchange" {
						return
					}
					switch swaps++; swaps {
					case 1:
						first()
					case 2:
						b.write("report", "second save")
					}
				}}
			})
			if st := b.pull(newSource(a)); swaps != 2 || st.Applied != 0 || st.Deferred != 1 {
				t.Fatalf("%d swaps, pull %+v", swaps, st)
			}
			b.open()
			syncAll(t, a, b)
			assertSame(t, a, b)
			tree := slices.Collect(maps.Values(liveTree(a)))
			for _, content := range []string{"first save", "second save", "v2 of a"} {
				if !slices.Contains(tree, content) {
					t.Errorf("%q has left the folder: %v", content, liveTree(a))
				}
			}
		})
	}
}

// TestDiskRefusesToGiveBack: the user saves the file just before it is
// replaced, and the disk fails when it is to go back under its name. It is a
// conflict copy then, and not only in the trash.
func TestDiskRefusesToGiveBack(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
	a.write("report", "v1")
	syncAll(t, a, b)
	a.write("report", "v2 of a")
	a.scan()
	send(t, a, b)
	swaps := 0
	b.failWhen(func(op, name string) error {
		if op != "rename" || name != "report" {
			return nil
		}
		switch swaps++; swaps {
		case 1:
			b.write("report", "work of b")
		case 2:
			return syscall.EIO
		}
		return nil
	})
	if st := b.pull(newSource(a)); swaps != 2 || st.Applied != 0 {
		t.Fatalf("%d swaps, pull %+v", swaps, st)
	}
	b.open()
	syncAll(t, a, b)
	assertSame(t, a, b)
	got := slices.Sorted(maps.Values(liveTree(a)))
	if a.read("report") != "v2 of a" || fmt.Sprint(got) != "[v2 of a work of b]" {
		t.Fatalf("in the end: %v, in the trash of b: %q", liveTree(a), trashContents(b))
	}
}

// TestUserWritesWhileADateIsReceived: a file whose content is the right one
// only gets the date of the other device's. What the user writes just before
// has this date too, and the size it had: it is seen all the same.
func TestUserWritesWhileADateIsReceived(t *testing.T) {
	for _, scanned := range []bool{true, false} {
		t.Run(fmt.Sprintf("scanned %v", scanned), func(t *testing.T) {
			clock := &testClock{t: time.Unix(1700000000, 0)}
			a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
			b.write("f.txt", "content")
			if scanned {
				b.scan()
			}
			a.write("f.txt", "content")
			a.scan()
			send(t, a, b)
			done := false
			b.use(func(f fsys.FS) fsys.FS {
				return &racingFS{f, func(op, name, _ string) {
					if op == "chtimes" && name == "f.txt" && !done {
						done = true
						b.write("f.txt", "written")
					}
				}}
			})
			b.pull(newSource(a))
			if !done || b.read("f.txt") != "written" {
				t.Fatalf("done %v, the file holds %q", done, b.read("f.txt"))
			}
			syncAll(t, a, b)
			assertSame(t, a, b)
			if got := a.read("f.txt"); got != "written" {
				t.Fatalf("the other device has %q", got)
			}
		})
	}
}

// TestIdenticalFileIsLeftAlone: when two devices have the same file, date and
// permissions included, agreeing on it changes nothing on the disk, and
// leaves nothing for the next scan to read.
func TestIdenticalFileIsLeftAlone(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b := newNode(t, "a", clock, Config{SyncPermissions: true}), newNode(t, "b", clock, Config{SyncPermissions: true})
	changed := func(n *tnode) int64 {
		st, err := n.fs.Lstat("f.txt")
		if err != nil {
			t.Fatal(err)
		}
		return fsys.ChangeTime(st)
	}
	before := map[*tnode]int64{}
	for _, n := range []*tnode{a, b} {
		n.fs.WriteFile("f.txt", []byte("content"), clock.t)
		before[n] = changed(n)
	}
	syncAll(t, a, b)
	assertSame(t, a, b)
	for n, was := range before {
		if _, seen, err := n.db.LocalCtime("f.txt"); changed(n) != was || seen != was {
			t.Errorf("change time %d, then %d, recorded %d (%v)", was, changed(n), seen, err)
		}
	}
}

// TestDeletedOnBothSides: a file deleted here before a scan saw it and
// deleted elsewhere needs nothing, and is not an error.
func TestDeletedOnBothSides(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
	a.write("x.txt", "x")
	a.write("y.txt", "y")
	syncAll(t, a, b)
	a.fs.Remove("x.txt")
	b.fs.Remove("x.txt")
	a.scan()
	send(t, a, b)
	st := b.pull(newSource(a))
	if s, _ := b.f.Status(); st.Applied != 1 || len(s.Errors) != 0 {
		t.Fatalf("pull %+v, errors %v", st, s.Errors)
	}
}

// TestConflictWaitsForTheWinner: as long as no connected device has the
// version that wins, the local file keeps its name.
func TestConflictWaitsForTheWinner(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
	a.write("f.txt", "base")
	syncAll(t, a, b)
	b.write("f.txt", "work of b")
	a.write("f.txt", "work of a, the newest")
	a.scan()
	b.scan()
	send(t, a, b)
	if st := b.pull(newSource()); st.Deferred != 1 {
		t.Fatalf("pull without any device: %+v", st)
	}
	if got := liveTree(b); len(got) != 1 || got["f.txt"] != "work of b" {
		t.Fatalf("the folder was touched: %v", got)
	}
	if left, _ := b.fs.ReadDir(tmpDir); len(left) != 0 {
		t.Fatalf("a temporary file was made for a file nobody has: %v", left)
	}
	syncAll(t, a, b)
	assertSame(t, a, b)
}

// TestNoCopyBeforeTheWinner: of two versions made elsewhere, the one that loses
// is here for the asking and the one that wins is not. No copy is made of the
// first as long as the conflict cannot be settled: it may be settled by then, or
// won by another version.
func TestNoCopyBeforeTheWinner(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b, away := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{}), newNode(t, "away", clock, Config{})
	a.write("f.txt", "base")
	syncAll(t, a, b, away)
	a.write("f.txt", "work of a")
	a.scan()
	away.write("f.txt", "work of the one who is away, the newest")
	away.scan()
	send(t, a, b)
	send(t, away, b)
	if st := b.pull(newSource(a)); st.Deferred != 1 {
		t.Fatalf("pull without the winner: %+v", st)
	}
	if got := liveTree(b); len(got) != 1 || got["f.txt"] != "base" {
		t.Fatalf("the folder was touched: %v", got)
	}
	syncAll(t, a, b, away)
	assertSame(t, a, b)
	if got := liveTree(b); len(got) != 2 || got["f.txt"] != "work of the one who is away, the newest" {
		t.Fatalf("in the end: %v", got)
	}
}

// TestWinnerUnderTheNameOfACopy: a device cut in the middle of a replacement
// has the version that wins under the name of the conflict copy, and sends it
// like any file. It keeps that name until the copy takes it: left empty, as
// long as nobody has the version that loses, it would be a deletion for the
// next scan.
func TestWinnerUnderTheNameOfACopy(t *testing.T) {
	for _, local := range []bool{false, true} {
		t.Run(fmt.Sprintf("a losing version is here %v", local), func(t *testing.T) {
			clock := &testClock{t: time.Unix(1700000000, 0)}
			a, b, cut, away := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{}),
				newNode(t, "cut", clock, Config{}), newNode(t, "away", clock, Config{})
			a.write("f.txt", "base")
			syncAll(t, a, b, cut, away)
			away.write("f.txt", "work of the one who is away")
			loser := away
			if local {
				b.write("f.txt", "work of b")
				loser = b
			}
			away.scan()
			b.scan()
			a.write("f.txt", "the newest")
			lost := away.entry("f.txt")
			cname := ConflictName("f.txt", loser.entry("f.txt"))
			cut.write(cname, "the newest")
			syncAll(t, cut, b)
			for _, n := range []*tnode{a, away} {
				n.scan()
				send(t, n, b)
			}

			if st := b.pull(newSource(a, cut)); st.Deferred != 1 {
				t.Fatalf("pull without one of the versions: %+v", st)
			}
			if st := b.scan(); st.Deleted != 0 || b.read(cname) != "the newest" {
				t.Fatalf("scan %+v, %v", st, liveTree(b))
			}
			syncAll(t, a, b, cut, away)
			want := map[string]string{"f.txt": "the newest",
				ConflictName("f.txt", lost): "work of the one who is away"}
			if local {
				want[cname] = "work of b"
			}
			for _, n := range []*tnode{b, cut, away} {
				assertSame(t, a, n)
			}
			if got := liveTree(a); !maps.Equal(got, want) {
				t.Fatalf("in the end: %v, not %v", got, want)
			}
		})
	}
}

// TestConflictCopyNameTaken: the name of a conflict copy may hold something
// else, two versions of the same second or a copy the user went on editing.
// Both are kept, on every device, and stay conflict copies of the file.
func TestConflictCopyNameTaken(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
	a.write("f.txt", "base")
	syncAll(t, a, b)
	at := clock.t.Add(time.Second).Truncate(time.Second)
	for i, late := range []time.Duration{0, 300 * time.Millisecond, 600 * time.Millisecond} {
		b.fs.WriteFile("f.txt", fmt.Appendf(nil, "b %d", i), at.Add(time.Duration(5+i)*time.Second))
		a.fs.WriteFile("f.txt", fmt.Appendf(nil, "a %d", i), at.Add(late))
		syncAll(t, a, b)
	}
	assertSame(t, a, b)
	tree := liveTree(a)
	for _, want := range []string{"b 2", "a 0", "a 1", "a 2"} {
		if !slices.Contains(slices.Collect(maps.Values(tree)), want) {
			t.Fatalf("%q is missing: %v", want, tree)
		}
	}
	for name := range tree {
		if name == "f.txt" {
			continue
		}
		if original, ok := ConflictOrigin(name); !ok || original != "f.txt" {
			t.Fatalf("%s: a copy of %q (%v)", name, original, ok)
		}
	}
	for _, n := range []*tnode{a, b} {
		if s, _ := n.f.Status(); len(s.Errors) != 0 {
			t.Fatalf("errors: %v", s.Errors)
		}
	}
}

// TestDirectoryReplacedInOnePull: a directory that becomes a file, and a tree
// deleted as a whole on devices that indexed it apart (D62), take one pull
// and leave no error behind.
func TestDirectoryReplacedInOnePull(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	all := Config{MassDeleteRatio: 2} // everything may go
	a, b := newNode(t, "a", clock, all), newNode(t, "b", clock, all)
	a.write("d/e/x.txt", "x")
	a.write("d/e/y.txt", "y")
	syncAll(t, a, b)
	a.fs.RemoveAll("d")
	a.write("d", "now a file")
	a.scan()
	send(t, a, b)
	st := b.pull(newSource(a))
	if s, _ := b.f.Status(); st.Failed != 0 || st.Deferred != 0 || len(s.Errors) != 0 {
		t.Fatalf("pull %+v, errors %v", st, s.Errors)
	}
	assertSame(t, a, b)

	for _, n := range []*tnode{a, b} {
		for i := range 5 {
			n.fs.WriteFile(fmt.Sprintf("twin/1/2/3/f%d", i), fmt.Appendf(nil, "%d", i), clock.t)
		}
		n.scan()
	}
	a.fs.RemoveAll("twin")
	a.scan()
	send(t, a, b)
	st = b.pull(newSource(a))
	if s, _ := b.f.Status(); st.Failed != 0 || st.Deferred != 0 || len(s.Errors) != 0 {
		t.Fatalf("pull %+v, errors %v", st, s.Errors)
	}
	assertSame(t, a, b)
}

// failingFS makes the operations chosen by fail return an error.
type failingFS struct {
	fsys.FS
	fail func(op, name string) error
}

func (f *failingFS) Lstat(name string) (fs.FileInfo, error) {
	if err := f.fail("lstat", name); err != nil {
		return nil, &fs.PathError{Op: "lstat", Path: name, Err: err}
	}
	return f.FS.Lstat(name)
}

func (f *failingFS) OpenFile(name string, flag int, perm fs.FileMode) (fsys.File, error) {
	if flag&os.O_CREATE != 0 {
		if err := f.fail("create", name); err != nil {
			return nil, &fs.PathError{Op: "open", Path: name, Err: err}
		}
	}
	return f.FS.OpenFile(name, flag, perm)
}

func (f *failingFS) Mkdir(name string, perm fs.FileMode) error {
	if err := f.fail("mkdir", name); err != nil {
		return &fs.PathError{Op: "mkdir", Path: name, Err: err}
	}
	return f.FS.Mkdir(name, perm)
}

func (f *failingFS) Symlink(target, name string) error {
	if err := f.fail("symlink", name); err != nil {
		return &os.LinkError{Op: "symlink", Old: target, New: name, Err: err}
	}
	return f.FS.Symlink(target, name)
}

func (f *failingFS) Chmod(name string, perm fs.FileMode) error {
	if err := f.fail("chmod", name); err != nil {
		return &fs.PathError{Op: "chmod", Path: name, Err: err}
	}
	return f.FS.Chmod(name, perm)
}

func (f *failingFS) RenameNoReplace(from, to string) error {
	if err := cmp.Or(f.fail("rename", from), f.fail("rename", to)); err != nil {
		return &os.LinkError{Op: "rename", Old: from, New: to, Err: err}
	}
	return f.FS.RenameNoReplace(from, to)
}

func (f *failingFS) Exchange(x, y string) error {
	if err := cmp.Or(f.fail("rename", x), f.fail("rename", y)); err != nil {
		return &os.LinkError{Op: "exchange", Old: x, New: y, Err: err}
	}
	return f.FS.Exchange(x, y)
}

func (f *failingFS) SyncFile(name string) error {
	if err := f.fail("open to sync", name); err != nil {
		return &fs.PathError{Op: "open", Path: name, Err: err}
	}
	if err := f.fail("sync", name); err != nil {
		return &fs.PathError{Op: "sync", Path: name, Err: err}
	}
	return f.FS.SyncFile(name)
}

func (f *failingFS) SyncDir(name string) error {
	if err := f.fail("sync directory", name); err != nil {
		return err
	}
	return f.FS.SyncDir(name)
}

func (f *failingFS) SyncAll() error {
	if err := f.fail("sync all", ""); err != nil {
		return err
	}
	return f.FS.SyncAll()
}

func (f *failingFS) WriteError(name string) error {
	if err := f.fail("write error", name); err != nil {
		return &fs.PathError{Op: "sync", Path: name, Err: err}
	}
	return f.FS.WriteError(name)
}

// failWhen gives n's engine a filesystem that fails as told.
func (n *tnode) failWhen(fail func(op, name string) error) {
	n.f = New(n.f.Config(), &failingFS{n.fs, fail}, n.db, n.id, n.clock.now, func(e Event) { n.events = append(n.events, e) })
}

// TestNoRoomKeepsDeletions: a directory moved elsewhere arrives as files to
// create and files to delete. On a full disk the former fail: the latter
// wait, or this device would be left with neither. The other deletions have
// nothing to do with it, and go on.
func TestNoRoomKeepsDeletions(t *testing.T) {
	for _, refused := range []struct {
		what string
		op   string
		err  error
	}{
		{"no room for a file", "create", syscall.ENOSPC},
		{"a file too large for FAT", "create", syscall.EFBIG},
		// What a directory holds is not tried when it cannot be made.
		{"no room for a directory", "mkdir", syscall.ENOSPC},
	} {
		t.Run(refused.what, func(t *testing.T) {
			clock := &testClock{t: time.Unix(1700000000, 0)}
			a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
			for _, name := range []string{"before/photo.jpg", "old/film.mkv", "other.txt", "another.txt"} {
				a.write(name, "what "+name+" holds")
			}
			syncAll(t, a, b)
			a.fs.UserDo(func() error { a.fs.Mkdir("after", 0o755); return a.fs.Rename("before/photo.jpg", "after/photo.jpg") })
			a.fs.Remove("before")
			a.fs.RemoveAll("old")
			a.scan()
			send(t, a, b)
			b.failWhen(func(op, name string) error {
				if op == refused.op && strings.HasPrefix(name, tmpDir+"/") {
					return refused.err
				}
				return nil
			})
			deferred := map[string]int{"create": 2, "mkdir": 3}[refused.op]
			for range 2 {
				if st := b.pull(newSource(a)); st.Failed != 1 || st.Deferred != deferred || b.read("before/photo.jpg") != "what before/photo.jpg holds" {
					t.Fatalf("pull on a full disk: %+v, %v", st, liveTree(b))
				}
				if b.exists("old") || !slices.Contains(trashContents(b), "what old/film.mkv holds") {
					t.Fatalf("a deletion that has nothing to do with it: %v", liveTree(b))
				}
			}
			b.open()
			syncAll(t, a, b)
			assertSame(t, a, b)
			if b.exists("before") || !b.exists("after/photo.jpg") {
				t.Fatalf("in the end: %v", liveTree(b))
			}
		})
	}
}

// TestLinkThatCannotBeMade: a storage without links (a phone, a FAT key) keeps
// the file that another device replaced by one, and does not take it for
// deleted. The link comes once it can be made.
func TestLinkThatCannotBeMade(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
	a.write("notes.txt", "text")
	syncAll(t, a, b)
	clock.tick()
	a.remove("notes.txt")
	a.link("elsewhere", "notes.txt")
	a.scan()
	send(t, a, b)

	refused := syscall.EPERM
	b.failWhen(func(op, _ string) error {
		if op == "symlink" && refused != 0 {
			return refused
		}
		return nil
	})
	b.pull(newSource(a))
	if msg := b.problems()["notes.txt"]; !strings.HasPrefix(msg, "cannot create symlink") {
		t.Errorf("shown: %q", msg)
	}
	if !b.exists("notes.txt") || b.read("notes.txt") != "text" || len(trashContents(b)) != 0 {
		t.Fatalf("the file left its place, for the trash: %q", trashContents(b))
	}
	if st := b.scan(); st.Changed+st.Deleted != 0 {
		t.Fatalf("taken for a change made here: %+v", st)
	}
	refused = 0
	b.pull(newSource(a))
	if fi, err := b.fs.Readlink("notes.txt"); err != nil || fi != "elsewhere" || !slices.Equal(trashContents(b), []string{"text"}) {
		t.Fatalf("once it can be made: link to %q, %v, trash %q", fi, err, trashContents(b))
	}
}

// TestDiskGoneDuringPull: when the disk is unmounted in the middle of a pull,
// nothing is written in its place, nor recorded.
func TestDiskGoneDuringPull(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
	for i := range 5 {
		a.write(fmt.Sprintf("f%d.txt", i), fmt.Sprint(i))
	}
	a.scan()
	send(t, a, b)
	calls := 0
	src := &hookSource{source: newSource(a)}
	src.hook = func() {
		if calls++; calls == 3 {
			b.fs.UserDo(func() error { return b.fs.Rename(brand.MountMarker, brand.ReservedDir+"/away") })
		}
	}
	if _, err := b.f.Pull(context.Background(), src); !errors.Is(err, ErrRootMissing) {
		t.Fatalf("pull: %v", err)
	}
	if calls != 3 || b.exists("f2.txt") {
		t.Fatalf("%d blocks asked for, tree %v", calls, liveTree(b))
	}
	if n := b.db.Sequence(); n != 0 {
		t.Fatalf("%d entries recorded", n)
	}
	b.fs.UserDo(func() error { return b.fs.Rename(brand.ReservedDir+"/away", brand.MountMarker) })
	syncAll(t, a, b)
	assertSame(t, a, b)
}

// TestDirectoryLeftByACrash: a computer that stops right after a file took the
// place of a directory leaves the directory under the temporary name of that
// file, where a power cut may have given it back what it held. The file goes on
// changing here like elsewhere, and what is found there goes to the trash.
func TestDirectoryLeftByACrash(t *testing.T) {
	for _, holds := range []string{"", "given back"} {
		for _, cleaned := range []bool{false, true} { // after a while, before anything is received
			t.Run(fmt.Sprintf("holds %q/cleaned %v", holds, cleaned), func(t *testing.T) {
				clock := &testClock{t: time.Unix(1700000000, 0)}
				a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
				a.write("x", "a file now")
				syncAll(t, a, b)
				b.fs.UserDo(func() error { return b.fs.MkdirAll(tmpName("x"), 0o500) })
				if holds != "" {
					b.write(tmpName("x")+"/old.txt", holds)
				}
				if cleaned {
					clock.t = clock.t.Add(2 * tmpRetention)
					for range 2 {
						if err := b.f.CleanReserved(); err != nil {
							t.Fatal(err)
						}
						clock.t = clock.t.Add(2 * tmpRetention)
					}
				}
				a.write("x", "and another version")
				a.scan()
				send(t, a, b)
				if st := b.pull(newSource(a)); st.Applied != 1 || b.read("x") != "and another version" {
					t.Fatalf("pull: %+v, %v", st, b.status().Errors)
				}
				if holds != "" && !slices.Contains(trashContents(b), holds) {
					t.Fatalf("%q is gone", holds)
				}
				if left := tmpNames(t, b); len(left) != 0 {
					t.Fatalf("left: %v", left)
				}
			})
		}
	}
}

// TestTrashPath: a name taken in the trash, and a parent that is a file
// there, lead to another directory; a disk that fails is an error, and so is a
// trash that is no directory.
func TestTrashPath(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	n := newNode(t, "n", clock, Config{})
	const stamp = "20260102-030405"
	for i, want := range []string{"/a", "~1/a", "~2/a"} {
		n.write("a", fmt.Sprint(i))
		ds, err := n.f.diskState("a")
		if err != nil {
			t.Fatal(err)
		}
		if err := n.f.trash("a", stamp, ds); err != nil {
			t.Fatal(err)
		}
		if got := n.read(trashDir + "/" + stamp + want); got != fmt.Sprint(i) {
			t.Fatalf("%s holds %q", want, got)
		}
	}
	if got, err := n.f.trashPath("a/b", stamp); err != nil || got != trashDir+"/"+stamp+"~3/a/b" {
		t.Fatalf("below a file: %s, %v", got, err)
	}
	n.failWhen(func(op, name string) error {
		if op == "lstat" && strings.HasPrefix(name, trashDir+"/") {
			return syscall.EIO
		}
		return nil
	})
	if _, err := n.f.trashPath("c", stamp); !errors.Is(err, syscall.EIO) {
		t.Fatalf("on a failing disk: %v", err)
	}
	if err := errors.Join(n.fs.RemoveAll(trashDir), n.fs.WriteFile(trashDir, nil, clock.t)); err != nil {
		t.Fatal(err)
	}
	looks := 0
	n.failWhen(func(string, string) error { looks++; return nil })
	if _, err := n.f.trashPath("c", stamp); err == nil || looks > 10 {
		t.Fatalf("with a file in place of the trash: %v, after %d looks at the disk", err, looks)
	}
}

// TestReservedDirectoryReplaced: a file or a link where the trash or the
// temporary files go (a trash sent to a larger disk) is not followed, and is
// named. What needs that directory waits, whole, until it can be made.
func TestReservedDirectoryReplaced(t *testing.T) {
	for _, tt := range []struct {
		dir  string
		wait []string
		put  func(name, elsewhere string) error
	}{
		{trashDir, []string{"changed.txt", "gone.txt"}, func(name, elsewhere string) error { return os.Symlink(elsewhere, name) }},
		{trashDir, []string{"changed.txt", "gone.txt"}, func(name, _ string) error { return os.WriteFile(name, nil, 0o600) }},
		{tmpDir, []string{"changed.txt", "link", "new.txt"}, func(name, elsewhere string) error { return os.Symlink(elsewhere, name) }},
	} {
		a := newNode(t, "a", &testClock{t: time.Now()}, Config{})
		b, dir := onDisk(t, "b", Config{})
		a.write("changed.txt", "one")
		a.write("gone.txt", "gone")
		syncAll(t, a, b)
		a.clock.tick()
		a.write("changed.txt", "two")
		a.write("new.txt", "new")
		a.link("changed.txt", "link")
		a.remove("gone.txt")
		a.scan()
		send(t, a, b)

		there, elsewhere := filepath.Join(dir, tt.dir), t.TempDir()
		if err := errors.Join(os.RemoveAll(there), tt.put(there, elsewhere)); err != nil {
			t.Fatal(err)
		}
		b.pull(newSource(a))
		problems := b.problems()
		if got := slices.Sorted(maps.Keys(problems)); !slices.Equal(got, tt.wait) || !slices.Equal(b.needs(), tt.wait) {
			t.Fatalf("in place of %s: %q wait, want %q: %q", tt.dir, b.needs(), tt.wait, problems)
		}
		for name, message := range problems {
			if !strings.HasPrefix(message, tt.dir+" is a link or a file") {
				t.Errorf("%s: %q does not name %s", name, message, tt.dir)
			}
		}
		if left, err := os.ReadDir(elsewhere); len(left) != 0 || err != nil {
			t.Errorf("in place of %s: %d entries written through the link, %v", tt.dir, len(left), err)
		}
		if got, err := os.ReadFile(filepath.Join(dir, "changed.txt")); string(got) != "one" {
			t.Errorf("in place of %s: the file that waits holds %q, %v", tt.dir, got, err)
		}

		if err := os.Remove(there); err != nil {
			t.Fatal(err)
		}
		b.pull(newSource(a))
		if p := b.problems(); len(p) != 0 || len(b.needs()) != 0 {
			t.Errorf("once %s can be made: %q wait, %q", tt.dir, b.needs(), p)
		}
	}
}

// TestUserActionStopsThePull: resolving a conflict does not wait for the end
// of a long download, which goes on afterwards from where it was.
func TestUserActionStopsThePull(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
	const copyName = "c" + brand.ConflictMarker + "ABCDEFG-20260101-000000.txt"
	b.write("c.txt", "one")
	b.write(copyName, "two")
	big := bytes.Repeat([]byte("0123456789abcdef"), index.BlockSize*6/16)
	for i := range big {
		big[i] ^= byte(i / index.BlockSize)
	}
	a.fs.WriteFile("big.bin", big, clock.now())
	syncOnce := func() { a.scan(); b.scan(); send(t, a, b); send(t, b, a) }
	syncOnce()

	started, resolved := make(chan struct{}), make(chan error, 1)
	blocks := 0
	src := &hookSource{source: newSource(a), hook: func() {
		if blocks++; blocks == 2 {
			close(started)
			for b.f.urgent.Load() == 0 {
				time.Sleep(time.Millisecond)
			}
		}
	}}
	go func() {
		<-started
		_, err := b.f.ResolveConflict(copyName, KeepBoth)
		resolved <- err
	}()
	st, err := b.f.Pull(context.Background(), src)
	if err != nil || !st.Interrupted || blocks > 3 {
		t.Fatalf("pull: %+v, %v, %d blocks", st, err, blocks)
	}
	if err := <-resolved; err != nil {
		t.Fatal(err)
	}
	st = b.pull(src)
	if st.Applied == 0 || blocks > 7 {
		t.Fatalf("resumed: %+v, %d blocks asked for a file of 6", st, blocks)
	}
	if got, _ := b.fs.ReadFile("big.bin"); !bytes.Equal(got, big) {
		t.Fatal("wrong content")
	}
}

// TestInterruptedPullGoesOn: a scan that waits gets its turn after a while,
// between two blocks, and a download that is resumed neither asks for nor
// reads again what it holds.
func TestInterruptedPullGoesOn(t *testing.T) {
	defer func(d time.Duration) { pullSlice = d }(pullSlice)
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
	big := make([]byte, index.BlockSize*4+5)
	for i := range big {
		big[i] = byte(i * 7)
	}
	a.fs.WriteFile("big.bin", big, clock.now())
	a.scan()
	send(t, a, b)
	src := newSource(a)

	pullSlice = time.Hour
	b.f.Interrupt()
	if st := b.pull(newSource()); st.Interrupted {
		t.Fatalf("interrupted before its slice: %+v", st)
	}
	pullSlice = 0
	for i := 1; ; i++ {
		b.f.Interrupt()
		st := b.pull(src)
		if src.calls > i {
			t.Fatalf("pull %d: %d blocks asked for", i, src.calls)
		}
		if !st.Interrupted {
			break
		}
	}
	if src.calls != 5 {
		t.Fatalf("%d blocks asked for, 5 needed", src.calls)
	}
	if got, _ := b.fs.ReadFile("big.bin"); !bytes.Equal(got, big) {
		t.Fatal("wrong content")
	}
}

// TestResolveConflictWithoutOriginal: keeping the original when it is gone
// would leave its last version in the trash only.
func TestResolveConflictWithoutOriginal(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	n := newNode(t, "n", clock, Config{})
	const copyName = "c" + brand.ConflictMarker + "ABCDEFG-20260101-000000.txt"
	n.write(copyName, "two")
	if _, err := n.f.ResolveConflict(copyName, KeepOriginal); err == nil || n.read(copyName) != "two" {
		t.Fatalf("copy thrown away: %v", err)
	}
	if kept, err := n.f.ResolveConflict(copyName, KeepConflict); err != nil || kept != "c.txt" || n.read("c.txt") != "two" {
		t.Fatalf("kept %s: %v", kept, err)
	}
}

// onDisk gives n a folder on the real disk.
func onDisk(t *testing.T, name string, cfg Config) (*tnode, string) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root goes through every permission")
	}
	n := newNode(t, name, &testClock{t: time.Now()}, cfg)
	dir := t.TempDir()
	disk, err := fsys.NewBasicFS(dir)
	if err != nil {
		t.Fatal(err)
	}
	n.newIndex()
	cfg.ID, cfg.MaxBlockParallelism = "f", 1
	n.f = New(cfg, disk, n.db, n.id, n.clock.now, func(e Event) { n.events = append(n.events, e) })
	if err := n.f.Init(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if d != nil && d.IsDir() {
				os.Chmod(p, 0o755)
			}
			return nil
		})
	})
	return n, dir
}

// TestReadOnlyDirectory: what a directory nobody may write to holds arrives,
// changes and leaves like the rest, and the directory keeps its permissions.
func TestReadOnlyDirectory(t *testing.T) {
	a, da := onDisk(t, "a", Config{SyncPermissions: true})
	b, db := onDisk(t, "b", Config{SyncPermissions: true})
	pkg := filepath.Join("mod", "pkg")
	step := func(what string, change func()) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(da, pkg), 0o755); err != nil {
			t.Fatal(err)
		}
		os.Chmod(filepath.Join(da, pkg), 0o755)
		change()
		os.Chmod(filepath.Join(da, pkg), 0o555)
		a.scan()
		send(t, a, b)
		st := b.pull(newSource(a))
		s, _ := b.f.Status()
		if st.Failed+st.Deferred != 0 || len(s.Errors) != 0 {
			t.Fatalf("%s: %+v, %v", what, st, s.Errors)
		}
		if fi, err := os.Stat(filepath.Join(db, pkg)); err != nil || fi.Mode().Perm() != 0o555 {
			t.Fatalf("%s: %v %v", what, fi, err)
		}
		if again := b.scan(); again.Changed+again.Deleted != 0 {
			t.Fatalf("%s: what was received looks changed here: %+v", what, again)
		}
	}
	x := filepath.Join(pkg, "x.go")
	step("creation", func() { os.WriteFile(filepath.Join(da, x), []byte("package x"), 0o444) })
	if got, err := os.ReadFile(filepath.Join(db, x)); err != nil || string(got) != "package x" {
		t.Fatalf("%q %v", got, err)
	}
	step("change", func() {
		os.Remove(filepath.Join(da, x))
		os.WriteFile(filepath.Join(da, x), []byte("package x // 2"), 0o444)
	})
	step("deletion", func() {
		os.Remove(filepath.Join(da, x))
		os.WriteFile(filepath.Join(da, pkg, "y.go"), nil, 0o444)
	})
	if _, err := os.Stat(filepath.Join(db, x)); !os.IsNotExist(err) {
		t.Fatalf("still there: %v", err)
	}
}

// TestReadOnlyDirectoryIsOpenedToWriteOnly: a directory nobody may write to is
// only made writable for the time of putting something in it. What comes into
// it may take hours: a computer that stops meanwhile would leave it so, and its
// first scan would send that to the others.
func TestReadOnlyDirectoryIsOpenedToWriteOnly(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b := newNode(t, "a", clock, Config{SyncPermissions: true}), newNode(t, "b", clock, Config{SyncPermissions: true})
	for i := range 3 {
		a.write(fmt.Sprintf("archive/2020/%d.jpg", i), fmt.Sprint("photo ", i))
	}
	a.write("other.txt", "other")
	a.fs.Chmod("archive/2020", 0o555)
	opened := 0
	b.failWhen(func(op, name string) error {
		if op == "chmod" && name == "archive/2020" && b.exists("archive/2020") {
			opened++
		}
		return nil
	})
	looks := 0
	src := &hookSource{source: newSource(a)}
	src.hook = func() {
		if b.exists("archive/2020") {
			looks++
			if mode := b.mode("archive/2020"); mode != 0o555 {
				t.Errorf("open while a file is received: %v", mode)
			}
		}
	}
	a.scan()
	send(t, a, b)
	if st := b.pull(src); st.Applied != 6 || looks < 3 {
		t.Fatalf("pull: %+v, looked %d times", st, looks)
	}
	if mode := b.mode("archive/2020"); mode != 0o555 {
		t.Fatalf("in the end: %v", mode)
	}
	if again := b.scan(); again.Changed+again.Deleted != 0 {
		t.Fatalf("what was received looks changed here: %+v", again)
	}
	// Nobody has the new content now: nothing is written, nor opened.
	a.fs.Chmod("archive/2020", 0o755)
	a.write("archive/2020/1.jpg", "retouched")
	a.fs.Chmod("archive/2020", 0o555)
	a.scan()
	send(t, a, b)
	opened = 0
	if st := b.pull(&limitedSource{newSource(a), 0}); st.Deferred != 1 || opened != 0 {
		t.Fatalf("pull: %+v, permissions changed %d times", st, opened)
	}
}

// TestReadOnlyTemporaryFile: a file that nobody may write, complete but not
// put in place the first time, is put in place the next time.
func TestReadOnlyTemporaryFile(t *testing.T) {
	a, da := onDisk(t, "a", Config{SyncPermissions: true})
	b, db := onDisk(t, "b", Config{SyncPermissions: true})
	os.WriteFile(filepath.Join(da, "object"), []byte("blob"), 0o444)
	a.scan()
	send(t, a, b)
	in := filepath.Join(db, "object")
	st := b.pull(&hookSource{source: newSource(a), hook: func() { os.WriteFile(in, []byte("mine"), 0o644) }})
	if st.Deferred != 1 {
		t.Fatalf("pull: %+v", st)
	}
	os.Remove(in)
	b.f = New(b.f.Config(), b.f.FS(), b.db, b.id, b.clock.now, nil) // as after a restart
	if st = b.pull(newSource(a)); st.Applied != 1 {
		t.Fatalf("second pull: %+v", st)
	}
	if fi, err := os.Stat(in); err != nil || fi.Mode().Perm() != 0o444 {
		t.Fatalf("%v %v", fi, err)
	}
}

// TestReceivedPermissionsAreOnlyPermissions: a peer cannot give a file the
// bits that make it run as its owner.
func TestReceivedPermissionsAreOnlyPermissions(t *testing.T) {
	a, da := onDisk(t, "a", Config{SyncPermissions: true})
	b, db := onDisk(t, "b", Config{SyncPermissions: true})
	os.WriteFile(filepath.Join(da, "tool"), []byte("#!"), 0o755)
	a.scan()
	files, err := a.db.LocalSince(0, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, fi := range files {
		fi.Permissions |= uint32(fs.ModeSetuid | fs.ModeSetgid)
	}
	if _, err := b.f.ApplyRemote(a.id, index.NewBatch(a.db.IndexID(), nil, files)); err != nil {
		t.Fatal(err)
	}
	b.pull(newSource(a))
	fi, err := os.Stat(filepath.Join(db, "tool"))
	if err != nil || fi.Mode() != 0o755 {
		t.Fatalf("%v %v", fi.Mode(), err)
	}
	if got, err := b.db.Local("tool"); err != nil || got.Type != pb.FileType_FILE {
		t.Fatalf("%v %v", got, err)
	}
}

// TestFolderBehindASymlink: a folder path that is a symlink to a directory
// works like that directory; once it leads nowhere, the root is missing.
func TestFolderBehindASymlink(t *testing.T) {
	a := newNode(t, "a", &testClock{t: time.Unix(1700000000, 0)}, Config{})
	a.write("d/x.txt", "x")
	a.scan()
	files, err := a.db.LocalSince(0, 100)
	if err != nil {
		t.Fatal(err)
	}

	b := newNode(t, "b", &testClock{t: time.Now()}, Config{})
	dir := t.TempDir()
	target, link := filepath.Join(dir, "disk"), filepath.Join(dir, "folder")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Skip(err)
	}
	disk, err := fsys.NewBasicFS(link)
	if err != nil {
		t.Fatal(err)
	}
	b.newIndex()
	b.f = New(Config{ID: "f", MaxBlockParallelism: 1}, disk, b.db, b.id, b.clock.now, nil)
	if err := b.f.Init(); err != nil {
		t.Fatal(err)
	}
	if _, err := b.f.ApplyRemote(a.id, index.NewBatch(a.db.IndexID(), nil, files)); err != nil {
		t.Fatal(err)
	}
	b.pull(newSource(a))
	if got, err := os.ReadFile(filepath.Join(target, "d", "x.txt")); err != nil || string(got) != "x" {
		t.Fatalf("%q, %v", got, err)
	}
	if err := os.Rename(target, target+" unmounted"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.f.Scan(context.Background()); !errors.Is(err, ErrRootMissing) {
		t.Fatalf("scan of a link that leads nowhere: %v", err)
	}
}

// TestNestedDisk: a disk mounted inside the folder cannot receive anything,
// files being made elsewhere first; the error says so, and what it holds
// stays.
func TestNestedDisk(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
	a.write("disk/old.txt", "old")
	syncAll(t, a, b)
	a.write("disk/old.txt", "changed")
	a.write("disk/new.txt", "new")
	a.write("ordinary.txt", "ordinary")
	a.scan()
	send(t, a, b)
	b.failWhen(func(op, name string) error {
		if op == "rename" && strings.HasPrefix(name, "disk/") {
			return syscall.EXDEV
		}
		return nil
	})
	if st := b.pull(newSource(a)); st.Failed != 2 || st.Applied != 1 {
		t.Fatalf("pull: %+v", st)
	}
	if b.read("disk/old.txt") != "old" || b.read("ordinary.txt") != "ordinary" {
		t.Fatalf("tree: %v", liveTree(b))
	}
	st, err := b.f.Status()
	if err != nil || len(st.Errors) != 2 || !strings.Contains(st.Errors[0].Message, "another disk") {
		t.Fatalf("errors: %+v, %v", st.Errors, err)
	}
	b.open()
	syncAll(t, a, b)
	assertSame(t, a, b)
}
