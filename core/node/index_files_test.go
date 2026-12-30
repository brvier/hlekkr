package node

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hlekkr/core/config"
)

// sharedFiles links two devices by folder "f" and waits until both have the
// three files.
func sharedFiles(t *testing.T) (a, b *tnode) {
	t.Helper()
	a, b = newTestNode(t, "alpha"), newTestNode(t, "beta")
	link(t, a, b)
	for _, name := range []string{"one.txt", "two.txt", "three.txt"} {
		must(t, os.WriteFile(filepath.Join(a.folder, name), []byte(name), 0o600))
	}
	waitFor(t, "the files on beta", 20*time.Second, func() bool { return hasFiles(b.folder) })
	waitFor(t, "beta to be up to date", 20*time.Second, func() bool {
		st, err := b.Folder("f")
		return err == nil && st.LocalFiles == 3 && st.NeedFiles == 0
	})
	return a, b
}

func hasFiles(dir string) bool {
	for _, name := range []string{"one.txt", "two.txt", "three.txt"} {
		if readFile(filepath.Join(dir, name)) != name {
			return false
		}
	}
	return true
}

// copyIndexes copies the databases of a node to another directory, or back.
func copyIndexes(t *testing.T, from, to string) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(from, "*.db*"))
	must(t, err)
	if len(files) == 0 {
		t.Fatalf("no index in %s", from)
	}
	for _, f := range files {
		must(t, os.WriteFile(filepath.Join(to, filepath.Base(f)), []byte(readFile(f)), 0o600))
	}
}

// TestFolderAddedAgainIsMerged: what is deleted from the directory of a folder
// that was removed is nobody else's business. When the folder is added again
// the files come back from the other device, even if the removal was
// interrupted before the end, or the index came back with a power cut.
func TestFolderAddedAgainIsMerged(t *testing.T) {
	for _, place := range []string{"sync", "elsewhere"} {
		t.Run(place, func(t *testing.T) {
			a, b := sharedFiles(t)
			b.Stop()
			index, saved := filepath.Join(b.dir, "state", "index"), t.TempDir()
			copyIndexes(t, index, saved)
			b = restart(t, b)
			must(t, b.RemoveFolder("f"))
			copyIndexes(t, saved, index)
			must(t, os.Remove(filepath.Join(b.folder, "one.txt")))
			must(t, os.Remove(filepath.Join(b.folder, "two.txt")))

			path := filepath.Join(b.dir, place)
			must(t, b.AddFolder(config.Folder{ID: "f", Path: path, Devices: []string{a.ID().String()}}))
			waitFor(t, "the files on beta again", 20*time.Second, func() bool { return hasFiles(path) })
			if !hasFiles(a.folder) {
				t.Error("deleted on alpha")
			}
		})
	}
}

// TestFolderPutBackByHandIsMerged: the same with a folder taken out of
// config.toml, and put back there later.
func TestFolderPutBackByHandIsMerged(t *testing.T) {
	a, b := sharedFiles(t)
	var block string
	b = reopen(t, b, func(toml string) string {
		head, tail, _ := strings.Cut(toml, "[[folders]]")
		block = "[[folders]]" + tail
		return head
	})
	if _, err := b.Folder("f"); err == nil {
		t.Fatal("still there")
	}
	must(t, os.Remove(filepath.Join(b.folder, "one.txt")))
	must(t, os.Remove(filepath.Join(b.folder, "two.txt")))
	b = reopen(t, b, func(toml string) string { return toml + block })
	waitFor(t, "the files on beta again", 20*time.Second, func() bool { return hasFiles(b.folder) })
	if !hasFiles(a.folder) {
		t.Error("deleted on alpha")
	}
}

// TestIndexesOutliveALostConfiguration: the folders are not removed because
// config.toml is not there, on a disk that is not mounted for instance.
func TestIndexesOutliveALostConfiguration(t *testing.T) {
	a := newTestNode(t, "alpha")
	must(t, a.AddFolder(config.Folder{ID: "docs", Path: a.folder}))
	a.Stop()
	index := a.dbPath("docs")
	whole := readFile(a.paths.ConfigFile)
	must(t, os.Remove(a.paths.ConfigFile))
	a.dropStrayIndexes(&config.Config{})
	if !exists(index) {
		t.Fatal("deleted, although the configuration is missing")
	}
	must(t, os.WriteFile(a.paths.ConfigFile, nil, 0o600))
	a.dropStrayIndexes(&config.Config{})
	if !exists(index) {
		t.Fatal("deleted, although the configuration is empty")
	}
	must(t, os.WriteFile(a.paths.ConfigFile, []byte(whole), 0o600))
	a.dropStrayIndexes(a.Config())
	if !exists(index) {
		t.Fatal("the index of a folder in use is deleted")
	}
}

