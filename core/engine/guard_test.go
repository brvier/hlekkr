package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"hlekkr/core/index"
)

func names(prefix string, from, to int) []string {
	var out []string
	for i := from; i < to; i++ {
		out = append(out, fmt.Sprintf("%s%04d.txt", prefix, i))
	}
	return out
}

// twoWith gives a and b the same files.
func twoWith(t *testing.T, cfg Config, files ...string) (a, b *tnode) {
	t.Helper()
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b = newNode(t, "a", clock, Config{}), newNode(t, "b", clock, cfg)
	for _, name := range files {
		a.write(name, "content of "+name)
	}
	syncAll(t, a, b)
	return a, b
}

// deleteOn deletes files on a and lets b hear of it.
func deleteOn(t *testing.T, a, b *tnode, files ...string) {
	t.Helper()
	a.remove(files...)
	a.clock.tick()
	a.scan()
	send(t, a, b)
}

func (n *tnode) has(files ...string) int {
	return len(slices.DeleteFunc(slices.Clone(files), func(name string) bool { return !n.exists(name) }))
}

// TestWhatNeedsAConfirmation: too many files for the folder, more than half
// of it, or all of it; a directory is not a file.
func TestWhatNeedsAConfirmation(t *testing.T) {
	for _, tc := range []struct {
		files, deleted int
		asks           bool
	}{
		{1, 1, true}, {2, 1, false}, {2, 2, true}, {3, 2, false}, {3, 3, true},
		{4, 2, false}, {5, 2, false}, {5, 3, true}, {9, 9, true}, {10, 5, false}, {10, 6, true},
		{100, 20, false}, {100, 21, true},
	} {
		t.Run(fmt.Sprintf("%d of %d", tc.deleted, tc.files), func(t *testing.T) {
			files := names("dir/f", 0, tc.files)
			a, b := twoWith(t, Config{MassDeleteMax: 20}, files...)
			b.events = nil
			deleteOn(t, a, b, files[:tc.deleted]...)
			st := b.pull(newSource(a))
			left, want, pending := b.has(files...), tc.files-tc.deleted, 0
			if tc.asks {
				want, pending = tc.files, tc.deleted
			}
			if left != want || b.status().PendingDeletions != pending || (st.Deferred > 0) != tc.asks {
				t.Fatalf("%d files left, %d expected; %+v, %d pending", left, want, st, b.status().PendingDeletions)
			}
			told := slices.IndexFunc(b.events, func(e Event) bool { return e.Type == EventMassDeletion && e.Count == tc.deleted })
			if (told >= 0) != tc.asks {
				t.Fatalf("events: %+v", b.events)
			}
			if !tc.asks {
				return
			}
			if err := b.f.ConfirmDeletions(tc.deleted); err != nil {
				t.Fatal(err)
			}
			syncAll(t, a, b)
			assertSame(t, a, b)
			if b.status().PendingDeletions != 0 {
				t.Fatal("still pending")
			}
		})
	}
}

// TestRenamedFilesAreNotDeleted: a folder whose only file changes its name is
// not emptied; one that has only a directory left is.
func TestRenamedFilesAreNotDeleted(t *testing.T) {
	a, b := twoWith(t, Config{}, "draft.txt")
	a.fs.Rename("draft.txt", "final.txt")
	syncAll(t, a, b)
	assertSame(t, a, b)

	a.remove("final.txt")
	a.fs.Mkdir("final", 0o755)
	a.scan()
	send(t, a, b)
	if st := b.pull(newSource(a)); st.Deferred != 1 || !b.exists("final.txt") || !b.exists("final") {
		t.Fatalf("%+v, b: %v", st, liveTree(b))
	}
}

// TestDeletionsInParts: a folder emptied little by little is emptied all the
// same. What waits goes on waiting: time and a restart confirm nothing.
func TestDeletionsInParts(t *testing.T) {
	files := names("f", 0, 100)
	a, b := twoWith(t, Config{MassDeleteMax: 20}, files...)
	src := newSource(a)
	pass := func(when string, want int) {
		t.Helper()
		b.scan()
		b.pull(src)
		if got := b.has(files...); got != want {
			t.Fatalf("%s: %d files left, want %d", when, got, want)
		}
	}
	deleteOn(t, a, b, files[:8]...)
	pass("first part", 92)
	a.clock.t = a.clock.t.Add(10 * time.Minute)
	deleteOn(t, a, b, files[8:16]...)
	pass("second part", 84)
	a.clock.t = a.clock.t.Add(10 * time.Minute)
	deleteOn(t, a, b, files[16:24]...)
	pass("third part", 84)
	if n := b.status().PendingDeletions; n != 8 {
		t.Fatalf("%d pending", n)
	}

	a.clock.t = a.clock.t.Add(3 * time.Hour)
	pass("three hours later", 84)
	b.restart(func(*Config) {})
	pass("after a restart", 84)
	if n := b.status().PendingDeletions; n != 8 {
		t.Fatalf("%d pending after a restart", n)
	}

	// Half of them come back: the others are few enough.
	for _, name := range files[16:20] {
		a.write(name, "back")
	}
	a.scan()
	send(t, a, b)
	pass("some are back", 80)
	if n := b.status().PendingDeletions; n != 0 {
		t.Fatalf("%d pending", n)
	}

	// An hour after the last ones, the count starts again.
	a.clock.t = a.clock.t.Add(61 * time.Minute)
	deleteOn(t, a, b, files[24:44]...)
	pass("the next day", 60)
	deleteOn(t, a, b, files[44])
	pass("one more", 60)
}

