package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"hlekkr/core/brand"
	"hlekkr/core/index"
)

const day = 24 * time.Hour

// clean does what the daemon does at a start and every six hours, and says
// what is left in the trash.
func (n *tnode) clean() string {
	n.t.Helper()
	if err := n.f.CleanReserved(); err != nil {
		n.t.Fatal(err)
	}
	return strings.Join(slices.Sorted(slices.Values(trashContents(n))), " ")
}

// throw puts something in the trash, as a pull at that date does.
func (n *tnode) throw(at time.Time, content string) {
	n.t.Helper()
	name := trashDir + "/" + at.UTC().Format(stampLayout) + "/f"
	if err := n.fs.WriteFile(name, []byte(content), n.clock.now()); err != nil {
		n.t.Fatal(err)
	}
}

// emptied cleans once a day until the trash is empty, and returns on which day
// each thing went.
func (n *tnode) emptied() map[string]int {
	n.t.Helper()
	went := map[string]int{}
	for before, i := strings.Fields(n.clean()), 1; len(before) > 0; i++ {
		if i > 1000 {
			n.t.Fatalf("still in the trash after 1000 days: %v", before)
		}
		n.clock.t = n.clock.t.Add(day)
		left := strings.Fields(n.clean())
		for _, content := range before {
			if !slices.Contains(left, content) {
				went[content] = i
			}
		}
		before = left
	}
	return went
}

// TestTrashRetention: the trash is emptied by age, whatever the date of its
// directories and their number for one time, and never by a retention that
// makes no sense. What the user puts there is his.
func TestTrashRetention(t *testing.T) {
	clock := &testClock{t: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)}
	fill := func(n *tnode) {
		for _, d := range []string{"20260101-000000", "20260531-000000", "20260531-000000~1", "20990101-000000", "mine"} {
			n.fs.WriteFile(trashDir+"/"+d+"/f", []byte(d), clock.t)
		}
	}
	n := newNode(t, "n", clock, Config{TrashRetention: 30 * day})
	fill(n)
	all := n.clean()
	if strings.Count(all, " ") != 4 {
		t.Fatalf("left at first: %s", all)
	}
	for range 29 {
		clock.t = clock.t.Add(day)
		n.throw(clock.t, "later")
		if got := strings.ReplaceAll(n.clean(), " later", ""); got != all {
			t.Fatalf("left before the retention: %s", got)
		}
	}
	clock.t = clock.t.Add(day)
	if got := strings.ReplaceAll(n.clean(), " later", ""); got != "later mine" {
		t.Fatalf("left after the retention: %s", got)
	}

	n = newNode(t, "n", clock, Config{TrashRetention: -time.Hour})
	fill(n)
	for range 100 {
		clock.t = clock.t.Add(day)
		if got := n.clean(); got != all {
			t.Fatalf("left with a negative retention: %s", got)
		}
	}
}

// TestReservedDirectoriesAreClosed: the trash and the unfinished downloads hold
// files that the other users of the computer cannot reach where they belong,
// because of the directories above them. An earlier version left the reserved
// ones open: they are closed at the next cleaning, which a storage without
// permissions does not stop.
func TestReservedDirectoriesAreClosed(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b := newNode(t, "a", clock, Config{SyncPermissions: true}), newNode(t, "b", clock, Config{SyncPermissions: true, MaxBlockParallelism: 1})
	a.write("private/letters/one.txt", "secret")
	a.chmod("private", 0o700)
	syncAll(t, a, b)
	clock.tick()
	a.remove("private/letters/one.txt")
	a.write("private/big.bin", strings.Repeat("x", 3*index.BlockSize))
	a.scan()
	send(t, a, b)
	b.pull(&breakingSource{source: newSource(a), left: 1, broken: func() ([]byte, error) { return nil, errors.New("the device left") }})
	if got := trashContents(b); !slices.Equal(got, []string{"secret"}) {
		t.Fatalf("setup: in the trash: %q", got)
	}

	// closed counts what each directory holds, itself included, and tells what
	// the others can reach in it.
	closed := func() map[string]int {
		out := map[string]int{}
		for name, e := range b.fs.Snapshot("") {
			for _, dir := range []string{trashDir, tmpDir} {
				if name != dir && !strings.HasPrefix(name, dir+"/") {
					continue
				}
				out[dir]++
				if (e.Dir || dir == tmpDir) && e.Mode.Perm()&0o077 != 0 {
					t.Errorf("%s: %o", name, e.Mode.Perm())
				}
			}
		}
		return out
	}
	if got := closed(); got[trashDir] != 5 || got[tmpDir] != 2 {
		t.Fatalf("setup: %v", got)
	}
	reserved := []string{brand.ReservedDir, trashDir, tmpDir}
	for _, dir := range reserved {
		b.fs.Chmod(dir, 0o755)
	}
	b.clean()
	closed()
	for _, dir := range reserved {
		if mode := b.mode(dir); mode != 0o700 {
			t.Errorf("after a cleaning, %s: %o", dir, mode)
		}
		b.fs.Chmod(dir, 0o777)
	}
	b.failWhen(func(op, _ string) error {
		if op == "chmod" {
			return syscall.EPERM
		}
		return nil
	})
	for range tmpRetention/day + 1 {
		b.clean()
		clock.t = clock.t.Add(day)
	}
	if left := tmpNames(t, b); len(left) != 0 {
		t.Errorf("on a storage without permissions, the cleaning left %v", left)
	}
}

