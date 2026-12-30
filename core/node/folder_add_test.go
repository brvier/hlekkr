package node

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hlekkr/core/config"
)

// reopen stops a node, edits its config.toml as a user does and starts a new
// node on the same files.
func reopen(t *testing.T, a *tnode, edit func(toml string) string) *tnode {
	t.Helper()
	a.Stop()
	before := readFile(a.paths.ConfigFile)
	after := edit(before)
	if after == before {
		t.Fatalf("nothing edited in %s", before)
	}
	must(t, os.WriteFile(a.paths.ConfigFile, []byte(after), 0o600))
	n, err := New(a.opts)
	must(t, err)
	must(t, n.Start(context.Background()))
	t.Cleanup(n.Stop)
	return &tnode{Node: n, dir: a.dir, folder: a.folder}
}

// problemOf returns the message of a problem about a folder, "" if there is
// none.
func problemOf(n *tnode, kind, folder string) string {
	for _, p := range n.Status().Problems {
		if p.Kind == kind && p.Folder == folder {
			return p.Message
		}
	}
	return ""
}

// checkNotAdded fails if anything is left of a folder that was refused.
func checkNotAdded(t *testing.T, n *tnode, id string) {
	t.Helper()
	if _, ok := n.Config().Folder(id); ok {
		t.Errorf("folder %s: in the configuration", id)
	}
	if strings.Contains(readFile(n.paths.ConfigFile), id) {
		t.Errorf("folder %s: in config.toml", id)
	}
	if n.FolderKeyGeneration(id) != 0 || strings.Contains(readFile(filepath.Join(n.dir, "state", "folder-keys.json")), id) {
		t.Errorf("folder %s: a key was made", id)
	}
	if _, err := n.Folder(id); err == nil || problemOf(n, "folder-error", id) != "" {
		t.Errorf("folder %s: shown", id)
	}
}

// TestAddFolderKeepsOffOwnFiles: a folder that holds the identity and the
// configuration of this device would replace them by those of another device,
// and give them to it.
func TestAddFolderKeepsOffOwnFiles(t *testing.T) {
	a := newTestNode(t, "alpha")
	for _, path := range []string{a.dir, filepath.Join(a.dir, "state"), filepath.Join(a.dir, "state", "index", "new")} {
		if err := a.AddFolder(config.Folder{ID: "home", Path: path}); err == nil {
			t.Errorf("%s: accepted", path)
			a.RemoveFolder("home")
		}
		checkNotAdded(t, a, "home")
	}
	link := filepath.Join(t.TempDir(), "link")
	must(t, os.Symlink(a.dir, link))
	if err := a.AddFolder(config.Folder{ID: "home", Path: link}); err == nil {
		t.Error("accepted through a link")
	}
	checkNotAdded(t, a, "home")
}

// TestFolderAroundOwnFilesDoesNotStart: a configuration written before such
// folders were refused. The folder shows its error and touches nothing; the
// rest of the daemon runs.
func TestFolderAroundOwnFilesDoesNotStart(t *testing.T) {
	a := newTestNode(t, "alpha")
	must(t, a.AddFolder(config.Folder{ID: "docs", Path: a.folder}))
	around := t.TempDir()
	must(t, os.Symlink(a.dir, filepath.Join(around, "link")))
	a = reopen(t, a, func(toml string) string {
		return strings.Replace(toml, "[[folders]]", "[[folders]]\nid = \"home\"\npath = \""+filepath.Join(around, "link")+"\"\n\n[[folders]]", 1)
	})
	if msg := problemOf(a, "folder-error", "home"); !strings.Contains(msg, "belong to this device alone") {
		t.Errorf("problem shown: %q", msg)
	}
	must(t, os.WriteFile(filepath.Join(a.folder, "one.txt"), []byte("1"), 0o600))
	waitFor(t, "the other folder to be scanned", 20*time.Second, func() bool {
		st, err := a.Folder("docs")
		return err == nil && st.LocalFiles == 1
	})
	if _, err := os.Lstat(filepath.Join(a.dir, ".hlekkr")); !os.IsNotExist(err) {
		t.Errorf("the refused folder was opened: %v", err)
	}
}

// TestAddFolderSeesOverlapThroughLinks: two folders one inside the other take
// each other's files, and what a device of one receives goes to the devices
// of the other.
func TestAddFolderSeesOverlapThroughLinks(t *testing.T) {
	a := newTestNode(t, "alpha")
	data, link := filepath.Join(a.dir, "data"), filepath.Join(a.dir, "link")
	must(t, os.MkdirAll(filepath.Join(data, "docs"), 0o755))
	must(t, os.Symlink(data, link))
	must(t, a.AddFolder(config.Folder{ID: "data", Path: data}))
	if err := a.AddFolder(config.Folder{ID: "letters", Path: filepath.Join(link, "docs")}); err == nil || !strings.Contains(err.Error(), "overlaps folder data") {
		t.Errorf("inside, through a link: %v", err)
	}
	checkNotAdded(t, a, "letters")
	must(t, a.RemoveFolder("data"))
	must(t, a.AddFolder(config.Folder{ID: "letters", Path: filepath.Join(data, "docs")}))
	if err := a.AddFolder(config.Folder{ID: "data", Path: link}); err == nil || !strings.Contains(err.Error(), "overlaps folder letters") {
		t.Errorf("around, through a link: %v", err)
	}
}

