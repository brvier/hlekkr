package node

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/engine"
)

// newSession has two connected devices start another session.
func newSession(t *testing.T, a, b *tnode) {
	t.Helper()
	before := connectedEvents(a)
	a.closeSessions("test")
	waitFor(t, "another session", 20*time.Second, func() bool { return connectedEvents(a) > before && inSession(a, b) })
}

// TestRemovedVaultStaysRemoved: a vault that is removed on an untrusted node
// does not come back by itself, whatever the trusted device sends: another
// session, another folder, after a restart of the node too. The trusted
// device no longer counts the node among those that keep the folder. Added
// again by hand, it has what it had, and goes on.
func TestRemovedVaultStaysRemoved(t *testing.T) {
	a, node := newBackup(t, config.Folder{ID: "f", Label: "Documents"})
	must(t, node.RemoveFolder("f"))
	saved, err := config.Load(filepath.Join(node.dir, "config.toml"))
	must(t, err)
	if len(saved.Folders) != 0 || !slices.Equal(saved.IgnoredIDs(), []string{"f"}) {
		t.Errorf("saved: folders %+v, set aside %v", saved.Folders, saved.IgnoredIDs())
	}
	waitFor(t, "the trusted device to know", 20*time.Second, func() bool { return oneSided(a, node, "f") != "" })
	if got := keptBy(t, a, "f"); len(got) != 0 {
		t.Errorf("still kept by %v", got)
	}

	// other makes the trusted device share one more folder, which the node
	// keeps: all that was sent before has then been dealt with.
	other := func(id string) {
		t.Helper()
		must(t, a.AddFolder(config.Folder{ID: id, Path: filepath.Join(a.dir, "folders", id), Devices: []string{node.ID().String()}}))
		waitFor(t, "the vault of "+id, 20*time.Second, func() bool {
			st, err := node.Folder(id)
			return err == nil && st.Vault != nil
		})
		if f, back := node.Config().Folder("f"); back {
			t.Fatalf("the vault is back with %s: %+v", id, f)
		}
	}
	newSession(t, a, node)
	other("g")
	// What was on its way when the vault was removed comes too late.
	node.acceptOffer(a.ID(), "f")
	node = startAgain(t, node)
	findAgain(t, a, node)
	awaitLink(t, a, node)
	other("h")
	if err := node.IgnoreOffer("f"); err != nil {
		t.Errorf("set aside once more: %v", err)
	}
	if st := node.Status(); !st.Untrusted || len(st.Ignored) != 1 || st.Ignored[0].Device != a.ID().String() {
		t.Errorf("state of the node: untrusted %v, set aside %+v", st.Untrusted, st.Ignored)
	}
	sheet, err := a.CreateRecoverySheet()
	if err != nil || slices.Contains(sheet.Folders, "f") {
		t.Errorf("a sheet for %v, %v", sheet.Folders, err)
	}

	a.Stop() // it is taken back without anyone to offer it
	must(t, node.AddFolder(config.Folder{ID: "f", Type: engine.Vault.String()}))
	if n := vaultEntries(node); n != 1 {
		t.Errorf("%d entries found again, want 1", n)
	}
	if ids := node.Config().IgnoredIDs(); len(ids) != 0 {
		t.Errorf("still set aside: %v", ids)
	}
	a = startAgain(t, a)
	findAgain(t, node, a)
	must(t, os.WriteFile(filepath.Join(a.dir, "folders", "f", "more.txt"), []byte("more"), 0o644))
	must(t, a.Rescan("f"))
	waitFor(t, "what came since", 30*time.Second, func() bool { return vaultEntries(node) == 2 })
	waitFor(t, "the node to count again", 20*time.Second, func() bool {
		return slices.Equal(keptBy(t, a, "f"), []string{node.ID().String()}) && oneSided(a, node, "f") == ""
	})
}

