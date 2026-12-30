package node

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hlekkr/core/brand"
	"hlekkr/core/config"
	"hlekkr/core/engine"
	"hlekkr/core/protocol"
)

// restarted stops n, changes its configuration file and starts it again.
func restarted(t *testing.T, n *tnode, change func(*config.Config)) *tnode {
	t.Helper()
	n.Stop()
	c, err := config.Load(n.paths.ConfigFile)
	must(t, err)
	change(c)
	must(t, c.Save(n.paths.ConfigFile))
	again, err := New(Options{Paths: n.paths, Log: quietLog(), DialBackoffMax: 200 * time.Millisecond,
		Session: protocol.SessionOptions{PingInterval: time.Second}})
	must(t, err)
	must(t, again.Start(context.Background()))
	t.Cleanup(again.Stop)
	return &tnode{Node: again, dir: n.dir, folder: n.folder}
}

func (n *tnode) put(t *testing.T, files ...string) {
	t.Helper()
	for _, name := range files {
		p := filepath.Join(n.folder, name)
		must(t, os.MkdirAll(filepath.Dir(p), 0o755))
		must(t, os.WriteFile(p, []byte("content of "+name), 0o644))
	}
}

func (n *tnode) holds(files ...string) bool {
	for _, name := range files {
		if readFile(filepath.Join(n.folder, name)) != "content of "+name {
			return false
		}
	}
	return true
}

func (n *tnode) problem(kind string) string {
	for _, p := range n.Status().Problems {
		if p.Kind == kind {
			return p.Message
		}
	}
	return ""
}

func (n *tnode) idle(t *testing.T) bool {
	t.Helper()
	st, err := n.Folder("f")
	return err == nil && st.State == engine.StateIdle && st.NeedFiles+st.NeedDeletions == 0
}

func bothConnected(t *testing.T, a, b *tnode) {
	t.Helper()
	waitFor(t, "connection", 20*time.Second, func() bool {
		return a.Model().Connected(b.ID()) && b.Model().Connected(a.ID())
	})
}

// TestExclusionAddedLater: files already shared, then excluded on a device,
// stay on the other, which neither waits for this device nor counts on it for
// them; nor is anything received here in the excluded directory.
func TestExclusionAddedLater(t *testing.T) {
	old := StallAfter
	StallAfter = time.Second
	t.Cleanup(func() { StallAfter = old })
	a, b := newTestNode(t, "alpha"), newTestNode(t, "beta")
	a.put(t, "doc.txt", "notes.log", "out/x.bin", "out/deep/y.bin")
	link(t, a, b)
	waitFor(t, "the files on beta", 30*time.Second, func() bool {
		return b.holds("doc.txt", "notes.log", "out/x.bin", "out/deep/y.bin")
	})
	b = restarted(t, b, func(c *config.Config) { c.Folders[0].Ignore = []string{"*.log", "out/"} })
	bothConnected(t, a, b)
	a.put(t, "new.txt", "out/later.bin", "later.log")
	must(t, a.Rescan("f"))
	waitFor(t, "the new file on beta", 30*time.Second, func() bool { return b.holds("new.txt") })
	waitFor(t, "alpha knowing what beta keeps", 30*time.Second, func() bool {
		page, err := a.FolderFiles("f", "", 0)
		must(t, err)
		on := map[string]int{}
		for _, fc := range page.Files {
			on[fc.Name] = len(fc.Trusted)
		}
		return on["doc.txt"] == 1 && on["new.txt"] == 1 && on["notes.log"]+on["out/x.bin"]+on["out/deep/y.bin"] == 0
	})
	waitFor(t, "both idle", 30*time.Second, func() bool { return a.idle(t) && b.idle(t) })
	if !a.holds("doc.txt", "notes.log", "out/x.bin", "out/deep/y.bin", "out/later.bin") || !b.holds("notes.log", "out/x.bin", "out/deep/y.bin") {
		t.Fatal("excluded files have been touched")
	}
	if b.holds("out/later.bin") || b.holds("later.log") {
		t.Fatal("received what is excluded")
	}
	if st, _ := b.Folder("f"); st.LocalFiles != 2 {
		t.Fatalf("beta counts %d files", st.LocalFiles)
	}
	if page, err := b.FolderFiles("f", "", 0); err != nil || len(page.Files) != 2 {
		t.Fatalf("beta lists %+v, %v", page.Files, err)
	}
	time.Sleep(2 * StallAfter)
	for _, n := range []*tnode{a, b} {
		if p := n.Status().Problems; len(p) != 0 {
			t.Fatalf("%s: %+v", n.Name(), p)
		}
	}

	// Not excluded any more: everything is the same again on both sides.
	b = restarted(t, b, func(c *config.Config) { c.Folders[0].Ignore = nil })
	waitFor(t, "the rest on beta", 30*time.Second, func() bool { return b.holds("out/later.bin", "later.log") })
	waitFor(t, "everything exchanged", 30*time.Second, func() bool { return a.Exchanged().Done && b.Exchanged().Done })
}

