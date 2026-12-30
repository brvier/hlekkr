package node

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"hlekkr/core/config"
)

// inMountNamespace runs the test again in a user namespace of its own, where
// it may mount disks and lower the limits of inotify. It returns true there.
func inMountNamespace(t *testing.T) bool {
	t.Helper()
	if os.Getenv("HLEKKR_TEST_MOUNTNS") != "" {
		return true
	}
	if out, err := exec.Command("unshare", "-rm", "true").CombinedOutput(); err != nil {
		t.Skipf("no mount namespace: %v %s", err, out)
	}
	cmd := exec.Command("unshare", "-rm", os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v", "-test.count=1")
	cmd.Env = append(os.Environ(), "HLEKKR_TEST_MOUNTNS=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("in the namespace: %v\n%s", err, out)
	}
	return false
}

// TestWatchedOnceTheDiskIsMountedAgain: a disk really unmounted takes the
// watches with it. That is noticed at once, and the disk is watched again
// when it comes back.
func TestWatchedOnceTheDiskIsMountedAgain(t *testing.T) {
	if !inMountNamespace(t) {
		return
	}
	run := func(args ...string) {
		t.Helper()
		if out, err := exec.Command(args[0], args[1:]...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %v %s", args, err, out)
		}
	}
	a := newTestNode(t, "alpha")
	must(t, os.Mkdir(a.folder, 0o755))
	run("mount", "-t", "tmpfs", "disk", a.folder)
	t.Cleanup(func() { exec.Command("umount", "-l", a.folder).Run() })
	must(t, a.AddFolder(config.Folder{ID: "f", Path: a.folder}))
	noticed(t, a, "at first")

	copied := filepath.Join(a.dir, "disk") // what the disk holds when it comes back
	run("cp", "-a", a.folder, copied)
	// A scan that is under way holds the disk.
	waitFor(t, "the disk to be unmounted", 30*time.Second, func() bool { return exec.Command("umount", a.folder).Run() == nil })
	waitFor(t, "the missing root, without asking", 30*time.Second, func() bool { return hasProblem(a, "root-missing") })
	run("mount", "--bind", copied, a.folder)
	waitFor(t, "the end of the problem", 60*time.Second, func() bool { return !hasProblem(a, "root-missing") })
	noticed(t, a, "mounted again")
}

// TestNestedDiskIsWatched: a disk mounted in a directory of the folder is
// watched, whether it comes after the daemon has started or comes back, and what
// it brings is noticed without waiting for the periodic rescan. inotify says
// nothing of it.
func TestNestedDiskIsWatched(t *testing.T) {
	if !inMountNamespace(t) {
		return
	}
	run := func(args ...string) {
		t.Helper()
		if out, err := exec.Command(args[0], args[1:]...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %v %s", args, err, out)
		}
	}
	a := newTestNode(t, "alpha")
	disk := filepath.Join(a.folder, "my photos")
	must(t, os.MkdirAll(disk, 0o755))
	must(t, a.AddFolder(config.Folder{ID: "f", Path: a.folder}))
	noticed(t, a, "at first")

	// The disk is a new one each time: a file system that stays mounted
	// elsewhere stays watched.
	kept := filepath.Join(a.dir, "kept")
	must(t, os.MkdirAll(filepath.Join(kept, "album"), 0o755))
	t.Cleanup(func() { exec.Command("umount", "-l", disk).Run() })
	for i := range 2 {
		brought := fmt.Sprintf("brought%d", i)
		must(t, os.WriteFile(filepath.Join(kept, brought), nil, 0o644))
		full := filepath.Join(a.dir, fmt.Sprintf("disk%d", i))
		must(t, os.Mkdir(full, 0o755))
		run("mount", "-t", "tmpfs", "disk", full)
		run("cp", "-a", kept+"/.", full)
		// Not with mount --move: the one of util-linux 2.39 (Ubuntu 24.04)
		// moves the disk, then fails, for its table in /run/mount belongs
		// to the root outside the namespace.
		must(t, syscall.Mount(full, disk, "", syscall.MS_MOVE, ""))
		waitFor(t, "what the disk brings", 40*time.Second, func() bool { return indexed(a, "f", "my photos/"+brought) })
		noticed(t, a, fmt.Sprintf("my photos/album/written%d", i))
		run("cp", "-a", disk+"/.", kept)
		run("umount", disk)
	}
}

// TestWatchLimitIsShown: with more directories than the system watches, the
// folder says so once, goes on noticing what it can, and watches the others
// as soon as there is room.
func TestWatchLimitIsShown(t *testing.T) {
	if !inMountNamespace(t) {
		return
	}
	limit := func(n int) {
		t.Helper()
		if err := os.WriteFile("/proc/sys/user/max_inotify_watches", []byte(strconv.Itoa(n)), 0o644); err != nil {
			t.Skipf("the limit cannot be changed: %v", err)
		}
	}
	limit(30)
	a := newTestNode(t, "alpha")
	for i := range 20 {
		must(t, os.MkdirAll(filepath.Join(a.folder, fmt.Sprintf("dir%03d", i)), 0o755))
	}
	must(t, a.AddFolder(config.Folder{ID: "f", Path: a.folder}))
	noticed(t, a, "at first")
	if p := folderProblem(a, "f", "watch-unavailable"); p != nil {
		t.Fatalf("shown before the limit is reached: %+v", p)
	}

	// The limit is reached while the daemon runs.
	for i := range 80 {
		must(t, os.MkdirAll(filepath.Join(a.folder, fmt.Sprintf("later%03d", i)), 0o755))
	}
	waitFor(t, "the problem", 30*time.Second, func() bool {
		p := folderProblem(a, "f", "watch-unavailable")
		return p != nil && p.Level == StateWarning && strings.Contains(p.Message, "max_user_watches")
	})
	noticed(t, a, "in a watched directory")
	if errs := a.Events().Recent(1000, func(e Event) bool { return e.Type == "watch-error" }); len(errs) != 1 {
		t.Fatalf("%d events for one problem", len(errs))
	}

	// It is there when the daemon starts.
	addrs := a.ListenAddrs()
	a.Stop()
	a = reopened(t, a, addrs)
	waitFor(t, "the problem after a restart", 30*time.Second, func() bool { return hasProblem(a, "watch-unavailable") })
	noticed(t, a, "in a watched directory again")

	limit(10_000)
	must(t, a.Rescan("f"))
	waitFor(t, "the end of the problem", 30*time.Second, func() bool { return !hasProblem(a, "watch-unavailable") })
	noticed(t, a, "later079/in the last directory")
}

// TestWatcherAfterAnOverflow: more changes than the system keeps for a
// reader that is late. The directories made meanwhile are watched all the
// same.
func TestWatcherAfterAnOverflow(t *testing.T) {
	b, err := os.ReadFile("/proc/sys/fs/inotify/max_queued_events")
	must(t, err)
	queue, err := strconv.Atoi(strings.TrimSpace(string(b)))
	must(t, err)
	if queue > 100_000 {
		t.Skipf("a queue of %d events takes too long to fill", queue)
	}
	root := t.TempDir()
	events, late := make(chan struct{}, 1), make(chan struct{})
	w, err := startWatcher(root, excluding(t), func() {
		<-late
		signal(events)
	})
	must(t, err)
	defer w.Close()
	for i := range queue/2 + 1 { // three events each, or more
		must(t, os.WriteFile(filepath.Join(root, fmt.Sprintf("file%05d", i)), []byte("x"), 0o644))
	}
	sub := filepath.Join(root, "project", "src")
	must(t, os.MkdirAll(sub, 0o755))
	close(late)
	<-events
	quiet(events)
	if w.lost() {
		t.Fatal("the watcher is lost")
	}
	added, err := w.complete()
	must(t, err)
	if !added {
		t.Fatal("nothing was missed: the queue did not overflow")
	}
	must(t, os.WriteFile(filepath.Join(sub, "main.go"), []byte("x"), 0o644))
	select {
	case <-events:
	case <-time.After(30 * time.Second):
		t.Fatal("a change in a directory made during the overflow is not reported")
	}
	if added, err := w.complete(); added || err != nil {
		t.Fatalf("still incomplete: %v, %v", added, err)
	}
}

// TestWatcherOfADirectoryMadeReadable: a directory that cannot be read cannot
// be watched either, until its permissions change.
func TestWatcherOfADirectoryMadeReadable(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permissions do not stop root")
	}
	root := t.TempDir()
	closed := filepath.Join(root, "closed")
	must(t, os.MkdirAll(filepath.Join(closed, "below"), 0o755))
	must(t, os.Chmod(closed, 0))
	t.Cleanup(func() { os.Chmod(closed, 0o755) })
	events := make(chan struct{}, 1)
	w, err := startWatcher(root, excluding(t), func() { signal(events) })
	must(t, err)
	defer w.Close()
	must(t, os.Chmod(closed, 0o755))
	<-events
	quiet(events)
	must(t, os.WriteFile(filepath.Join(closed, "below", "file"), []byte("x"), 0o644))
	select {
	case <-events:
	case <-time.After(30 * time.Second):
		t.Fatal("a change in a directory made readable is not reported")
	}
}