// TestSmallFolderInParts: the share is that of the files there were before
// the first part, and files that arrive while deletions wait do not change it.
func TestSmallFolderInParts(t *testing.T) {
	files := names("f", 0, 10)
	a, b := twoWith(t, Config{}, files...)
	src := newSource(a)
	for i, want := range []int{8, 6, 6} {
		deleteOn(t, a, b, files[2*i:2*i+2]...)
		b.pull(src)
		if got := b.has(files...); got != want {
			t.Fatalf("part %d: %d files left, want %d", i, got, want)
		}
	}
	for _, name := range names("other", 0, 50) {
		a.write(name, "x")
	}
	a.scan()
	send(t, a, b)
	for range 3 {
		b.pull(src)
	}
	if b.has(files...) != 6 || b.has(names("other", 0, 50)...) != 50 || b.status().PendingDeletions != 2 {
		t.Fatalf("%d files left, status %+v", b.has(files...), b.status())
	}
}

// TestFilesThatComeBack: a program that deletes its files and makes them again
// all day does not empty the folder.
func TestFilesThatComeBack(t *testing.T) {
	files := names("f", 0, 40)
	a, b := twoWith(t, Config{MassDeleteMax: 20}, files...)
	for round := range 5 {
		deleteOn(t, a, b, files[:15]...)
		b.pull(newSource(a))
		if b.has(files...) != 25 {
			t.Fatalf("round %d: %d files left, status %+v", round, b.has(files...), b.status())
		}
		for _, name := range files[:15] {
			a.write(name, fmt.Sprint("round ", round))
		}
		syncAll(t, a, b)
	}
}

// TestConfirmationIsForWhatWasShown: it allows the deletions that wait then,
// once, and is refused or forgotten in every other case.
func TestConfirmationIsForWhatWasShown(t *testing.T) {
	files := names("f", 0, 100)
	a, b := twoWith(t, Config{MassDeleteMax: 20}, files...)
	src := newSource(a)
	expect := func(when string, left, pending int) {
		t.Helper()
		b.pull(src)
		if got, st := b.has(files...), b.status(); got != left || st.PendingDeletions != pending {
			t.Fatalf("%s: %d files left, want %d; %d pending, want %d", when, got, left, st.PendingDeletions, pending)
		}
	}
	if err := b.f.ConfirmDeletions(0); !errors.Is(err, ErrNothingPending) {
		t.Fatalf("nothing waits: %v", err)
	}
	deleteOn(t, a, b, files[:30]...)
	expect("30 deletions", 100, 30)
	if err := b.f.ConfirmDeletions(29); !errors.Is(err, ErrMorePending) {
		t.Fatalf("fewer were shown: %v", err)
	}
	expect("refused", 100, 30)

	// Others come between the confirmation and the pull.
	if err := b.f.ConfirmDeletions(30); err != nil {
		t.Fatal(err)
	}
	deleteOn(t, a, b, files[30])
	expect("31 now", 100, 31)
	expect("again", 100, 31)
	// As many again as were confirmed, but they are not all the same.
	a.write(files[0], "back")
	a.scan()
	send(t, a, b)
	expect("30 again", 100, 30)

	// Not wanted any more: the confirmation goes with them.
	if err := b.f.ConfirmDeletions(30); err != nil {
		t.Fatal(err)
	}
	for _, name := range files[:31] {
		a.write(name, "back: "+name)
	}
	a.scan()
	send(t, a, b)
	expect("all back", 100, 0)
	if err := b.f.ConfirmDeletions(0); !errors.Is(err, ErrNothingPending) {
		t.Fatalf("nothing waits any more: %v", err)
	}
	deleteOn(t, a, b, files[:25]...)
	expect("later", 100, 25)

	// Applied, and counted no more: a few others go through, many do not.
	if err := b.f.ConfirmDeletions(25); err != nil {
		t.Fatal(err)
	}
	expect("confirmed", 75, 0)
	deleteOn(t, a, b, files[25:40]...)
	expect("a few", 60, 0)
	deleteOn(t, a, b, files[40:50]...)
	expect("too many with them", 60, 10)
}

