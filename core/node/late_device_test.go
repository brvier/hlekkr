package node

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/index"
)

// TestNamesDeletedBeforeTheDeviceCame: a device that joins a folder, or that
// removed it and adds it again, never had what the others have deleted. What
// its user puts under one of these names is his, and everyone gets it.
func TestNamesDeletedBeforeTheDeviceCame(t *testing.T) {
	pc, laptop := newTestNode(t, "pc"), newTestNode(t, "laptop")
	defer func() {
		if t.Failed() {
			dump(t, pc, laptop)
		}
	}()
	photos := map[string]string{}
	for i := range 800 {
		photos[fmt.Sprintf("card/img_%04d.jpg", i)] = fmt.Sprintf("photo %d", i)
	}
	letter := map[string]string{"letter.odt": "Dear all"}
	put := func(n *tnode, files map[string]string) {
		t.Helper()
		for name, content := range files {
			p := filepath.Join(n.folder, name)
			must(t, os.MkdirAll(filepath.Dir(p), 0o755))
			must(t, os.WriteFile(p, []byte(content), 0o644))
		}
	}
	has := func(n *tnode, files map[string]string) bool {
		for name, content := range files {
			if readFile(filepath.Join(n.folder, name)) != content {
				return false
			}
		}
		return true
	}
	dir := func(n *tnode, name string) bool {
		st, err := os.Stat(filepath.Join(n.folder, name))
		return err == nil && st.IsDir()
	}
	counts := func(n *tnode, what string, done func(c index.Counts) bool) {
		t.Helper()
		waitFor(t, what, time.Minute, func() bool {
			r, err := n.runner("f")
			must(t, err)
			c, err := r.db.LocalCounts()
			must(t, err)
			return done(c)
		})
	}
	settled := func(what string) {
		t.Helper()
		waitFor(t, what, time.Minute, func() bool { return pc.Exchanged().Done && laptop.Exchanged().Done })
	}

	must(t, pc.AddFolder(config.Folder{ID: "f", Path: pc.folder}))
	must(t, os.MkdirAll(filepath.Join(pc.folder, "New folder"), 0o755))
	put(pc, letter)
	put(pc, photos)
	must(t, pc.Rescan("f"))
	counts(pc, "the files recorded", func(c index.Counts) bool { return c.Files == 801 && c.Directories == 2 })
	must(t, os.Rename(filepath.Join(pc.folder, "New folder"), filepath.Join(pc.folder, "Bills")))
	must(t, os.Remove(filepath.Join(pc.folder, "letter.odt")))
	must(t, os.RemoveAll(filepath.Join(pc.folder, "card")))
	must(t, pc.Rescan("f"))
	counts(pc, "the deletions recorded", func(c index.Counts) bool { return c.Files == 0 && c.Directories == 1 && c.Deleted == 803 })

	for _, p := range [][2]*tnode{{pc, laptop}, {laptop, pc}} {
		must(t, p[0].AddPeer(config.Peer{ID: p[1].ID().String(), Name: p[1].Name(), Addresses: p[1].ListenAddrs()}))
	}
	must(t, pc.ShareFolder("f", laptop.ID()))
	must(t, laptop.AddFolder(config.Folder{ID: "f", Path: laptop.folder, Devices: []string{pc.ID().String()}}))
	counts(laptop, "what the pc has, and has deleted", func(c index.Counts) bool { return c.Directories == 1 && c.Deleted == 803 })
	must(t, os.Mkdir(filepath.Join(laptop.folder, "New folder"), 0o755))
	put(laptop, letter)
	put(laptop, photos)
	waitFor(t, "what the laptop has on the pc", 5*time.Minute, func() bool {
		return dir(pc, "New folder") && has(pc, letter) && has(pc, photos)
	})
	settled("everything exchanged")
	if !dir(laptop, "New folder") || !has(laptop, letter) || !has(laptop, photos) {
		t.Fatal("gone from the laptop")
	}

	// The laptop starts again with an index that knows nothing.
	must(t, os.Remove(filepath.Join(pc.folder, "letter.odt")))
	waitFor(t, "the letter gone from the laptop", time.Minute, func() bool { return !has(laptop, letter) })
	settled("the deletion exchanged")
	must(t, laptop.RemoveFolder("f"))
	must(t, laptop.AddFolder(config.Folder{ID: "f", Path: laptop.folder, Devices: []string{pc.ID().String()}}))
	counts(laptop, "the folder read again", func(c index.Counts) bool { return c.Files == 800 && c.Deleted == 1 })
	put(laptop, letter)
	waitFor(t, "the letter on the pc", time.Minute, func() bool { return has(pc, letter) })
	settled("the letter exchanged")
	if !has(laptop, letter) || !has(laptop, photos) || !has(pc, photos) {
		t.Fatal("gone from a device")
	}
}

// TestNamesDeletedBeforeTheRestoration: a device restored from an untrusted
// node only knows from it what had been deleted. A directory and a file made
// again under these names stay, and are saved like the others.
func TestNamesDeletedBeforeTheRestoration(t *testing.T) {
	a, node := newBackup(t, config.Folder{ID: "docs", Label: "Documents"})
	saved := func(files, deleted int) {
		t.Helper()
		waitFor(t, fmt.Sprintf("%d entries on the node, %d of them deletions", files+deleted, deleted), time.Minute, func() bool {
			st, err := node.Folder("docs")
			return err == nil && st.Vault != nil && st.Vault.Entries == files+deleted && st.Vault.Deleted == deleted && st.Vault.Needed == 0
		})
	}
	report := filepath.Join("2024", "report.txt")
	root := filepath.Join(a.dir, "folders", "docs")
	must(t, os.Mkdir(filepath.Join(root, "2024"), 0o755))
	must(t, os.WriteFile(filepath.Join(root, report), []byte("the report"), 0o644))
	must(t, a.Rescan("docs"))
	saved(3, 0)
	must(t, os.RemoveAll(filepath.Join(root, "2024")))
	must(t, a.Rescan("docs"))
	saved(1, 2)
	text := printSheet(t, a, node)
	a.Stop()

	d := newTestNode(t, "new")
	res, err := d.Restore(text, filepath.Join(d.dir, "restore"))
	must(t, err)
	restoredFile(t, res, "docs")
	waitFor(t, "the end of the restoration", time.Minute, func() bool { return d.Exchanged().Done })
	root = res.Folders["docs"]
	must(t, os.Mkdir(filepath.Join(root, "2024"), 0o755))
	saved(2, 1)
	must(t, os.WriteFile(filepath.Join(root, report), []byte("the report"), 0o644))
	saved(3, 0)
	waitFor(t, "everything exchanged", time.Minute, func() bool { return d.Exchanged().Done })
	if readFile(filepath.Join(root, report)) != "the report" {
		t.Fatal("gone from the restored device")
	}
}
