package node

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/engine"
)

// folderProblem is the problem of this kind that n shows for a folder, if any.
func folderProblem(n *tnode, folder, kind string) *Problem {
	for _, p := range n.Status().Problems {
		if p.Folder == folder && p.Kind == kind {
			return &p
		}
	}
	return nil
}

// configured gives n a folder that is already in its configuration, as the
// daemon finds it when it starts: AddFolder would leave nothing of one that
// cannot be opened.
func configured(t *testing.T, n *tnode, f config.Folder) {
	t.Helper()
	n.cfgMu.Lock()
	c, err := n.updateConfig(func(c *config.Config) error {
		c.Folders = append(c.Folders, f)
		return nil
	})
	var k *keeper
	if err == nil {
		fc, _ := c.Folder(f.ID)
		k = n.keepFolder(*fc)
	}
	n.cfgMu.Unlock()
	must(t, err)
	n.settle(time.Minute, k)
}

// readOnlyDir makes a directory in which nothing can be created until the
// returned function is called.
func readOnlyDir(t *testing.T, path string) func() {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("permissions do not stop root")
	}
	must(t, os.MkdirAll(path, 0o755))
	must(t, os.Chmod(path, 0o555))
	restore := func() { os.Chmod(path, 0o755) }
	t.Cleanup(restore)
	return restore
}

// refuseWrites makes a folder's index refuse to record anything in the given
// tables, as on a full disk, until the returned function is called.
func refuseWrites(t *testing.T, n *tnode, folder string, tables ...string) func() {
	t.Helper()
	db, err := sql.Open("sqlite3", "file:"+n.dbPath(folder)+"?_pragma=busy_timeout(10000)")
	must(t, err)
	t.Cleanup(func() { db.Close() })
	for _, table := range tables {
		_, err := db.Exec(`CREATE TRIGGER full_` + table + ` BEFORE INSERT ON ` + table +
			` BEGIN SELECT RAISE(FAIL, 'database or disk is full'); END`)
		must(t, err)
	}
	return func() {
		for _, table := range tables {
			_, err := db.Exec(`DROP TRIGGER full_` + table)
			must(t, err)
		}
	}
}

// TestFolderOpensOnceItsCauseIsGone: a folder that could not be opened when
// the daemon started (its disk was mounted read-only) opens without a restart
// nor being added again, by itself and at once on a rescan.
func TestFolderOpensOnceItsCauseIsGone(t *testing.T) {
	a := newTestNode(t, "alpha")
	disk := filepath.Join(a.dir, "disk")
	restore := readOnlyDir(t, disk)
	for _, id := range []string{"asked", "alone"} {
		configured(t, a, config.Folder{ID: id, Path: filepath.Join(disk, id)})
		if p := folderProblem(a, id, "folder-error"); p == nil || !strings.Contains(p.Message, "permission denied") {
			t.Fatalf("folder %s is not shown in error: %+v", id, p)
		}
		if err := a.Rescan(id); err == nil {
			t.Fatalf("the rescan of %s, which still cannot be opened, is accepted", id)
		}
	}
	restore()
	must(t, a.Rescan("asked"))
	waitFor(t, "the folder asked for", 30*time.Second, func() bool {
		f, err := a.Folder("asked")
		return err == nil && f.State == engine.StateIdle && !f.LastScan.IsZero()
	})
	waitFor(t, "the other one, without asking", 60*time.Second, func() bool {
		f, err := a.Folder("alone")
		return err == nil && f.State == engine.StateIdle && !f.LastScan.IsZero()
	})
	if ps := a.Status().Problems; len(ps) != 0 {
		t.Fatalf("problems left: %+v", ps)
	}
}