// TestTrashAndAWrongDate: a computer whose date is wrong for a while, at a
// start or for longer, deletes nothing before its time.
func TestTrashAndAWrongDate(t *testing.T) {
	const retention = 365
	setup := func(t *testing.T) *tnode {
		n := newNode(t, "n", &testClock{t: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)}, Config{TrashRetention: retention * day})
		n.clean()
		return n
	}
	for name, off := range map[string]time.Duration{"a year ahead": 366 * day, "seventy years ahead": 70 * 366 * day, "years late": -11 * 366 * day} {
		t.Run(name, func(t *testing.T) {
			n := setup(t)
			n.throw(n.clock.t, "before")
			n.clean()
			n.clock.t = n.clock.t.Add(off + time.Minute)
			for range 4 { // a day in all
				n.throw(n.clock.t, "meanwhile")
				if got := n.clean(); !strings.Contains(got, "before") || !strings.Contains(got, "meanwhile") {
					t.Fatalf("left while the date is wrong: %q", got)
				}
				n.clock.t = n.clock.t.Add(6 * time.Hour)
			}
			n.clock.t = n.clock.t.Add(-off)
			if got := n.clean(); strings.Count(got, "meanwhile") != 4 {
				t.Fatalf("left once the date is right: %q", got)
			}
			went := n.emptied()
			if d := went["before"]; d < retention-3 || d > retention {
				t.Errorf("what was thrown before is kept for %d days more", d)
			}
			if d := went["meanwhile"]; d < retention-3 || d > retention {
				t.Errorf("what was thrown meanwhile is kept for %d days more", d)
			}
		})
	}
	t.Run("at each start", func(t *testing.T) {
		n := setup(t)
		n.throw(n.clock.t, "f")
		n.clean()
		// Six years late, until the network gives the date.
		for i := range retention - 1 {
			n.clock.t = n.clock.t.Add(-6 * 366 * day)
			n.clean()
			n.clock.t = n.clock.t.Add(6 * 366 * day)
			if got := n.clean(); got != "f" {
				t.Fatalf("gone after %d days", i)
			}
			n.clock.t = n.clock.t.Add(day)
		}
		if d := n.emptied()["f"]; d > 2 {
			t.Errorf("kept for %d days more than the retention", d)
		}
	})
}

// TestTrashOfADeviceThatSeldomRuns: the days when it is not started do not
// count, but its trash is emptied in the end.
func TestTrashOfADeviceThatSeldomRuns(t *testing.T) {
	for _, c := range []struct {
		every time.Duration // from one start to the next, for less than six hours each
		want  int           // starts
	}{{12 * time.Hour, 60}, {day, 30}, {7 * day, 30}} {
		n := newNode(t, "n", &testClock{t: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)}, Config{TrashRetention: 30 * day})
		n.throw(n.clock.t, "f")
		starts := 0
		for n.clean() != "" {
			n.clock.t = n.clock.t.Add(c.every)
			n.restart(func(*Config) {})
			starts++
		}
		if starts != c.want {
			t.Errorf("started every %v: emptied after %d starts, want %d", c.every, starts, c.want)
		}
	}
}

// TestTrashOfAnEarlierVersion: what it dated by the clock of the computer
// keeps its age, but a week is left to it at least. An index that is lost
// knows of no age: it has nothing deleted sooner.
func TestTrashOfAnEarlierVersion(t *testing.T) {
	setup := func(t *testing.T) *tnode {
		n := newNode(t, "n", &testClock{t: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)}, Config{TrashRetention: 365 * day})
		for _, age := range []int{0, 100, 364, 1000} {
			n.throw(n.clock.t.Add(-time.Duration(age)*day), fmt.Sprint("aged", age))
		}
		n.throw(n.clock.t.Add(50*day), "future")
		return n
	}
	t.Run("updated", func(t *testing.T) {
		n := setup(t)
		n.db.Close()
		raw, err := sql.Open("sqlite3", "file:"+n.dbPath)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := raw.Exec(`DELETE FROM meta WHERE key='clock'; DROP TABLE kept`); err != nil {
			t.Fatal(err)
		}
		raw.Close()
		n.restart(func(*Config) {})
		want := map[string]int{"aged0": 365, "aged100": 265, "aged364": 7, "aged1000": 7, "future": 365}
		if went := n.emptied(); !maps.Equal(went, want) {
			t.Errorf("deleted on days %v, want %v", went, want)
		}
	})
	t.Run("lost", func(t *testing.T) {
		n := setup(t)
		n.newIndex()
		if err := n.f.Init(); err != nil {
			t.Fatal(err)
		}
		for content, went := range n.emptied() {
			if went != 365 {
				t.Errorf("%s: deleted on day %d", content, went)
			}
		}
	})
}

// TestEachPullHasItsOwnTrash: a computer that starts at the same date each
// time comes back to the time of an earlier pull. What it throws then is kept
// as long as anything else.
func TestEachPullHasItsOwnTrash(t *testing.T) {
	clock := &testClock{t: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)}
	a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{TrashRetention: 30 * day})
	a.write("letter.txt", "version 0")
	syncAll(t, a, b)
	boot := clock.t
	for i := range 40 {
		a.write("letter.txt", fmt.Sprint("version ", i+1))
		a.scan()
		send(t, a, b)
		b.clean()
		clock.t = boot
		if _, err := b.f.Pull(context.Background(), newSource(a)); err != nil {
			t.Fatal(err)
		}
		clock.t = boot.Add(time.Duration(i+1) * day)
		if left := b.clean(); !strings.Contains(left, fmt.Sprintf("version %d", i)) || i < 30 && !strings.Contains(left, "version 0") {
			t.Fatalf("day %d: %s", i, left)
		}
	}
	if left := b.clean(); strings.Contains(left, "version 5 ") {
		t.Fatalf("left at the end: %s", left)
	}
}
