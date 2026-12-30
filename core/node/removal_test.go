package node

import (
	"context"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"hlekkr/core/brand"
	"hlekkr/core/config"
	"hlekkr/core/pairing"
	"hlekkr/core/protocol"
)

// filesOnDisk lists what dir holds: the type of each entry, and the content of
// each file.
func filesOnDisk(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		out[rel] = e.Type().String()
		if e.Type().IsRegular() {
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			out[rel] += " " + string(b)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// TestRemovedFolderKeepsItsFiles: a folder that is no longer synchronized
// stays as it is, here with its trash and on the other device; every
// interface says so when it asks. Added again, it goes on.
func TestRemovedFolderKeepsItsFiles(t *testing.T) {
	a, b := newTestNode(t, "alpha"), newTestNode(t, "beta")
	link(t, a, b)
	for name, content := range map[string]string{"photos/one.jpg": "the only copy", "notes.txt": "first notes", "gone.txt": "deleted later"} {
		p := filepath.Join(a.folder, name)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	a.Rescan("f")
	waitFor(t, "the files on beta", 30*time.Second, func() bool {
		return readFile(filepath.Join(b.folder, "photos/one.jpg")) == "the only copy" && readFile(filepath.Join(b.folder, "gone.txt")) == "deleted later" &&
			readFile(filepath.Join(b.folder, "notes.txt")) == "first notes"
	})
	os.Remove(filepath.Join(b.folder, "gone.txt"))
	b.Rescan("f")
	trash := filepath.Join(a.folder, brand.ReservedDir, "trash")
	waitFor(t, "the deleted file in alpha's trash", 30*time.Second, func() bool {
		kept, _ := filepath.Glob(filepath.Join(trash, "*", "gone.txt"))
		return len(kept) == 1
	})
	waitFor(t, "both devices at rest", 30*time.Second, func() bool { return a.Exchanged().Done && b.Exchanged().Done })

	here, there := filesOnDisk(t, a.folder), filesOnDisk(t, b.folder)
	if err := a.RemoveFolder("f"); err != nil {
		t.Fatal(err)
	}
	if now := filesOnDisk(t, a.folder); !maps.Equal(now, here) {
		t.Fatalf("removing the folder changed it: %q, was %q", now, here)
	}
	if _, err := a.Folder("f"); err == nil || len(a.Config().Folders) != 0 {
		t.Fatal("the folder is still there")
	}
	// Written while it is not synchronized.
	if err := os.WriteFile(filepath.Join(a.folder, "notes.txt"), []byte("second notes"), 0o644); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "beta told", 30*time.Second, func() bool { return len(b.Model().SharingPeers("f")) == 0 })
	if now := filesOnDisk(t, b.folder); !maps.Equal(now, there) {
		t.Fatalf("the other device changed: %q, was %q", now, there)
	}

	if err := a.AddFolder(config.Folder{ID: "f", Path: a.folder, Devices: []string{b.ID().String()}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the change made meanwhile on beta", 30*time.Second, func() bool {
		return readFile(filepath.Join(b.folder, "notes.txt")) == "second notes" && a.Exchanged().Done && b.Exchanged().Done
	})
	for _, n := range []*tnode{a, b} {
		if got := readFile(filepath.Join(n.folder, "photos/one.jpg")); got != "the only copy" {
			t.Fatalf("%s: photo %q once the folder is added again", n.Name(), got)
		}
		if _, err := os.Stat(filepath.Join(n.folder, "gone.txt")); err == nil {
			t.Fatalf("%s: a deleted file came back", n.Name())
		}
	}
}

// newVaultPair makes a device with a photo in folder "f" and an untrusted node
// that keeps this folder.
func newVaultPair(t *testing.T) (a, node *tnode) {
	t.Helper()
	a, node = newTestNode(t, "alpha"), newTestNode(t, "vault")
	if err := os.MkdirAll(a.folder, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(a.folder, "photo.jpg"), []byte("the only copy"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := a.AddFolder(config.Folder{ID: "f", Path: a.folder}); err != nil {
		t.Fatal(err)
	}
	join, err := node.CreatePairing(pairing.KindJoin, pairing.Grant{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.UsePairing(context.Background(), join.Payload, pairing.Grant{Trust: "untrusted", Folders: []string{"f"}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the photo in the vault", 30*time.Second, func() bool {
		st, err := node.Folder("f")
		return err == nil && st.Vault != nil && st.Vault.Entries == 1 && st.Vault.Needed == 0 && st.Vault.Blocks > 0
	})
	return a, node
}

// TestRemovedVaultKeepsTheEncryptedCopies: what an untrusted node keeps may be
// the only copy left. Taken out of its configuration, the vault stays on its
// disk, and is found again.
func TestRemovedVaultKeepsTheEncryptedCopies(t *testing.T) {
	a, node := newVaultPair(t)
	a.Stop() // nothing can bring the copies back any more
	before, err := node.Folder("f")
	if err != nil {
		t.Fatal(err)
	}
	vault, _ := node.Config().Folder("f")
	blocks := filesOnDisk(t, node.vaultDir("f"))
	if err := node.RemoveFolder("f"); err != nil {
		t.Fatal(err)
	}
	if now := filesOnDisk(t, node.vaultDir("f")); !maps.Equal(now, blocks) {
		t.Fatalf("removing the vault left %d entries of %d on the disk", len(now), len(blocks))
	}
	if err := node.AddFolder(*vault); err != nil {
		t.Fatal(err)
	}
	again, err := node.Folder("f")
	if err != nil || again.Vault == nil || *again.Vault != *before.Vault {
		t.Fatalf("the vault holds %+v once added again, it held %+v (%v)", again.Vault, before.Vault, err)
	}
}

// TestVaultIsNotGivenAtPairing: an untrusted node does not hand over what it
// keeps for others, whichever side shows the code. Only the trusted devices of
// the folder decide who has it.
func TestVaultIsNotGivenAtPairing(t *testing.T) {
	a, node := newVaultPair(t)
	grant := pairing.Grant{Trust: "trusted", Folders: []string{"f"}}
	if _, err := node.CreatePairing(pairing.KindPair, grant); err == nil {
		t.Error("the node shows a code that gives its vault")
	}
	other := newTestNode(t, "other")
	join, err := other.CreatePairing(pairing.KindJoin, pairing.Grant{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := node.UsePairing(context.Background(), join.Payload, grant); err == nil {
		t.Error("the node gave its vault to a new device whose code it used")
	}
	f, _ := node.Config().Folder("f")
	if !slices.Equal(f.Devices, []string{a.ID().String()}) {
		t.Errorf("the vault is now shared with %v", f.Devices)
	}
}

// TestSecondNodeOnTheSameState: two nodes on one state directory would each
// write the index of the same folders. The second one stops at once
// (docs/DECISIONS.md D37), and the state is free once the first is stopped.
func TestSecondNodeOnTheSameState(t *testing.T) {
	a := newTestNode(t, "alpha")
	second := func() (*Node, error) {
		n, err := New(Options{Paths: a.paths, Log: quietLog(), Session: protocol.SessionOptions{PingInterval: time.Second}})
		if err != nil {
			return nil, err
		}
		if err := n.Start(context.Background()); err != nil {
			n.Stop()
			return nil, err
		}
		return n, nil
	}
	if n, err := second(); err == nil {
		n.Stop()
		t.Fatal("a second node runs on the state of the first")
	}
	if err := a.AddFolder(config.Folder{ID: "f", Path: a.folder}); err != nil {
		t.Fatalf("the first node after the second one was refused: %v", err)
	}
	a.Stop()
	n, err := second()
	if err != nil {
		t.Fatalf("the first node is stopped: %v", err)
	}
	n.Stop()
}