// TestConfirmedPullInterrupted: the rest of what was confirmed follows in the
// next pull.
func TestConfirmedPullInterrupted(t *testing.T) {
	files := names("f", 0, 40)
	a, b := twoWith(t, Config{MassDeleteMax: 5}, files...)
	src := newSource(a)
	deleteOn(t, a, b, files[:12]...)
	b.pull(src)
	if err := b.f.ConfirmDeletions(12); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	gone := 0
	emit := b.f.emit
	b.f.emit = func(e Event) {
		if e.Type == EventItemSynced {
			if gone++; gone == 5 {
				cancel()
			}
		}
		emit(e)
	}
	b.f.Pull(ctx, src)
	if got := b.has(files...); got != 35 {
		t.Fatalf("%d files left after the interruption", got)
	}
	b.pull(src)
	if got := b.has(files...); got != 28 || b.status().PendingDeletions != 0 {
		t.Fatalf("%d files left, %+v", got, b.status())
	}
}

// TestDeletionsThatComeDuringThePull: files that were to be updated when the
// pull started, and are deleted now, are not removed on the way.
func TestDeletionsThatComeDuringThePull(t *testing.T) {
	files := names("f", 0, 40)
	a, b := twoWith(t, Config{MassDeleteMax: 10}, files...)
	for _, name := range files[:30] {
		a.write(name, "second version of "+name)
	}
	a.scan()
	send(t, a, b)
	var once bool
	src := &hookSource{source: newSource(a), hook: func() {
		if !once {
			once = true
			deleteOn(t, a, b, files[1:30]...)
		}
	}}
	if st := b.pull(src); b.has(files...) != 40 || st.Deferred != 29 {
		t.Fatalf("%d files left, %+v", b.has(files...), st)
	}
	b.pull(src)
	if b.has(files...) != 40 || b.status().PendingDeletions != 29 {
		t.Fatalf("%d files left, %d pending", b.has(files...), b.status().PendingDeletions)
	}
}

// TestDeletionsOfFilesIndexedApart: files both devices had before they shared
// the folder, deleted on one: their deletion wins over a version that says
// nothing of it, and counts like another.
func TestDeletionsOfFilesIndexedApart(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{MassDeleteMax: 10})
	files := names("f", 0, 40)
	for _, name := range files {
		a.write(name, "content of "+name)
		if err := b.fs.WriteFile(name, []byte("content of "+name), clock.now()); err != nil {
			t.Fatal(err)
		}
	}
	a.scan()
	b.scan()
	deleteOn(t, a, b, files[:15]...)
	if st := b.status(); st.NeedDeletions != 15 {
		t.Fatalf("%d deletions needed", st.NeedDeletions)
	}
	b.pull(newSource(a))
	if b.has(files...) != 40 || b.status().PendingDeletions != 15 {
		t.Fatalf("%d files left, %d pending", b.has(files...), b.status().PendingDeletions)
	}
	if err := b.f.ConfirmDeletions(15); err != nil {
		t.Fatal(err)
	}
	syncAll(t, a, b)
	assertSame(t, a, b)
}

// TestIndexStillArriving: how many deletions there are is not known until the
// index of the other device has arrived: none is applied, and no number that
// would be wrong is shown.
func TestIndexStillArriving(t *testing.T) {
	files := names("f", 0, 40)
	a, b := twoWith(t, Config{MassDeleteMax: 10}, files...)
	arriving := true
	b.f.SetIndexPending(func() bool { return arriving })
	b.events = nil
	deleteOn(t, a, b, files[:8]...)
	a.write("new.txt", "new")
	a.scan()
	send(t, a, b)
	st := b.pull(newSource(a))
	if b.has(files...) != 40 || !b.exists("new.txt") || st.Deferred != 8 || st.Failed != 0 || b.status().PendingDeletions != 0 {
		t.Fatalf("%d files left, %+v, status %+v", b.has(files...), st, b.status())
	}
	deleteOn(t, a, b, files[8:15]...)
	b.pull(newSource(a))
	arriving = false
	b.pull(newSource(a))
	if b.has(files...) != 40 || b.status().PendingDeletions != 15 {
		t.Fatalf("%d files left, %d pending", b.has(files...), b.status().PendingDeletions)
	}
	numbers := []int{}
	for _, e := range b.events {
		if e.Type == EventMassDeletion {
			numbers = append(numbers, e.Count)
		}
	}
	if !slices.Equal(numbers, []int{15}) {
		t.Fatalf("numbers told: %v", numbers)
	}
}

// TestDeletionsAreCountedOnce: the count follows the entries, and is reset as
// a whole.
func TestDeletionsAreCountedOnce(t *testing.T) {
	files := names("f", 0, 30)
	a, b := twoWith(t, Config{}, files...)
	start := a.clock.now()
	deleteOn(t, a, b, files[:6]...)
	b.pull(newSource(a))
	count := func(since time.Time, want int) {
		t.Helper()
		if n, err := b.db.DeletionsSince(since); err != nil || n != want {
			t.Fatalf("%d deletions, want %d, %v", n, want, err)
		}
	}
	count(start, 6)
	count(a.clock.now().Add(time.Second), 0)
	b.scan()
	count(start, 6)
	b.write(files[0], "made here again")
	b.scan()
	count(start, 5)
	if err := b.db.Update((*index.Tx).ForgetDeletions); err != nil {
		t.Fatal(err)
	}
	count(start, 0)
	b.remove(files[10])
	b.scan()
	count(start, 0) // the user's own
}
