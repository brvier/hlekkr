package engine

import (
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"hlekkr/core/fsys"
	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

// TestStoppedBeforeRecording: a device stops right after it has put in place
// what another one did, too early to have recorded it. Nobody has changed
// anything here: when the other device undoes it meanwhile, that is what the
// two end up with.
func TestStoppedBeforeRecording(t *testing.T) {
	const files = 20
	name := func(i int) string { return fmt.Sprintf("src/code%02d.go", i) }
	write := func(n *tnode, what string) {
		for i := range files {
			n.write(name(i), fmt.Sprintf("package code // %d, %s", i, what))
		}
	}
	run := func(t *testing.T, do func(a *tnode), stop func(b *tnode, src *source) bool) {
		clock := &testClock{t: time.Unix(1700000000, 0)}
		a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
		for i := range 2 * files {
			a.write(fmt.Sprintf("photo%02d.jpg", i), fmt.Sprintf("photo %d", i))
		}
		write(a, "main")
		syncAll(t, a, b)
		want := liveTree(a)

		do(a)
		a.scan()
		send(t, a, b)
		if !stop(b, newSource(a)) {
			t.Fatal("not stopped")
		}
		b.db.Close()
		b.open()
		clock.tick()
		write(a, "main")
		syncAll(t, a, b)
		assertSame(t, a, b)
		if got := liveTree(a); !maps.Equal(got, want) {
			t.Errorf("%d files, %d expected: %v", len(got), len(want), slices.Sorted(maps.Keys(got)))
		}
	}
	t.Run("a change undone", func(t *testing.T) {
		run(t, func(a *tnode) { write(a, "feature") }, func(b *tnode, src *source) bool {
			asked := 0
			return crashes(t, func() {
				b.pull(&hookSource{source: src, hook: func() {
					if asked++; asked == files {
						panic(fsys.ErrCrash)
					}
				}})
			})
		})
	})
	t.Run("a deletion undone", func(t *testing.T) {
		run(t, func(a *tnode) {
			a.fs.UserDo(func() error { return a.fs.RemoveAll("src") })
		}, func(b *tnode, src *source) bool {
			gone := 0
			b.failWhen(func(op, name string) error {
				if op == "rename" && strings.HasPrefix(name, "src/") {
					if gone++; gone == files {
						panic(fsys.ErrCrash)
					}
				}
				return nil
			})
			return crashes(t, func() { b.pull(src) })
		})
	})
}

// TestScanAdoptsWhatIsAnnounced: a scan takes over the entry of another
// device only when the disk holds all it says and it comes after what was
// known here.
func TestScanAdoptsWhatIsAnnounced(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	then := clock.t.Add(time.Hour)
	setup := func(t *testing.T) (a, b *tnode, announced *pb.FileInfo) {
		a, b = newNode(t, "a", clock, Config{SyncPermissions: true}), newNode(t, "b", clock, Config{SyncPermissions: true})
		a.write("f.txt", "one")
		syncAll(t, a, b)
		a.fs.WriteFile("f.txt", []byte("two"), then)
		a.fs.Chmod("f.txt", 0o600)
		a.scan()
		send(t, a, b)
		announced, err := a.db.Local("f.txt")
		if err != nil {
			t.Fatal(err)
		}
		return a, b, announced
	}
	for _, c := range []struct {
		name    string
		content string
		date    time.Time
		perm    uint32
		adopted bool
	}{
		{"the same", "two", then, 0o600, true},
		{"another content", "six", then, 0o600, false},
		{"another date", "two", then.Add(time.Minute), 0o600, false},
		{"other permissions", "two", then, 0o644, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, b, announced := setup(t)
			b.fs.WriteFile("f.txt", []byte(c.content), c.date)
			b.fs.Chmod("f.txt", fs.FileMode(c.perm))
			if st := b.scan(); st.Changed != 1 {
				t.Fatalf("scan: %+v", st)
			}
			got, err := b.db.Local("f.txt")
			if err != nil {
				t.Fatal(err)
			}
			if adopted := index.VectorEqual(got.Version, announced.Version); adopted != c.adopted || adopted && !sameEntry(got, announced) {
				t.Errorf("adopted: %v, got %v, announced %v", adopted, got, announced)
			}
		})
	}
	t.Run("older than what is known here", func(t *testing.T) {
		a, b, _ := setup(t)
		b.pull(newSource(a))
		b.fs.WriteFile("f.txt", []byte("three"), then.Add(time.Hour))
		b.scan()
		mine, err := b.db.Local("f.txt")
		if err != nil {
			t.Fatal(err)
		}
		b.fs.WriteFile("f.txt", []byte("two"), then) // back to what a still has
		b.scan()
		if got, err := b.db.Local("f.txt"); err != nil || index.Compare(got.Version, mine.Version) != index.Greater {
			t.Errorf("a change of the user's got version %v after %v: %v", got.Version, mine.Version, err)
		}
	})
}
