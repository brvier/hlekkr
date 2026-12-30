package engine

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"hlekkr/core/index"
)

// slow makes each look of n at its disk last a millisecond, and calls seen, if
// any, with what is looked at.
func (n *tnode) slow(seen func(op, name string) error) {
	n.failWhen(func(op, name string) error {
		n.clock.t = n.clock.t.Add(time.Millisecond)
		if seen == nil {
			return nil
		}
		return seen(op, name)
	})
}

// pullInTurns pulls until a pull goes to its end or done says so, each one
// giving way after a name, as when files are written here all the time. It
// returns how many pulls there were, 1000 at most.
func (n *tnode) pullInTurns(src BlockSource, done func() bool) int {
	defer func(d time.Duration) { pullSlice = d }(pullSlice)
	pullSlice = 0
	for i := 1; i < 1000; i++ {
		n.fs.WriteFile("app.log", fmt.Appendf(nil, "line %d", i), n.clock.now())
		n.scan()
		n.f.Interrupt()
		if st := n.pull(src); !st.Interrupted || done != nil && done() {
			return i
		}
	}
	return 1000
}

// TestInterruptedPullsReachEverything: a computer left before the end of what
// it was the only one to have, and something is written here all the time. What
// a connected device has still comes, first, and what it moved or deleted
// elsewhere goes.
func TestInterruptedPullsReachEverything(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	away, here, b := newNode(t, "away", clock, Config{}), newNode(t, "here", clock, Config{}), newNode(t, "b", clock, Config{})
	here.write("old.txt", "hello")
	here.write("gone/a.txt", "bye")
	here.scan()
	send(t, here, b)
	b.pull(newSource(here))
	const images = 50
	for i := range images {
		away.write(fmt.Sprintf("image-%d.jpg", i), fmt.Sprintf("image %d", i))
	}
	away.scan()
	send(t, away, b)
	here.fs.Rename("old.txt", "sub-new.txt")
	here.remove("gone/a.txt", "gone")
	here.write("today.txt", "today")
	here.scan()
	send(t, here, b)

	b.slow(nil)
	src := newSource(here)
	if n := b.pullInTurns(src, func() bool { got := liveTree(b); return got["today.txt"] != "" && got["sub-new.txt"] != "" }); n > 2 {
		t.Errorf("%d pulls to receive two files", n)
	}
	n := b.pullInTurns(src, func() bool { got := liveTree(b); return got["old.txt"] == "" && !b.exists("gone") })
	if n < images || n > images+10 {
		t.Errorf("%d pulls to look at %d images and to delete three names", n, images)
	}
	if got := liveTree(b); len(got) != 3 || got["today.txt"] != "today" || got["sub-new.txt"] != "hello" {
		t.Errorf("b: %v", got)
	}
	// All of them come once their computer is back.
	b.pullInTurns(newSource(here, away), nil)
	if needs := b.needs(); len(needs) != 0 {
		t.Errorf("still needed: %v", needs)
	}
}

