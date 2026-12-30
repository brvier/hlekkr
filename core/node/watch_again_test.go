//go:build linux || darwin

package node

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/engine"
)

// indexed reports whether the folder's index has this name.
func indexed(n *tnode, folder, name string) bool {
	r, err := n.runner(folder)
	if err != nil {
		return false
	}
	fi, err := r.db.Local(name)
	return err == nil && fi != nil
}

// noticed writes a file in the folder once nothing moves there any more, and
// waits for it to be indexed: the periodic rescan would do it an hour later.
func noticed(t *testing.T, n *tnode, name string) {
	t.Helper()
	var scan, since time.Time
	waitFor(t, "a folder at rest", 60*time.Second, func() bool {
		f, _ := n.Folder("f")
		if f.State != engine.StateIdle || f.LastScan.IsZero() || !f.LastScan.Equal(scan) {
			scan, since = f.LastScan, time.Now()
			return false
		}
		return time.Since(since) > 3*debounceQuiet
	})
	must(t, os.WriteFile(filepath.Join(n.folder, name), []byte(name), 0o644))
	waitFor(t, name+" to be noticed", 40*time.Second, func() bool { return indexed(n, "f", name) })
}

// TestWatchedOnceTheRootIsBack: the disk of a folder is away when the daemon
// starts, or leaves while it runs, or another directory takes the place of
// the root. Changes are noticed as before once the root is there.
func TestWatchedOnceTheRootIsBack(t *testing.T) {
	a := newTestNode(t, "alpha")
	must(t, a.AddFolder(config.Folder{ID: "f", Path: a.folder}))
	noticed(t, a, "at first")
	away := a.folder + ".away"
	back := func() {
		t.Helper()
		waitFor(t, "the end of the problem", 60*time.Second, func() bool { return !hasProblem(a, "root-missing") })
	}

	addrs := a.ListenAddrs()
	a.Stop()
	must(t, os.Rename(a.folder, away))
	a = reopened(t, a, addrs)
	waitFor(t, "the missing root", 30*time.Second, func() bool { return hasProblem(a, "root-missing") })
	must(t, os.Rename(away, a.folder))
	back()
	noticed(t, a, "away at the start")

	must(t, os.Rename(a.folder, away))
	waitFor(t, "the missing root, without asking", 30*time.Second, func() bool { return hasProblem(a, "root-missing") })
	must(t, os.Rename(away, a.folder))
	back()
	noticed(t, a, "away and back")

	must(t, os.Rename(a.folder, away))
	if out, err := exec.Command("cp", "-a", away, a.folder).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	back()
	noticed(t, a, "replaced")
}

// TestWatchedThroughALink: the path of a folder may be a symbolic link, and
// lead elsewhere one day.
func TestWatchedThroughALink(t *testing.T) {
	a := newTestNode(t, "alpha")
	first, second := filepath.Join(a.dir, "first"), filepath.Join(a.dir, "second")
	must(t, os.Mkdir(first, 0o755))
	must(t, os.Symlink(first, a.folder))
	must(t, a.AddFolder(config.Folder{ID: "f", Path: a.folder}))
	noticed(t, a, "through the link")

	if out, err := exec.Command("cp", "-a", first, second).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	must(t, os.Remove(a.folder))
	must(t, os.Symlink(second, a.folder))
	must(t, a.Rescan("f")) // a link that changes says nothing to those who follow it
	waitFor(t, "a scan", 30*time.Second, func() bool { return indexed(a, "f", "through the link") })
	noticed(t, a, "through the other link")
}