// TestFolderThatCannotOpenIsDescribed: such a folder keeps its label, its
// type, its path and its devices in the state, and its error is the current
// one, not the one of the first attempt.
func TestFolderThatCannotOpenIsDescribed(t *testing.T) {
	a := newTestNode(t, "alpha")
	disk := filepath.Join(a.dir, "project-roots") // "root" in a path says nothing about the root
	readOnlyDir(t, disk)
	index := a.dbPath("docs")
	must(t, os.MkdirAll(index, 0o700)) // a directory where the index should be
	configured(t, a, config.Folder{ID: "docs", Label: "Documents", Type: "receiveonly", Path: filepath.Join(disk, "docs")})
	first := folderProblem(a, "docs", "folder-error")
	if first == nil {
		t.Fatalf("the folder is not shown in error: %+v", a.Status().Problems)
	}
	fs := a.Folders()
	if len(fs) != 1 {
		t.Fatalf("folders: %+v", fs)
	}
	f := fs[0]
	if f.State != engine.StateError || f.Label != "Documents" || f.Type != "receiveonly" ||
		f.Path != filepath.Join(disk, "docs") || f.Network != config.NetworkAny {
		t.Fatalf("the folder is not described: %+v", f)
	}
	if f.Devices == nil || f.Errors == nil || f.Conflicts == nil {
		t.Fatalf("a list is missing: %+v", f)
	}
	if one, err := a.Folder("docs"); err != nil || one.Label != "Documents" {
		t.Fatalf("the folder alone: %+v, %v", one, err)
	}

	// The cause changes: the index can be made, the folder cannot.
	must(t, os.Remove(index))
	if err := a.Rescan("docs"); err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("the rescan returns %v, an error of the past", err)
	}
	if p := folderProblem(a, "docs", "folder-error"); p == nil || !strings.Contains(p.Message, "permission denied") {
		t.Fatalf("the problem shown is not the present one: %+v (first: %+v)", p, first)
	}
	if p := folderProblem(a, "docs", "root-missing"); p != nil {
		t.Fatalf("shown as an unmounted disk: %+v", p)
	}
}

// TestIndexThatCannotBeWrittenIsReported: on a full disk the changes made
// here are not recorded, so not sent. The folder says so for as long as it
// lasts, then catches up by itself.
func TestIndexThatCannotBeWrittenIsReported(t *testing.T) {
	a, b := newTestNode(t, "alpha"), newTestNode(t, "beta")
	link(t, a, b)
	must(t, os.WriteFile(filepath.Join(a.folder, "before"), []byte("1"), 0o644))
	waitFor(t, "a first file", 30*time.Second, func() bool { return readFile(filepath.Join(b.folder, "before")) == "1" })

	allow := refuseWrites(t, a, "f", "local")
	must(t, os.WriteFile(filepath.Join(a.folder, "important"), []byte("2"), 0o644))
	waitFor(t, "the failure shown", 30*time.Second, func() bool {
		p := folderProblem(a, "f", "folder-error")
		return p != nil && strings.Contains(p.Message, "database or disk is full")
	})
	// It stays shown between two attempts, and during them, also when beta
	// has something to say meanwhile: that is received, or found to be here.
	r, err := a.runner("f")
	must(t, err)
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		r.requestPull()
		if st := a.Status(); st.State != StateError {
			t.Fatalf("the state is %q while nothing can be recorded", st.State)
		}
	}
	allow()
	waitFor(t, "the file, once the disk has room", 60*time.Second, func() bool {
		return readFile(filepath.Join(b.folder, "important")) == "2"
	})
	waitFor(t, "the end of the problem", 30*time.Second, func() bool { return folderProblem(a, "f", "folder-error") == nil })
}