// TestWhatNobodyHasIsLookedAtOnce: files that only an absent device has may
// wait for days. To look for their content here takes long when there are many,
// and is only done again after a change here, for a twentieth of the time at
// most.
func TestWhatNobodyHasIsLookedAtOnce(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	away, b := newNode(t, "away", clock, Config{}), newNode(t, "b", clock, Config{})
	const images = 50
	for i := range images {
		away.write(fmt.Sprintf("image-%d.jpg", i), fmt.Sprintf("image %d", i))
	}
	away.scan()
	send(t, away, b)
	looks := 0
	b.slow(func(op, name string) error {
		if strings.HasPrefix(name, tmpDir+"/") {
			looks++ // at what an earlier download left
		}
		return nil
	})
	pull := func(why string, want int) {
		t.Helper()
		looks = 0
		if st := b.pull(newSource()); st.Applied != 0 || st.Deferred != images {
			t.Fatalf("%s: pull %+v", why, st)
		}
		if looks != want {
			t.Errorf("%s: %d names looked at, want %d", why, looks, want)
		}
	}
	changes := 0
	change := func() {
		t.Helper()
		changes++
		b.fs.WriteFile("notes.txt", fmt.Append(nil, "change ", changes), clock.now())
		b.scan()
	}
	pull("the first time", images)
	took := b.f.tried.absent.cost
	if took < images*time.Millisecond {
		t.Fatalf("looking at %d names took %v", images, took)
	}
	pull("again", 0)
	clock.t = clock.t.Add(24 * time.Hour)
	pull("the next day", 0)
	change()
	pull("something changed here", images)
	change()
	clock.t = clock.t.Add(15 * took)
	pull("something changed again, soon", 0)
	clock.t = clock.t.Add(5 * took)
	pull("later", images)

	// A copy made here of one of them is found.
	b.fs.WriteFile("copy of an image.jpg", []byte("image 7"), clock.now())
	b.scan()
	clock.t = clock.t.Add(20 * took)
	if st := b.pull(newSource()); st.Applied != 1 || b.read("image-7.jpg") != "image 7" {
		t.Errorf("content that is here: %+v, %v", st, liveTree(b))
	}
	// The others come from the first device that has them.
	if st := b.pull(newSource(away)); st.Applied != images-1 || st.Deferred != 0 {
		t.Errorf("the device is back: %+v", st)
	}
}

// TestFailuresAreLookedAtAgain: what fails is no reason to look at nothing
// else, and is tried again, soon if there is little of it, even if no pull ever
// goes to its end.
func TestFailuresAreLookedAtAgain(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
	const files = 40
	var names []string
	for i := range files {
		names = append(names, fmt.Sprintf("%02d.txt", i))
		a.write(names[i], "content of "+names[i])
	}
	a.scan()
	send(t, a, b)
	refuses := func(name string) bool { return name < "20" }
	b.slow(func(op, name string) error {
		if op == "rename" && slices.Contains(names, name) && refuses(name) {
			return syscall.EACCES
		}
		return nil
	})
	src := newSource(a)
	if n := b.pullInTurns(src, func() bool { return len(b.needs()) == files/2 }); n > files+5 {
		t.Errorf("%d pulls for %d files, half of which fail", n, files)
	}
	if got := len(b.problems()); got != files/2 {
		t.Errorf("%d errors shown, want %d", got, files/2)
	}
	refuses = func(string) bool { return false }
	for range 3 { // the first one ends the turn of what had failed
		b.pullInTurns(src, func() bool { return len(b.needs()) == 0 })
	}
	if len(b.needs()) != 0 || len(b.problems()) != 0 {
		t.Errorf("needed %v, errors %v", b.needs(), b.problems())
	}
}

// TestNoRoomKeepsDeletionsInTurns: a file that was moved, on a full disk where
// no pull goes to its end. The one that gets to the deletions is not the one
// that found no room for the file at its new place: the old one still stays,
// and what has nothing to do with it goes.
func TestNoRoomKeepsDeletionsInTurns(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
	a.write("before/photo.jpg", "a photo")
	a.write("old.txt", "old")
	a.scan()
	send(t, a, b)
	b.pull(newSource(a))
	a.fs.UserDo(func() error { a.fs.Mkdir("after", 0o755); return a.fs.Rename("before/photo.jpg", "after/photo.jpg") })
	a.remove("before", "old.txt")
	for i := range 10 {
		a.write(fmt.Sprintf("%d.txt", i), fmt.Sprint("new ", i))
	}
	a.scan()
	send(t, a, b)
	full := true
	b.slow(func(op, name string) error {
		if full && op == "create" && strings.HasPrefix(name, tmpDir+"/") {
			return syscall.ENOSPC
		}
		return nil
	})
	src := newSource(a)
	if n := b.pullInTurns(src, func() bool { return !b.exists("old.txt") }); n > 20 {
		t.Fatalf("%d pulls, and old.txt is still here", n)
	}
	for range 100 {
		b.pullInTurns(src, func() bool { return true })
		if !b.exists("before/photo.jpg") {
			t.Fatalf("the photo has gone, and is nowhere else: %v", liveTree(b))
		}
	}
	full = false
	for range 3 { // the first one ends the turn of what had failed
		b.pullInTurns(src, func() bool { return len(b.needs()) == 0 })
	}
	if b.exists("before") || b.read("after/photo.jpg") != "a photo" || len(b.needs()) != 0 {
		t.Errorf("once there is room: %v, needed %v", liveTree(b), b.needs())
	}
}