// TestExcludedFileIsNotWaitedFor: a phone's background synchronization ends
// although a device has excluded, since, files it had.
func TestExcludedFileIsNotWaitedFor(t *testing.T) {
	a, b := newTestNode(t, "alpha"), newTestNode(t, "beta")
	a.put(t, "doc.txt", "app.db")
	link(t, a, b)
	waitFor(t, "the files on beta", 30*time.Second, func() bool { return b.holds("doc.txt", "app.db") })
	b = restarted(t, b, func(c *config.Config) { c.Folders[0].Ignore = []string{"*.db"} })
	bothConnected(t, a, b)
	excluded := func() bool {
		fi, err := a.Folder("f")
		must(t, err)
		page, err := a.FolderFiles("f", "", 0)
		must(t, err)
		return fi.State == engine.StateIdle && len(page.Files) == 2 && page.Files[0].Name == "app.db" && len(page.Files[0].Trusted) == 0
	}
	waitFor(t, "alpha told of the exclusion", 30*time.Second, excluded)
	waitFor(t, "alpha done", 20*time.Second, func() bool { return a.Exchanged().Done })
	must(t, os.WriteFile(filepath.Join(a.folder, "app.db"), []byte("changed again"), 0o644))
	must(t, a.Rescan("f"))
	waitFor(t, "the change indexed", 20*time.Second, func() bool {
		page, err := a.FolderFiles("f", "", 0)
		return err == nil && page.Files[0].Size == int64(len("changed again"))
	})
	waitFor(t, "alpha done again", 20*time.Second, func() bool { return a.Exchanged().Done })
}

// TestUnusablePattern: a configuration with a pattern that cannot be followed
// stops its folder, which says why, and nothing else.
func TestUnusablePattern(t *testing.T) {
	n := newTestNode(t, "alpha")
	n.put(t, "secret.key")
	other := filepath.Join(n.dir, "other")
	must(t, n.AddFolder(config.Folder{ID: "f", Path: n.folder}))
	must(t, n.AddFolder(config.Folder{ID: "g", Path: other}))
	n = restarted(t, n, func(c *config.Config) {
		for i := range c.Folders {
			if c.Folders[i].ID == "f" {
				c.Folders[i].Ignore = []string{"*.{key,pem}"}
			}
		}
	})
	waitFor(t, "the other folder", 10*time.Second, func() bool {
		st, err := n.Folder("g")
		return err == nil && st.State == engine.StateIdle
	})
	if msg := n.problem("folder-error"); !strings.Contains(msg, "*.{key,pem}") {
		t.Fatalf("problems: %+v", n.Status().Problems)
	}
}

// TestAnotherDiskMounted: the disk of a folder is unmounted while the daemon
// runs, and its mount point is a directory the folder was set up in one day:
// nothing is deleted elsewhere nor written there, and the reason is shown.
func TestAnotherDiskMounted(t *testing.T) {
	a, b := newTestNode(t, "alpha"), newTestNode(t, "beta")
	a.put(t, "one.txt", "dir/two.txt", "dir/three.txt")
	link(t, a, b)
	waitFor(t, "the files on beta", 30*time.Second, func() bool { return b.holds("one.txt", "dir/two.txt", "dir/three.txt") })
	waitFor(t, "both idle", 30*time.Second, func() bool { return a.idle(t) && b.idle(t) })

	disk := b.folder + ".disk"
	must(t, os.Rename(b.folder, disk))
	b.put(t, "stray.txt")
	must(t, os.MkdirAll(filepath.Join(b.folder, brand.ReservedDir), 0o755))
	must(t, os.WriteFile(filepath.Join(b.folder, brand.MountMarker), []byte("folder f\n"), 0o644))
	must(t, b.Rescan("f"))
	waitFor(t, "the root missing on beta", 30*time.Second, func() bool {
		return strings.Contains(b.problem("root-missing"), "not the one that was synchronized")
	})
	a.put(t, "new.txt")
	must(t, a.Rescan("f"))
	waitFor(t, "beta hearing of the new file", 30*time.Second, func() bool {
		st, err := b.Folder("f")
		return err == nil && st.NeedFiles == 1
	})
	must(t, b.Rescan("f"))
	time.Sleep(time.Second)
	if !a.holds("one.txt", "dir/two.txt", "dir/three.txt") || a.holds("stray.txt") || b.holds("new.txt") {
		t.Fatal("the mount point was taken for the folder")
	}

	must(t, os.Rename(b.folder, b.folder+".bare"))
	must(t, os.Rename(disk, b.folder))
	must(t, b.Rescan("f"))
	waitFor(t, "the new file on beta", 30*time.Second, func() bool { return b.holds("one.txt", "new.txt") })
	waitFor(t, "no problem on beta", 30*time.Second, func() bool { return b.problem("root-missing") == "" })
}

