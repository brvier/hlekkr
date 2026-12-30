package node

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/protocol/pb"
	"hlekkr/core/vault"
)

// restoredFrom restores a sheet that has the folder "docs" on a new device, and
// waits until its node accepted it.
func restoredFrom(t *testing.T, text string) *tnode {
	t.Helper()
	d := newTestNode(t, "new")
	res, err := d.Restore(text, filepath.Join(d.dir, "restore"))
	must(t, err)
	restoredFile(t, res, "docs")
	waitFor(t, "end of the restoration", 20*time.Second, func() bool { return !hasProblem(d, "restore-pending") })
	return d
}

// retiredKeys counts the keys of the folder "docs" that a node forgot.
func retiredKeys(t *testing.T, node *tnode) int {
	t.Helper()
	r, err := node.runner("docs")
	if err != nil {
		return 0 // the vault is starting again
	}
	keys, err := r.store.Retired()
	if err != nil {
		return 0
	}
	return len(keys)
}

// TestRestoredDeviceRenewsTheKey: everything but the node is lost, and the
// device that was restored renews the key, as one does after a theft. The node
// forgets the key of the sheet, and keeps the folder for the device, which seals
// everything with the new one: it has nobody else to go on with.
func TestRestoredDeviceRenewsTheKey(t *testing.T) {
	a, node := newBackup(t, config.Folder{ID: "docs", Label: "Documents"})
	text := printSheet(t, a, node)
	a.Stop()
	d := restoredFrom(t, text)
	for renewals := 1; renewals <= 2; renewals++ {
		_, err := d.RotateKey("docs")
		must(t, err)
		waitFor(t, "the former key forgotten by the node", 60*time.Second, func() bool { return retiredKeys(t, node) == renewals })
		node = startAgain(t, node) // it looks at what each sheet opens when it starts
		if !node.isRestored(d.ID()) || !shares(node, "docs", d.ID()) {
			t.Fatalf("after %d renewals: the node no longer keeps the folder for the device", renewals)
		}
		findAgain(t, d, node)
		writeOnNode(t, d, node, fmt.Sprintf("since%d.txt", renewals), 1+renewals)
	}
	if got := oneSided(d, node, "docs"); got != "" {
		t.Errorf("said not to be kept: %s", got)
	}
}

// TestRenewalThatTheNodeCannotNote: the node forgets the key of the sheet only
// once it has written that the device goes on with the new one: stopped in
// between, it would take the folder away from it when it starts again.
func TestRenewalThatTheNodeCannotNote(t *testing.T) {
	a, node := newBackup(t, config.Folder{ID: "docs", Label: "Documents"})
	text := printSheet(t, a, node)
	a.Stop()
	d := restoredFrom(t, text)
	asked := func(times int) {
		t.Helper()
		waitFor(t, "the node asked to forget the former key", 60*time.Second, func() bool { return len(eventsSince(d, 0, "vault-purge-requested")) >= times })
	}
	writable := unwritable(t, node)
	_, err := d.RotateKey("docs")
	must(t, err)
	asked(1)
	writeOnNode(t, d, node, "since.txt", 3) // two entries under the new key, one under the former
	asked(2)
	writeOnNode(t, d, node, "again.txt", 4) // comes after both requests
	if n := retiredKeys(t, node); n != 0 {
		t.Fatalf("%d keys forgotten, and nothing written of the device", n)
	}
	writable()
	must(t, os.WriteFile(filepath.Join(d.dir, "restore", "Documents", "later.txt"), []byte("later"), 0o644))
	d.Rescan("docs")
	waitFor(t, "the former key forgotten by the node", 60*time.Second, func() bool { return retiredKeys(t, node) == 1 })
	if node = startAgain(t, node); !shares(node, "docs", d.ID()) {
		t.Error("the node no longer keeps the folder for the device")
	}
}

// TestKeyThatAnotherDeviceSealsWith: whoever holds a sheet is put out by a
// renewal made on another device. He may ask for the purge himself, and before,
// announce as his own the entries that the node sent him: the new key is not
// added to those of his sheet.
func TestKeyThatAnotherDeviceSealsWith(t *testing.T) {
	a, node := newBackup(t, config.Folder{ID: "docs", Label: "Documents"})
	d := restoredFrom(t, printSheet(t, a, node))
	a.Stop()
	d.Stop()
	waitFor(t, "the end of both sessions", 20*time.Second, func() bool {
		return !node.Model().Connected(a.ID()) && !node.Model().Connected(d.ID())
	})
	r, err := node.runner("docs")
	must(t, err)
	newKey := func(fill byte) *vault.Key {
		k, err := vault.NewKey("docs", 2, bytes.Repeat([]byte{fill}, vault.KeySize))
		must(t, err)
		return k
	}
	announce := func(from *tnode, key *vault.Key) {
		t.Helper()
		sf, err := key.Seal(&pb.FileInfo{Name: "docs.txt", Type: pb.FileType_FILE, Sequence: 1, Version: &pb.Vector{Counters: []*pb.Counter{{Id: 1, Value: 1}}}})
		must(t, err)
		_, _, err = r.store.PutRemote(from.ID(), key.ID, nil, []*pb.SealedFile{sf})
		must(t, err)
	}
	keeps := func(key *vault.Key) bool {
		t.Helper()
		must(t, node.purgeAsked(d.ID(), &pb.VaultPurge{Folder: "docs", KeepKeyId: key.ID}))
		keys, _ := node.restoredKeys(d.ID())
		return slices.ContainsFunc(keys, restoredKey{Folder: "docs", KeyID: key.ID}.is)
	}
	renewed := newKey(7)
	announce(a, renewed)
	if keeps(renewed) {
		t.Error("kept with a key that it did not seal with")
	}
	announce(d, renewed)
	if keeps(renewed) {
		t.Error("kept with the key of another device")
	}
	own := newKey(8)
	announce(d, own)
	if !keeps(own) {
		t.Error("not kept with a key of its own")
	}
}