// TestAddFolderRefusesFile: the message names the mistake, not a disk that is
// not mounted.
func TestAddFolderRefusesFile(t *testing.T) {
	a := newTestNode(t, "alpha")
	file := filepath.Join(a.dir, "notes.txt")
	must(t, os.WriteFile(file, []byte("a file"), 0o600))
	for _, path := range []string{file, filepath.Join(file, "inside")} {
		if err := a.AddFolder(config.Folder{ID: "notes", Path: path}); err == nil || !strings.Contains(err.Error(), "not a directory") {
			t.Errorf("%s: %v", path, err)
		}
		checkNotAdded(t, a, "notes")
	}
}

// TestRefusedFolderLeavesNothing: above all no key. The same folder accepted
// later from the group would then have two keys for one generation, and every
// recovery sheet would be out of date.
func TestRefusedFolderLeavesNothing(t *testing.T) {
	a, b := newTestNode(t, "alpha"), newTestNode(t, "beta")
	pairAll(t, a, b)
	for name, f := range map[string]config.Folder{
		"relative path":    {ID: "docs", Path: "Documents"},
		"unusable ID":      {ID: "my docs", Path: a.folder},
		"unknown device":   {ID: "docs", Path: a.folder, Devices: []string{strings.Repeat("A", 52)}},
		"unusable pattern": {ID: "docs", Path: a.folder, Ignore: []string{"[secret"}},
		"unknown type":     {ID: "docs", Path: a.folder, Type: "mirror"},
	} {
		if err := a.AddFolder(f); err == nil {
			t.Errorf("%s: accepted", name)
		}
		checkNotAdded(t, a, f.ID)
	}

	// Set aside on beta, a folder of alpha that cannot be opened there: a file
	// takes the place of the directory it needs for itself.
	must(t, a.AddFolder(config.Folder{ID: "docs", Path: a.folder, Devices: []string{b.ID().String()}}))
	waitFor(t, "the offer", 10*time.Second, func() bool { return offered(b, "docs") })
	must(t, b.IgnoreOffer("docs"))
	must(t, os.MkdirAll(b.folder, 0o700))
	inTheWay := filepath.Join(b.folder, ".hlekkr")
	must(t, os.WriteFile(inTheWay, nil, 0o600))
	if err := b.AddFolder(config.Folder{ID: "docs", Path: b.folder}); err == nil {
		t.Fatal("added, although it cannot be opened")
	}
	if _, err := os.Stat(b.dbPath("docs")); !os.IsNotExist(err) {
		t.Errorf("an index is left: %v", err)
	}
	if _, ok := b.Config().Folder("docs"); ok || problemOf(b, "folder-error", "docs") != "" {
		t.Error("the folder that cannot be opened stays")
	}
	if ids := b.Config().IgnoredIDs(); len(ids) != 1 || offered(b, "docs") {
		t.Errorf("no longer set aside: %q", ids)
	}
	must(t, os.Remove(inTheWay))
	must(t, b.AddFolder(config.Folder{ID: "docs", Path: b.folder}))
	must(t, os.WriteFile(filepath.Join(a.folder, "one.txt"), []byte("1"), 0o600))
	waitFor(t, "the file on beta", 20*time.Second, func() bool { return readFile(filepath.Join(b.folder, "one.txt")) == "1" })
	if hasEvent(a, "folder-key-conflict", b.ID()) || hasEvent(b, "folder-key-conflict", a.ID()) {
		t.Error("two keys for the same folder")
	}
}

// TestAddFolderThatCannotBeSaved: the configuration cannot be written. The
// caller is told that the fault is on this side, and nothing is started.
func TestAddFolderThatCannotBeSaved(t *testing.T) {
	conf := filepath.Join(t.TempDir(), "conf")
	a := newTestNodeWith(t, "alpha", func(o *Options) { o.Paths.ConfigFile = filepath.Join(conf, "config.toml") })
	must(t, os.WriteFile(conf, []byte("a file where the directory should be"), 0o600))
	err := a.AddFolder(config.Folder{ID: "docs", Path: a.folder})
	if !errors.Is(err, ErrInternal) {
		t.Errorf("error %v", err)
	}
	checkNotAdded(t, a, "docs")
	if err := a.AddPeer(config.Peer{ID: newTestNode(t, "beta").ID().String()}); !errors.Is(err, ErrInternal) {
		t.Errorf("error of another change: %v", err)
	}
}

// TestVaultOnTrustedDeviceIsRefused: a vault kept by a device that reads
// everything protects nothing, and makes the device pass for an untrusted
// node.
func TestVaultOnTrustedDeviceIsRefused(t *testing.T) {
	a := newTestNode(t, "alpha")
	must(t, a.AddFolder(config.Folder{ID: "docs", Path: a.folder}))
	if err := a.AddFolder(config.Folder{ID: "v", Type: "vault"}); err == nil {
		t.Error("accepted")
	}
	if a.hasVaults() {
		t.Error("the device passes for a node that keeps vaults")
	}
}
