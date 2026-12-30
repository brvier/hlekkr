package fsys

import (
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// powerFS is a filesystem that loses everything it can in a crash, on a clock
// the test moves.
func powerFS(t *testing.T) (*MemFS, *time.Time) {
	t.Helper()
	clock := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	m := NewMemFS("power", func() time.Time { return clock })
	for _, name := range []string{"a/old.txt", "b/other.txt"} {
		if err := m.WriteFile(name, []byte("old content of "+name), clock); err != nil {
			t.Fatal(err)
		}
	}
	m.PowerCuts(func(int) int { return 0 })
	return m, &clock
}

// describe lists what the disk holds, in one line.
func describe(m *MemFS) string {
	var out []string
	for name, e := range m.Snapshot("") {
		switch {
		case e.Dir:
			out = append(out, name+"/")
		case e.Symlink:
			out = append(out, name+" -> "+e.Target)
		default:
			out = append(out, fmt.Sprintf("%s=%s", name, e.Data))
		}
	}
	slices.Sort(out)
	return strings.Join(out, ", ")
}

func do(t *testing.T, errs ...error) {
	t.Helper()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
}

// Without a sync, a power cut undoes every change of names; the sync of a
// directory keeps the changes made in it, and those only.
func TestPowerCutNames(t *testing.T) {
	const before = "a/, a/old.txt=old content of a/old.txt, b/, b/other.txt=old content of b/other.txt"
	for _, c := range []struct {
		name  string
		op    func(m *MemFS) error
		sync  string
		after string // with the sync; without it, as before
	}{
		{"rename", func(m *MemFS) error { return m.Rename("a/old.txt", "a/new.txt") }, "a",
			"a/, a/new.txt=old content of a/old.txt, b/, b/other.txt=old content of b/other.txt"},
		{"rename over", func(m *MemFS) error { return m.Rename("a/old.txt", "b/other.txt") }, "a",
			"a/, b/, b/other.txt=old content of a/old.txt"},
		{"rename over, other side", func(m *MemFS) error { return m.Rename("a/old.txt", "b/other.txt") }, "b",
			"a/, b/, b/other.txt=old content of a/old.txt"},
		{"exchange", func(m *MemFS) error { return m.Exchange("a/old.txt", "b/other.txt") }, "b",
			"a/, a/old.txt=old content of b/other.txt, b/, b/other.txt=old content of a/old.txt"},
		{"remove", func(m *MemFS) error { return m.Remove("a/old.txt") }, "a",
			"a/, b/, b/other.txt=old content of b/other.txt"},
		{"remove a tree", func(m *MemFS) error { return m.RemoveAll("a") }, ".",
			"b/, b/other.txt=old content of b/other.txt"},
		{"new directories", func(m *MemFS) error { return m.MkdirAll("c/d", 0o755) }, "c/d",
			before + ", c/, c/d/"},
		{"symlink", func(m *MemFS) error { return m.Symlink("target", "b/link") }, "b",
			"a/, a/old.txt=old content of a/old.txt, b/, b/link -> target, b/other.txt=old content of b/other.txt"},
	} {
		t.Run(c.name, func(t *testing.T) {
			for _, sync := range []bool{false, true} {
				m, _ := powerFS(t)
				do(t, c.op(m))
				want := before
				if sync {
					do(t, m.SyncDir(c.sync))
					want = c.after
				}
				m.Crash()
				if got := describe(m); got != want {
					t.Errorf("synced %v:\n got %s\nwant %s", sync, got, want)
				}
			}
		})
	}

	t.Run("another directory", func(t *testing.T) {
		m, _ := powerFS(t)
		do(t, m.Rename("a/old.txt", "a/new.txt"), m.SyncDir("b"))
		m.Crash()
		if got := describe(m); got != before {
			t.Errorf("the sync of b kept a change made in a: %s", got)
		}
	})
	t.Run("a directory emptied, then removed", func(t *testing.T) {
		// The removal can only be on the disk if what the directory held
		// has left it there too.
		m, _ := powerFS(t)
		do(t, m.Rename("a/old.txt", "b/old.txt"), m.Rmdir("a"), m.SyncDir("."))
		m.Crash()
		if got, want := describe(m), "b/, b/old.txt=old content of a/old.txt, b/other.txt=old content of b/other.txt"; got != want {
			t.Errorf("got %s\nwant %s", got, want)
		}
	})
}

// The disk receives the changes in their order, and those that waited long
// enough whatever happens.
func TestPowerCutKeepsTheFirstChanges(t *testing.T) {
	m, clock := powerFS(t)
	m.PowerCuts(func(n int) int {
		if n != 2 {
			t.Errorf("%d changes could be lost, want 2", n)
		}
		return 1
	})
	do(t, m.Mkdir("long ago", 0o755))
	*clock = clock.Add(writeback)
	do(t, m.Mkdir("first", 0o755), m.Mkdir("second", 0o755))
	m.Crash()
	got := describe(m)
	if !strings.Contains(got, "long ago/") || !strings.Contains(got, "first/") || strings.Contains(got, "second/") {
		t.Error(got)
	}
}

// Nothing syncs what the user writes: the file is then empty, or as it was.
func TestPowerCutContents(t *testing.T) {
	content := func(m *MemFS, name string) string {
		b, err := m.ReadFile(name)
		if err != nil {
			return err.Error()
		}
		return string(b)
	}
	rewrite := func(m *MemFS, sync bool) error {
		f, err := m.OpenFile("a/old.txt", os.O_WRONLY|os.O_TRUNC, 0)
		if err != nil {
			return err
		}
		defer f.Close()
		if _, err := f.Write([]byte("new")); err != nil || !sync {
			return err
		}
		return f.Sync()
	}

	m, clock := powerFS(t)
	do(t, m.WriteFile("a/old.txt", []byte("new"), *clock), m.SyncDir("a"))
	m.Crash()
	if got := content(m, "a/old.txt"); got != "" {
		t.Errorf("replaced, name synced but not the content: %q", got)
	}

	m, clock = powerFS(t)
	do(t, m.WriteFile("a/old.txt", []byte("new"), *clock))
	m.Crash()
	if got := content(m, "a/old.txt"); got != "old content of a/old.txt" {
		t.Errorf("replaced, nothing synced: %q", got)
	}

	m, clock = powerFS(t)
	do(t, m.WriteFile("a/old.txt", []byte("new"), *clock))
	*clock = clock.Add(writeback)
	m.Crash()
	if got := content(m, "a/old.txt"); got != "new" {
		t.Errorf("replaced long ago: %q", got)
	}

	m, _ = powerFS(t)
	do(t, rewrite(m, false))
	m.Crash()
	if got := content(m, "a/old.txt"); got != "old content of a/old.txt" {
		t.Errorf("rewritten in place, not synced: %q", got)
	}

	m, _ = powerFS(t)
	do(t, rewrite(m, true))
	m.Crash()
	if got := content(m, "a/old.txt"); got != "new" {
		t.Errorf("rewritten in place and synced: %q", got)
	}
}

// Attributes are durable once the file itself is synced, not its directory.
func TestPowerCutAttributes(t *testing.T) {
	for _, sync := range []bool{false, true} {
		m, clock := powerFS(t)
		was := entry(t, m, "a/old.txt")
		do(t, m.Chmod("a/old.txt", 0o600), m.Chtimes("a/old.txt", clock.Add(-time.Hour)), m.SyncDir("a"))
		if sync {
			f, err := m.Open("a/old.txt")
			do(t, err, f.Sync(), f.Close())
		}
		m.Crash()
		st := entry(t, m, "a/old.txt")
		if !sync && st != was {
			t.Errorf("not synced: %+v, was %+v", st, was)
		}
		if sync && (st.Mode() != fs.FileMode(0o600) || !st.ModTime().Equal(clock.Add(-time.Hour)) || ChangeTime(st) == ChangeTime(was)) {
			t.Errorf("synced: %+v", st)
		}
	}
}

// entry describes an entry, but for the number of its disk, which changes each
// time it is mounted.
func entry(t *testing.T, m *MemFS, name string) memInfo {
	t.Helper()
	st, err := m.Lstat(name)
	do(t, err)
	i := st.(memInfo)
	i.device = 0
	return i
}

// A file that is open tells whether its disk has been mounted again since.
func TestDeviceOfAnOpenFile(t *testing.T) {
	m, _ := powerFS(t)
	f, err := m.Open("a/old.txt")
	do(t, err)
	same := func() bool {
		was, err := f.Stat()
		do(t, err)
		now, err := m.Lstat("a/old.txt")
		do(t, err)
		return Device(was) != 0 && Device(was) == Device(now)
	}
	if !same() {
		t.Error("another disk, and nothing happened")
	}
	if m.Crash(); same() {
		t.Error("the same disk after a power cut")
	}
	if m.Restore(m.Copy()); same() {
		t.Error("the same disk once it is back")
	}
}

// A disk put back to a copy is as it was then, and later changes of either
// leave the other alone.
func TestCopyRestore(t *testing.T) {
	m, clock := powerFS(t)
	before, was := describe(m), entry(t, m, "a/old.txt")
	copied := m.Copy()
	do(t, m.WriteFile("a/old.txt", []byte("new"), *clock), m.Mkdir("c", 0o755))
	m.Restore(copied)
	if got := describe(m); got != before {
		t.Errorf("got %s\nwant %s", got, before)
	}
	if st := entry(t, m, "a/old.txt"); st != was {
		t.Errorf("%+v, was %+v", st, was)
	}
	do(t, m.WriteFile("a/old.txt", []byte("newer"), *clock))
	if st := entry(t, m, "a/old.txt"); ChangeTime(st) <= ChangeTime(was)+2 {
		t.Errorf("a change time comes back: %d after %d", ChangeTime(st), ChangeTime(was))
	}
	m.Restore(copied)
	m.Crash()
	if got := describe(m); got != before {
		t.Errorf("the second time: got %s\nwant %s", got, before)
	}
}