// TestVaultTakenBackIsSharedWithAll: a vault that is added again is kept for
// each of the devices that share it, in the sessions they have.
func TestVaultTakenBackIsSharedWithAll(t *testing.T) {
	a, node := newBackup(t, config.Folder{ID: "f"})
	b := newTestNode(t, "beta")
	pairAll(t, a, b)
	must(t, a.ShareFolder("f", b.ID()))
	waitFor(t, "the folder offered to beta", 20*time.Second, func() bool { return offered(b, "f") })
	must(t, b.AddFolder(config.Folder{ID: "f", Path: b.folder}))
	awaitLink(t, b, node)
	must(t, b.ShareFolder("f", node.ID()))
	both := func() bool { return shares(node, "f", a.ID()) && shares(node, "f", b.ID()) }
	waitFor(t, "the vault shared with both", 20*time.Second, both)
	must(t, node.RemoveFolder("f"))
	sessions := connectedEvents(node)
	must(t, node.AddFolder(config.Folder{ID: "f", Type: engine.Vault.String()}))
	waitFor(t, "the vault shared with both again", 20*time.Second, both)
	if n := connectedEvents(node); n != sessions {
		t.Errorf("%d new sessions", n-sessions)
	}
}

// TestRestoredDeviceBringsNoRemovedVaultBack: a device restored from a sheet
// that covers a folder removed on the node since gets the others, and the
// node goes on keeping the removed one no more.
func TestRestoredDeviceBringsNoRemovedVaultBack(t *testing.T) {
	a, node := newBackup(t, config.Folder{ID: "f"}, config.Folder{ID: "g"})
	text := printSheet(t, a, node)
	must(t, node.RemoveFolder("f"))
	a.Stop()
	d := newTestNode(t, "delta")
	res, err := d.Restore(text, filepath.Join(d.dir, "restored"))
	must(t, err)
	restoredFile(t, res, "g")
	waitFor(t, "the restored device to know", 20*time.Second, func() bool { return oneSided(d, node, "f") != "" })
	if f, back := node.Config().Folder("f"); back || !slices.Equal(node.Config().IgnoredIDs(), []string{"f"}) {
		t.Errorf("on the node: %+v, set aside %v", f, node.Config().IgnoredIDs())
	}
}

// TestOfferIgnoredOnANode: a folder that is ignored on an untrusted node, where
// only a restored device offered it, is not kept for the trusted device that
// comes afterwards either. The vault is taken back for the one that is there.
func TestOfferIgnoredOnANode(t *testing.T) {
	a, node := newBackup(t, config.Folder{ID: "f"}, config.Folder{ID: "g"})
	text := printSheet(t, a, node)
	must(t, node.RemoveFolder("f"))
	a.Stop()
	node.Stop()
	c := node.Config()
	c.IgnoredFolders = nil // as an earlier version removed a vault
	must(t, c.Save(filepath.Join(node.dir, "config.toml")))
	node = startAgain(t, node)
	d := newTestNode(t, "delta")
	res, err := d.Restore(text, filepath.Join(d.dir, "restored"))
	must(t, err)
	findAgain(t, d, node)
	restoredFile(t, res, "g")
	waitFor(t, "the folder offered to the node", 20*time.Second, func() bool { return offered(node, "f") })
	must(t, node.IgnoreOffer("f"))
	if offered(node, "f") || !slices.Equal(node.Config().IgnoredIDs(), []string{"f"}) {
		t.Errorf("set aside: %v, still offered: %v", node.Config().IgnoredIDs(), offered(node, "f"))
	}

	a = startAgain(t, a)
	findAgain(t, node, a)
	waitFor(t, "the trusted device to know", 20*time.Second, func() bool { return oneSided(a, node, "f") != "" })
	must(t, a.AddFolder(config.Folder{ID: "h", Path: filepath.Join(a.dir, "folders", "h"), Devices: []string{node.ID().String()}}))
	waitFor(t, "another vault", 20*time.Second, func() bool { return shares(node, "h", a.ID()) })
	if f, back := node.Config().Folder("f"); back {
		t.Errorf("kept: %+v", f)
	}
}
