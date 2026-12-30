package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"hlekkr/core/brand"
	"hlekkr/core/fsys"
)

// recorded counts the files of n's index, as others see it.
func recorded(t *testing.T, n *tnode) int {
	t.Helper()
	counts, err := n.db.LocalCounts()
	if err != nil {
		t.Fatal(err)
	}
	return counts.Files
}

func announcements(n *tnode) (count int) {
	for _, e := range n.events {
		if e.Type == EventLocalIndexChange {
			count++
		}
	}
	return count
}

// TestReceivedFilesAreRecordedInTime: what has been received does not wait for
// a batch of a hundred files, which may take hours: it is recorded, and
// announced to the devices that receive it from here, before a download that
// lasts, after a second, or once it is large.
func TestReceivedFilesAreRecordedInTime(t *testing.T) {
	t.Run("before a long download", func(t *testing.T) {
		clock := &testClock{t: time.Unix(1700000000, 0)}
		a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
		for i := range 20 {
			a.write(fmt.Sprintf("code%02d.go", i), fmt.Sprintf("package code%d", i))
		}
		a.fs.WriteFile("video.mp4", numbered(9), clock.now())
		a.scan()
		send(t, a, b)
		b.events = nil
		asked := 0
		b.pull(&hookSource{source: newSource(a), hook: func() {
			if asked++; asked != 21 {
				return
			}
			if n := recorded(t, b); n != 20 {
				t.Errorf("%d files of 20 recorded when a long download starts", n)
			}
			if announcements(b) == 0 {
				t.Error("nothing announced")
			}
		}})
		if asked != 30 {
			t.Fatalf("%d blocks asked for", asked)
		}
	})
	t.Run("after a second", func(t *testing.T) {
		clock := &testClock{t: time.Unix(1700000000, 0)}
		a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
		for i := range 20 {
			a.write(fmt.Sprintf("f%02d.txt", i), fmt.Sprintf("file %d", i))
		}
		a.scan()
		send(t, a, b)
		asked := 0
		b.pull(&hookSource{source: newSource(a), hook: func() {
			if late := asked - recorded(t, b); late > 3 {
				t.Errorf("%d files received since the last one recorded, at %s each", late, 400*time.Millisecond)
			}
			asked++
			clock.t = clock.t.Add(400 * time.Millisecond) // a slow link
		}})
	})
	t.Run("by their size", func(t *testing.T) {
		const count = 10
		a, da := onDisk(t, "a", Config{})
		b, _ := onDisk(t, "b", Config{})
		films(t, da, count, 8<<20)
		a.scan()
		send(t, a, b)
		asked := 0
		b.pull(&hookSource{source: newSource(a), hook: func() {
			if asked++; asked == count {
				if n := recorded(t, b); n < 8 {
					t.Errorf("%d films recorded of the %d received", n, count-1)
				}
			}
		}})
		if asked != count || recorded(t, b) != count {
			t.Fatalf("%d blocks asked for, %d films", asked, recorded(t, b))
		}
	})
}

// TestStoppedDuringALongDownload: a device that stops in the middle of a long
// download has recorded what it had already put in place. If the source goes
// back to the former state meanwhile, nobody has changed anything here: there
// is no conflict.
func TestStoppedDuringALongDownload(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
	branch := func(name string) {
		for i := range 20 {
			a.write(fmt.Sprintf("code%02d.go", i), fmt.Sprintf("package code // %d, %s", i, name))
		}
	}
	branch("main")
	syncAll(t, a, b)
	branch("feature")
	a.fs.WriteFile("video.mp4", numbered(9), clock.now())
	a.scan()
	send(t, a, b)
	asked := 0
	stop := func() {
		if asked++; asked == 25 {
			panic(fsys.ErrCrash)
		}
	}
	if !crashes(t, func() { b.pull(&hookSource{source: newSource(a), hook: stop}) }) {
		t.Fatal("not stopped")
	}
	b.db.Close()
	b.open()
	clock.tick()
	branch("main")
	syncAll(t, a, b)
	assertSame(t, a, b)
	if tree := liveTree(b); len(tree) != 21 {
		t.Errorf("%d files, 21 expected: %v", len(tree), slices.Sorted(maps.Keys(tree)))
	}
}

// openedFS calls opened before each file a scan reads.
type openedFS struct {
	fsys.FS
	opened func(name string)
}

func (o *openedFS) Open(name string) (fsys.File, error) {
	if name != brand.MountMarker {
		o.opened(name)
	}
	return o.FS.Open(name)
}