// TestRestoredDevicePutOut: the key is renewed on another device, which puts out
// the ones that the node knows through the former sheet. Such a device says so,
// whether it was there or away at that moment, and goes on saying it although
// the node refuses its connections: nothing of its work goes anywhere any more.
// Adopted again, the node keeps the folder for it.
func TestRestoredDevicePutOut(t *testing.T) {
	for _, away := range []bool{false, true} {
		t.Run(map[bool]string{false: "connected", true: "away"}[away], func(t *testing.T) {
			a, node := newBackup(t, config.Folder{ID: "docs", Label: "Documents"})
			d := restoredFrom(t, printSheet(t, a, node))
			if away {
				d.Stop()
			}
			_, err := a.RotateKey("docs")
			must(t, err)
			waitFor(t, "the restored device removed from the node", 60*time.Second, func() bool { return !node.Model().IsKnown(d.ID()) })
			if away {
				d = startAgain(t, d)
			}
			told := func() bool { return strings.Contains(oneSided(d, node, "docs"), "adopt") }
			waitFor(t, "the device to say so", 30*time.Second, told)
			if d = startAgain(t, d); !told() {
				t.Fatalf("not said any more after a restart: %v", problemKinds(d))
			}
			adoptNode(t, d, node, "docs")
			waitFor(t, "the end of the problem", 20*time.Second, func() bool { return oneSided(d, node, "docs") == "" })
			if !shares(node, "docs", d.ID()) || node.isRestored(d.ID()) {
				t.Error("adopted again, the node does not keep the folder for the device, or as long as its sheet opens it only")
			}
		})
	}
}

// TestNodeThatDoesNotKeepAFolder: a node that said that it does not keep a
// folder, then goes away, is not taken for one that keeps it. The device says it
// until the folder is no longer shared with the node. Shared again, the node has
// yet to answer.
func TestNodeThatDoesNotKeepAFolder(t *testing.T) {
	for _, never := range []bool{false, true} {
		t.Run(map[bool]string{false: "removed there", true: "never kept"}[never], func(t *testing.T) {
			var ahead atomic.Int64
			a, node := newTestNodeWith(t, "alpha", aheadBy(&ahead)), newTestNode(t, "node")
			must(t, a.AddFolder(config.Folder{ID: "docs", Path: a.folder}))
			must(t, os.WriteFile(filepath.Join(a.folder, "docs.txt"), []byte("content of docs"), 0o644))
			must(t, a.Rescan("docs"))
			if never {
				node.Stop()
				c := node.Config()
				c.IgnoredFolders = []config.IgnoredFolder{{ID: "docs"}}
				must(t, c.Save(node.paths.ConfigFile))
				node = startAgain(t, node)
				adoptNode(t, a, node, "docs")
				waitFor(t, "the answer of the node", 20*time.Second, func() bool { return oneSided(a, node, "docs") != "" })
				ahead.Store(int64(2 * time.Minute))
			} else {
				keepOnNode(t, a, node, "docs")
				awaitListed(t, a, node, "docs")
				must(t, node.RemoveFolder("docs"))
			}
			said := func() bool { return strings.Contains(oneSided(a, node, "docs"), "add it again there") }
			waitFor(t, "the device to say what to do", 20*time.Second, said)
			node.Stop()
			waitFor(t, "the end of the session", 20*time.Second, func() bool { return !a.Model().Connected(node.ID()) })
			if got := problemsOf(a, "share-one-sided"); len(got) != 1 || !said() {
				t.Errorf("once the node is away: %+v", got)
			}
			must(t, a.UnshareFolder("docs", node.ID()))
			if got := problemsOf(a, "share-one-sided"); len(got) != 0 {
				t.Errorf("not shared with the node any more: %+v", got)
			}
			must(t, a.ShareFolder("docs", node.ID()))
			if got := problemsOf(a, "share-one-sided"); len(got) != 0 {
				t.Errorf("shared again: %+v", got)
			}
		})
	}
}