// TestIndexThatCannotBeDeleted: the user is told, and the folder is not added
// again over it.
func TestIndexThatCannotBeDeleted(t *testing.T) {
	a := newTestNode(t, "alpha")
	must(t, a.AddFolder(config.Folder{ID: "docs", Path: a.folder}))
	index := a.dbPath("docs")
	// A directory that is not empty stands for a file that cannot be deleted.
	inTheWay := index + "-shm"
	a.Stop()
	os.Remove(inTheWay)
	must(t, os.MkdirAll(filepath.Join(inTheWay, "x"), 0o700))
	a = restart(t, a)
	if err := a.RemoveFolder("docs"); !errors.Is(err, ErrInternal) {
		t.Errorf("removed: %v", err)
	}
	if _, ok := a.Config().Folder("docs"); ok {
		t.Error("still in the configuration")
	}
	if err := a.AddFolder(config.Folder{ID: "docs", Path: a.folder}); !errors.Is(err, ErrInternal) {
		t.Errorf("added again: %v", err)
	}
	must(t, os.RemoveAll(inTheWay))
	must(t, a.AddFolder(config.Folder{ID: "docs", Path: a.folder}))
}

// vaultEntries is the number of files in the vault "f" of a node, -1 without
// that vault.
func vaultEntries(node *tnode) int {
	st, err := node.Folder("f")
	if err != nil || st.Vault == nil {
		return -1
	}
	return st.Vault.Entries
}

// sealedFile gives an untrusted node the vault of folder "f", with one file,
// and stops the device that sent it.
func sealedFile(t *testing.T) (node *tnode, vault config.Folder) {
	t.Helper()
	a, node := newTestNode(t, "alpha"), newTestNode(t, "vps")
	adoptUntrusted(t, a, node)
	must(t, os.WriteFile(filepath.Join(a.folder, "one.txt"), []byte("1"), 0o600))
	waitFor(t, "the sealed file on the node", 20*time.Second, func() bool { return vaultEntries(node) == 1 })
	a.Stop()
	return node, config.Folder{ID: "f", Type: "vault", Devices: []string{a.ID().String()}}
}

// TestRemovedVaultOutlivesItsDisk: the blocks of the vaults may be on a disk
// of their own. While it is not mounted, the entries of a removed vault are
// not taken for the index of a folder.
func TestRemovedVaultOutlivesItsDisk(t *testing.T) {
	node, vault := sealedFile(t)
	must(t, node.RemoveFolder("f"))
	node.Stop()
	blocks := filepath.Join(node.paths.StateDir, "vault")
	must(t, os.Rename(blocks, blocks+".unmounted"))
	node = restart(t, node)
	node.Stop()
	must(t, os.Rename(blocks+".unmounted", blocks))
	node = restart(t, node)
	must(t, node.AddFolder(vault))
	if n := vaultEntries(node); n != 1 {
		t.Errorf("%d entries in the vault added again", n)
	}
}

// TestVaultMakesRoomForFolder: an untrusted node becomes a trusted device. The
// entries of its vault, which may describe the only copies left, neither stop
// the folder from being opened nor disappear with it.
func TestVaultMakesRoomForFolder(t *testing.T) {
	node, vault := sealedFile(t)
	ordinary := config.Folder{ID: "f", Path: node.folder}
	for range 2 {
		must(t, node.RemoveFolder("f"))
		must(t, node.AddFolder(ordinary))
		must(t, os.WriteFile(filepath.Join(node.folder, "two.txt"), []byte("2"), 0o600))
		waitFor(t, "the folder to be scanned", 20*time.Second, func() bool {
			st, err := node.Folder("f")
			return err == nil && st.LocalFiles == 1
		})
		node = restart(t, node)
		must(t, node.RemoveFolder("f"))
		must(t, node.AddFolder(vault))
		if n := vaultEntries(node); n != 1 {
			t.Fatalf("%d entries in the vault added again", n)
		}
	}
}

// TestDatabaseMovedInTwoSteps: the journal of a database holds changes of it.
// Interrupted between the two, the move ends the next time. It never replaces
// another database.
func TestDatabaseMovedInTwoSteps(t *testing.T) {
	dir := t.TempDir()
	from, to := filepath.Join(dir, "a", "f.db"), filepath.Join(dir, "b", "f.db")
	must(t, os.MkdirAll(filepath.Dir(from), 0o700))
	must(t, os.MkdirAll(filepath.Dir(to), 0o700))
	must(t, os.WriteFile(from, []byte("database"), 0o600))
	must(t, os.WriteFile(to+"-wal", []byte("journal"), 0o600)) // moved before the interruption
	must(t, moveDatabase(from, to))
	if readFile(to) != "database" || readFile(to+"-wal") != "journal" || exists(from) {
		t.Errorf("database %s, journal %s", readFile(to), readFile(to+"-wal"))
	}
	must(t, os.WriteFile(from, []byte("another"), 0o600))
	if err := moveDatabase(from, to); err == nil || readFile(to) != "database" || readFile(from) != "another" {
		t.Errorf("%v: %s, %s", err, readFile(to), readFile(from))
	}
}
