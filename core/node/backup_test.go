package node

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"hlekkr/core/config"
)

// saved counts the files of folder "f" that n says are on a trusted device.
func saved(t *testing.T, n *tnode) int {
	t.Helper()
	s, err := n.FolderBackup("f")
	must(t, err)
	return s.OnTrusted
}

// TestFolderStoppedElsewhereIsNoBackup: a device that stopped a folder keeps
// nothing for it, whatever it announced before: its files may be deleted
// there at any time. That is still known once it is away, and after a
// restart.
func TestFolderStoppedElsewhereIsNoBackup(t *testing.T) {
	phone, hub := newTestNode(t, "phone"), newTestNode(t, "hub")
	link(t, phone, hub)
	must(t, os.WriteFile(filepath.Join(phone.folder, "photo.jpg"), []byte("photo"), 0o644))
	waitFor(t, "the photo saved on the hub", 30*time.Second, func() bool { return saved(t, phone) == 1 })

	must(t, hub.RemoveFolder("f"))
	waitFor(t, "the photo no longer said to be saved", 30*time.Second, func() bool { return saved(t, phone) == 0 })
	if p, err := phone.FolderFiles("f", "", 10); err != nil || len(p.Files) != 1 || len(p.Files[0].Trusted) != 0 {
		t.Errorf("files listed: %+v, %v; want the photo, on no other device", p.Files, err)
	}
	must(t, hub.AddFolder(config.Folder{ID: "f", Path: hub.folder, Devices: []string{phone.ID().String()}}))
	waitFor(t, "the photo saved again", 30*time.Second, func() bool { return saved(t, phone) == 1 })

	must(t, hub.RemoveFolder("f"))
	waitFor(t, "the folder stopped again", 30*time.Second, func() bool { return saved(t, phone) == 0 })
	addrs := phone.ListenAddrs()
	hub.Stop()
	waitFor(t, "the hub gone", 30*time.Second, func() bool { return !phone.Model().Connected(hub.ID()) })
	if n := saved(t, phone); n != 0 {
		t.Errorf("%d files said to be on the hub once it is away", n)
	}
	phone.Stop()
	if n := saved(t, reopened(t, phone, addrs)); n != 0 {
		t.Errorf("%d files said to be on the hub after a restart", n)
	}
}

// TestFolderHeldByTheNetworkIsABackup: a phone that keeps a folder for the
// Wi-Fi still has its files.
func TestFolderHeldByTheNetworkIsABackup(t *testing.T) {
	phone, hub := newTestNode(t, "phone"), newTestNode(t, "hub")
	link(t, phone, hub)
	must(t, phone.SetNetwork(NetworkUnmetered, nil))
	must(t, phone.SetFolderNetwork("f", config.NetworkWiFiOnly, nil))
	must(t, os.WriteFile(filepath.Join(hub.folder, "letter.odt"), []byte("letter"), 0o644))
	waitFor(t, "the letter on the phone", 30*time.Second, func() bool { return saved(t, hub) == 1 })
	must(t, phone.SetNetwork(NetworkMetered, nil))
	waitFor(t, "the folder held by the phone", 30*time.Second, func() bool {
		return hub.Model().Connected(phone.ID()) && len(hub.Model().SharingPeers("f")) == 0
	})
	if n := saved(t, hub); n != 1 {
		t.Errorf("%d files on the phone, on mobile data; want 1", n)
	}
	phone.Stop()
	waitFor(t, "the phone gone", 30*time.Second, func() bool { return !hub.Model().Connected(phone.ID()) })
	if n := saved(t, hub); n != 1 {
		t.Errorf("%d files on the phone, once it is away; want 1", n)
	}
}

// TestFolderThatDoesNotOpenIsABackup: the files of a folder that the hub
// cannot open for now are still there.
func TestFolderThatDoesNotOpenIsABackup(t *testing.T) {
	laptop, hub := newTestNode(t, "laptop"), newTestNode(t, "hub")
	link(t, laptop, hub)
	other := func(n *tnode) string { return filepath.Join(n.dir, "other") }
	must(t, laptop.AddFolder(config.Folder{ID: "g", Path: other(laptop), Devices: []string{hub.ID().String()}}))
	must(t, hub.AddFolder(config.Folder{ID: "g", Path: other(hub), Devices: []string{laptop.ID().String()}}))
	must(t, os.WriteFile(filepath.Join(laptop.folder, "letter.odt"), []byte("letter"), 0o644))
	waitFor(t, "the letter saved on the hub", 30*time.Second, func() bool { return saved(t, laptop) == 1 })

	addrs, index := hub.ListenAddrs(), hub.dbPath("f")
	hub.Stop()
	must(t, os.Rename(index, index+".aside"))
	must(t, os.Mkdir(index, 0o700))
	again := reopened(t, hub, addrs)
	if p := folderProblem(again, "f", "folder-error"); p == nil {
		t.Fatalf("the folder opened: %+v", again.Status().Problems)
	}
	// What the hub says of its folders comes before what it has in them.
	must(t, os.WriteFile(filepath.Join(other(hub), "note"), []byte("note"), 0o644))
	waitFor(t, "the note on the laptop", 60*time.Second, func() bool { return readFile(filepath.Join(other(laptop), "note")) == "note" })
	if n := saved(t, laptop); n != 1 {
		t.Errorf("%d files on the hub, whose folder does not open; want 1", n)
	}
}