// TestEmptyFolderIsNotMadeAgain: the directory of a folder that holds nothing
// yet, gone with its disk, is not made again.
func TestEmptyFolderIsNotMadeAgain(t *testing.T) {
	n := newTestNode(t, "alpha")
	must(t, n.AddFolder(config.Folder{ID: "f", Path: n.folder}))
	waitFor(t, "the folder", 10*time.Second, func() bool { return n.idle(t) })
	n.Stop()
	must(t, os.Rename(n.folder, n.folder+".disk"))
	n = restarted(t, n, func(*config.Config) {})
	waitFor(t, "the root missing", 10*time.Second, func() bool { return n.problem("root-missing") != "" })
	if _, err := os.Lstat(n.folder); !os.IsNotExist(err) {
		t.Fatalf("made again: %v", err)
	}
}

// TestMassDeletionInParts: files deleted in several times on a device are
// counted together on the other, and wait there for a confirmation of the
// number shown; the next ones wait for theirs.
func TestMassDeletionInParts(t *testing.T) {
	a, b := newTestNode(t, "alpha"), newTestNode(t, "beta")
	files := func(from, to int) (out []string) {
		for i := from; i < to; i++ {
			out = append(out, fmt.Sprintf("d%d/f%03d.txt", i%7, i))
		}
		return out
	}
	a.put(t, files(0, 200)...)
	link(t, a, b)
	waitFor(t, "the files on beta", 60*time.Second, func() bool { return b.holds(files(0, 200)...) })
	b = restarted(t, b, func(c *config.Config) { c.Folders[0].MassDeleteMax = 50 })
	bothConnected(t, a, b)
	remove := func(from, to int) {
		for _, name := range files(from, to) {
			must(t, os.Remove(filepath.Join(a.folder, name)))
		}
		must(t, a.Rescan("f"))
	}
	has := func(from, to int) int {
		n := 0
		for _, name := range files(from, to) {
			if b.holds(name) {
				n++
			}
		}
		return n
	}
	pending := func(want int) func() bool {
		return func() bool {
			st, err := b.Folder("f")
			return err == nil && st.PendingDeletions == want
		}
	}
	remove(0, 30)
	waitFor(t, "the first part", 30*time.Second, func() bool { return has(0, 30) == 0 })
	remove(30, 60)
	waitFor(t, "the second part waiting", 30*time.Second, pending(30))
	if has(30, 60) != 30 || b.problem("mass-deletion") == "" {
		t.Fatalf("%d files left, problems %+v", has(30, 60), b.Status().Problems)
	}
	if err := b.ConfirmDeletions("f", 29); err == nil {
		t.Fatal("confirmed a number that was not shown")
	}
	must(t, b.ConfirmDeletions("f", 30))
	waitFor(t, "the second part", 30*time.Second, func() bool { return has(30, 60) == 0 && pending(0)() })
	if err := b.ConfirmDeletions("f", 0); err == nil {
		t.Fatal("confirmed with nothing waiting")
	}
	remove(60, 120)
	waitFor(t, "the third part waiting", 30*time.Second, pending(60))
	if has(60, 120) != 60 {
		t.Fatalf("%d files left", has(60, 120))
	}
}

// TestSendOnlyFolderIsIdle: what others make of the files of a send-only folder
// is not waited for.
func TestSendOnlyFolderIsIdle(t *testing.T) {
	old := StallAfter
	StallAfter = time.Second
	t.Cleanup(func() { StallAfter = old })
	phone, hub := mobilePair(t)
	phone.put(t, "one.jpg", "two.jpg", "three.jpg")
	must(t, phone.AddFolder(config.Folder{ID: "f", Path: phone.folder, Type: "sendonly", Devices: []string{hub.ID().String()}}))
	must(t, hub.AddFolder(config.Folder{ID: "f", Path: hub.folder, Devices: []string{phone.ID().String()}}))
	waitFor(t, "the photos on the hub", 30*time.Second, func() bool { return hub.holds("one.jpg", "two.jpg", "three.jpg") })
	must(t, os.Remove(filepath.Join(hub.folder, "one.jpg")))
	hub.put(t, "album.txt")
	must(t, hub.Rescan("f"))
	waitFor(t, "the phone hearing of it", 30*time.Second, func() bool {
		r, err := phone.runner("f")
		must(t, err)
		fi, err := r.db.Remote(hub.ID(), "album.txt")
		return err == nil && fi != nil
	})
	time.Sleep(2 * StallAfter)
	if !phone.idle(t) || len(phone.Status().Problems) != 0 || !phone.Exchanged().Done {
		st, _ := phone.Folder("f")
		t.Fatalf("%+v, problems %+v, %+v", st, phone.Status().Problems, phone.Exchanged())
	}
	if !phone.holds("one.jpg", "two.jpg", "three.jpg") {
		t.Fatal("deleted on the phone")
	}
}