// TestFailureDuringALongReception: a pull may not go to its end for days, when
// there is much to receive and something is written here all the time. What
// failed is tried again meanwhile, all the sooner that finding out took little:
// what came of a file before it failed does not count.
func TestFailureDuringALongReception(t *testing.T) {
	const files = 100
	small := []byte("content")
	for _, size := range []int{len(small), 4*index.BlockSize + 5} {
		clock := &testClock{t: time.Unix(1700000000, 0)}
		a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
		a.fs.WriteFile("000", bytes.Repeat([]byte("0123456"), size/7+1)[:size], clock.now())
		for i := 1; i < files; i++ {
			a.fs.WriteFile(fmt.Sprintf("%03d", i), fmt.Append(small, i), clock.now())
		}
		a.scan()
		send(t, a, b)
		fails := true
		src := &hookSource{source: newSource(a)}
		src.hook = func() { clock.t = clock.t.Add(time.Second) } // for a block of the large one
		b.failWhen(func(op, name string) error {
			clock.t = clock.t.Add(time.Millisecond)
			if fails && op == "rename" && name == "000" {
				return syscall.EACCES
			}
			return nil
		})
		n := b.pullInTurns(src, func() bool { return len(b.problems()) > 0 })
		if fails = false; n != 1 && size == len(small) {
			t.Fatalf("%d pulls before the failure", n)
		}
		b.pullInTurns(src, func() bool { return b.exists("000") })
		if left := len(b.needs()); left < files-5 {
			t.Errorf("%d bytes: tried again when %d files were left", size, left)
		}
	}
}

// TestAnotherDeviceMayHaveIt: what a device could not give is asked again as
// soon as another one connects, not at the end of the reception.
func TestAnotherDeviceMayHaveIt(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, c, b := newNode(t, "a", clock, Config{}), newNode(t, "c", clock, Config{}), newNode(t, "b", clock, Config{})
	const files = 30
	for i := range files {
		a.write(fmt.Sprintf("%02d", i), fmt.Sprint("content ", i))
	}
	syncAll(t, a, c)
	send(t, a, b)
	send(t, c, b)
	b.slow(nil)
	b.pullInTurns(&limitedSource{source: newSource(a)}, func() bool { return len(b.f.tried.left.names) == files-1 })
	if len(b.needs()) != files {
		t.Fatalf("needed: %v", b.needs())
	}
	b.pullInTurns(newSource(a, c), func() bool { return true })
	if !b.exists("00") {
		t.Errorf("not received from the device that came: %v", liveTree(b))
	}
}

// TestDirectoryOfABusyFile: a directory was deleted elsewhere, and a file in it
// is written here all the time. It waits with this file, and is no error.
func TestDirectoryOfABusyFile(t *testing.T) {
	defer func(d time.Duration) { pullSlice = d }(pullSlice)
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
	a.write("logs/app.log", "one")
	a.write("other.txt", "other")
	syncAll(t, a, b)
	a.remove("logs/app.log", "logs")
	a.scan()
	send(t, a, b)
	b.slow(nil)
	b.write("logs/app.log", "two, and never read by a scan")
	pullSlice = 0
	for i := range 10 {
		b.f.Interrupt()
		b.pull(newSource(a))
		if problems := b.problems(); len(problems) > 0 || !b.exists("logs/app.log") {
			t.Fatalf("pull %d: %v, %v", i, problems, liveTree(b))
		}
		b.f.RescanNeeded()
	}
}