// TestReceptionThatCannotBeRecordedIsReported: the same on the receiving
// side. The connection stays, since the other folders need it, and what could
// not be recorded is asked for again.
func TestReceptionThatCannotBeRecordedIsReported(t *testing.T) {
	a, b := newTestNode(t, "alpha"), newTestNode(t, "beta")
	link(t, a, b)
	for _, p := range [][2]*tnode{{a, b}, {b, a}} {
		must(t, p[0].AddFolder(config.Folder{ID: "g", Path: p[0].folder + "-g", Devices: []string{p[1].ID().String()}}))
	}
	must(t, os.WriteFile(filepath.Join(a.folder, "before"), []byte("1"), 0o644))
	must(t, os.WriteFile(filepath.Join(a.folder+"-g", "before"), []byte("1"), 0o644))
	waitFor(t, "a first file in both folders", 30*time.Second, func() bool {
		return readFile(filepath.Join(b.folder, "before")) == "1" && readFile(filepath.Join(b.folder+"-g", "before")) == "1"
	})
	connections := connectedEvents(b)

	allow := refuseWrites(t, b, "f", "local", "remote", "remote_state", "need")
	must(t, os.WriteFile(filepath.Join(a.folder, "important"), []byte("2"), 0o644))
	waitFor(t, "the failure shown", 30*time.Second, func() bool {
		p := folderProblem(b, "f", "folder-error")
		return p != nil && strings.Contains(p.Message, "database or disk is full")
	})
	must(t, os.WriteFile(filepath.Join(a.folder+"-g", "other"), []byte("3"), 0o644))
	waitFor(t, "a file of the other folder", 30*time.Second, func() bool {
		return readFile(filepath.Join(b.folder+"-g", "other")) == "3"
	})
	if n := connectedEvents(b) - connections; n != 0 {
		t.Fatalf("%d new connections: the session was cut", n)
	}
	if folderProblem(b, "f", "folder-error") == nil {
		t.Fatal("the failure is no longer shown while it lasts")
	}
	allow()
	waitFor(t, "the file, once the disk has room", 60*time.Second, func() bool {
		return readFile(filepath.Join(b.folder, "important")) == "2"
	})
	waitFor(t, "the end of the problem", 30*time.Second, func() bool { return folderProblem(b, "f", "folder-error") == nil })
	if n := connectedEvents(b) - connections; n != 0 {
		t.Fatalf("%d new connections: the session was cut", n)
	}
}

// TestUnreadableRootIsReported: the root is there but cannot be listed, so no
// scan succeeds.
func TestUnreadableRootIsReported(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permissions do not stop root")
	}
	a := newTestNode(t, "alpha")
	must(t, a.AddFolder(config.Folder{ID: "f", Path: a.folder}))
	waitFor(t, "a first scan", 30*time.Second, func() bool {
		f, err := a.Folder("f")
		return err == nil && !f.LastScan.IsZero()
	})
	must(t, os.Chmod(a.folder, 0o300)) // enters, cannot list
	t.Cleanup(func() { os.Chmod(a.folder, 0o755) })
	must(t, a.Rescan("f"))
	waitFor(t, "the failure shown", 30*time.Second, func() bool { return a.Status().State == StateError })
	must(t, os.Chmod(a.folder, 0o755))
	waitFor(t, "the end of the problem", 60*time.Second, func() bool { return a.Status().State == StateOK })
}

// TestPausedWithoutItsDisk: a folder is paused, and its disk is unplugged. That
// is no error, whether the daemon was running then or not. It is one again once
// the folder is resumed without its disk.
func TestPausedWithoutItsDisk(t *testing.T) {
	a := newTestNode(t, "alpha")
	must(t, a.AddFolder(config.Folder{ID: "f", Path: a.folder}))
	must(t, os.WriteFile(filepath.Join(a.folder, "file"), []byte("content"), 0o644))
	must(t, a.Rescan("f"))
	waitFor(t, "a first scan", 60*time.Second, func() bool { return indexed(a, "f", "file") })
	away := a.folder + ".away"
	must(t, os.Rename(a.folder, away))
	must(t, a.Rescan("f"))
	waitFor(t, "the missing disk", 60*time.Second, func() bool { return hasProblem(a, "root-missing") })
	calm := func(when string) {
		t.Helper()
		f, err := a.Folder("f")
		must(t, err)
		if st := a.Status(); f.State != engine.StateIdle || f.Error != "" || !f.Paused || st.State != StateOK {
			t.Errorf("%s: %s %q, paused: %v, the device: %s %+v", when, f.State, f.Error, f.Paused, st.State, st.Problems)
		}
	}
	must(t, a.SetPaused("f", true))
	calm("paused without its disk")
	addrs := a.ListenAddrs()
	a.Stop()
	a = reopened(t, a, addrs)
	calm("started without its disk")
	must(t, a.SetPaused("f", false))
	waitFor(t, "the missing disk again", 60*time.Second, func() bool { return hasProblem(a, "root-missing") })
	must(t, os.Rename(away, a.folder))
	must(t, a.Rescan("f"))
	waitFor(t, "the folder at rest", 60*time.Second, func() bool {
		f, _ := a.Folder("f")
		return f.State == engine.StateIdle && a.Status().State == StateOK
	})
}