// films makes n files of size bytes in dir, which take no room.
func films(t *testing.T, dir string, n int, size int64) {
	t.Helper()
	for i := range n {
		name := filepath.Join(dir, fmt.Sprintf("film%02d.mkv", i))
		if err := os.WriteFile(name, []byte(fmt.Sprintf("film %d", i)), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(name, size); err != nil {
			t.Fatal(err)
		}
	}
}

// TestScanRecordsInTime: what a scan has read is recorded, and announced,
// before a large file, after a few seconds, or once it is large. Reading a
// folder may take hours: the other devices do not wait for the end, and
// stopping does not lose all of it.
func TestScanRecordsInTime(t *testing.T) {
	watch := func(a *tnode, opened func(name string)) {
		disk := a.f.fs
		a.f = New(a.f.Config(), &openedFS{disk, opened}, a.db, a.id, a.clock.now, func(e Event) { a.events = append(a.events, e) })
	}
	t.Run("before a large file", func(t *testing.T) {
		a, dir := onDisk(t, "a", Config{})
		for i := range 20 {
			if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("code%02d.go", i)), []byte("package code"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		films(t, dir, 1, 300<<20)
		seen := false
		watch(a, func(name string) {
			if name != "film00.mkv" {
				return
			}
			seen = true
			if n := recorded(t, a); n != 20 || announcements(a) == 0 {
				t.Errorf("%d files of 20 recorded, %d announcements, before a file of 300 MiB is read", n, announcements(a))
			}
		})
		if st := a.scan(); st.Changed != 21 || !seen || recorded(t, a) != 21 {
			t.Fatalf("scan: %+v", st)
		}
		if n := announcements(a); n != 2 {
			t.Errorf("%d announcements, one expected for the large file", n-1)
		}
	})
	t.Run("after a few seconds", func(t *testing.T) {
		a := newNode(t, "a", &testClock{t: time.Unix(1700000000, 0)}, Config{})
		for i := range 20 {
			a.write(fmt.Sprintf("f%02d.txt", i), fmt.Sprintf("file %d", i))
		}
		read := 0
		watch(a, func(string) {
			if late := read - recorded(t, a); late > 4 {
				t.Errorf("%d files read since the last one recorded, at 2 s each", late)
			}
			read++
			a.clock.t = a.clock.t.Add(2 * time.Second) // a slow disk
		})
		if st := a.scan(); st.Changed != 20 || read != 20 {
			t.Fatalf("scan: %+v, %d files read", st, read)
		}
	})
	t.Run("by their size", func(t *testing.T) {
		a, dir := onDisk(t, "a", Config{})
		films(t, dir, 10, 64<<20)
		read := 0
		ctx, stop := context.WithCancel(context.Background())
		watch(a, func(string) {
			if read++; read == 10 {
				stop()
			}
		})
		if _, err := a.f.Scan(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("not stopped: %v", err)
		}
		if n := recorded(t, a); n < 6 || announcements(a) == 0 {
			t.Errorf("stopped at the 10th film: %d of the 9 read are recorded, %d announcements", n, announcements(a))
		}
	})
}

// TestDeletionsAreRecordedAtOnce: a device that received the deletions of a
// scan a small part at a time would never see enough of them to ask its user.
func TestDeletionsAreRecordedAtOnce(t *testing.T) {
	const files = 2*scanBatch + 200
	a := newNode(t, "a", &testClock{t: time.Unix(1700000000, 0)}, Config{})
	for i := range files {
		a.fs.WriteFile(fmt.Sprintf("d/f%04d.txt", i), []byte{byte(i), byte(i >> 8)}, a.clock.now())
	}
	a.scan()
	a.fs.UserDo(func() error { return a.fs.RemoveAll("d") })
	a.fs.WriteFile("e.txt", []byte("new"), a.clock.now())
	steps := 0
	a.failWhen(func(op, _ string) error {
		if strings.HasPrefix(op, "sync") {
			steps++
			if n := recorded(t, a); n != files && n != 1 {
				t.Errorf("%d files of %d left in the index, and the scan goes on", n, files)
			}
		}
		return nil
	})
	a.events = nil
	if st := a.scan(); st.Deleted != files+1 || st.Changed != 1 || steps == 0 {
		t.Fatalf("scan: %+v, %d steps", st, steps)
	}
	if n := announcements(a); n != 1 || recorded(t, a) != 1 {
		t.Errorf("%d announcements, %d files left", n, recorded(t, a))
	}
}