// TestExcludedDirectoriesAreNotWatched: a directory of dependencies has more
// directories than all the rest, and the system only watches so many. One that
// was watched is no longer once it is excluded, or out of the folder.
func TestExcludedDirectoriesAreNotWatched(t *testing.T) {
	root := t.TempDir()
	in := func(name string) string { return filepath.Join(root, "folder", filepath.FromSlash(name)) }
	for i := range 50 {
		must(t, os.MkdirAll(in(fmt.Sprintf("app/node_modules/%d/lib", i)), 0o755))
	}
	w, err := startWatcher(in("."), excluding(t, "node_modules"), func() {})
	must(t, err)
	defer w.Close()
	const folder, modules = 2, 1 + 2*50
	watches := func(want int, when string) {
		t.Helper()
		count := func() int {
			w.mu.Lock()
			defer w.mu.Unlock()
			return len(w.dirs)
		}
		waitFor(t, fmt.Sprintf("%d directories to be watched, %s", want, when), 30*time.Second, func() bool { return count() == want })
	}
	at := in("app/node_modules")
	move := func(to string) {
		t.Helper()
		must(t, os.MkdirAll(filepath.Dir(to), 0o755))
		must(t, os.Rename(at, to))
		at = to
	}
	watches(folder, "at first")
	for _, away := range []string{at, filepath.Join(root, "elsewhere"), filepath.Join(at, "kept")} {
		move(in("vendor"))
		watches(folder+modules, "under a name that is synchronized")
		// Another one has that name before the watcher hears of it.
		move(in("moving"))
		must(t, os.MkdirAll(in("vendor/new"), 0o755))
		watches(folder+modules+2, "after a rename")
		must(t, os.RemoveAll(in("vendor")))
		move(away)
		watches(folder, "once away in "+away)
	}
}
