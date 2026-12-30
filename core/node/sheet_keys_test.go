package node

import (
	"bytes"
	"encoding/base32"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/config"
	"hlekkr/core/pairing"
	"hlekkr/core/protocol/pb"
	"hlekkr/core/vault"
)

// giveKey has a device hold a key of a folder that it does not have.
func giveKey(t *testing.T, n *tnode, folder string, key *pb.FolderKey) {
	t.Helper()
	n.keysMu.Lock()
	defer n.keysMu.Unlock()
	must(t, n.changeKeys(folder, func(fk *folderKey) bool { return fk.add(key.Generation, key.Key) }))
}

// sameKeys reports whether a device has these keys of a folder, and no other.
func sameKeys(n *tnode, folder string, want []*pb.FolderKey) bool {
	return slices.EqualFunc(n.folderKeysPB(folder), want, func(a, b *pb.FolderKey) bool { return proto.Equal(a, b) })
}

// uncheckedText is the text of a sheet as version 0.14.4 printed it: without a
// checksum, a wrong character in a key goes unnoticed.
func uncheckedText(t *testing.T, sheet *pb.RecoverySheet) string {
	t.Helper()
	sheet = proto.CloneOf(sheet)
	sheet.Check = nil
	b, err := proto.MarshalOptions{Deterministic: true}.Marshal(sheet)
	must(t, err)
	return strings.ToUpper(vault.SheetPrefix) + base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b)
}

// writeOnNode writes a file in the folder "docs" of a device, and waits until
// the node keeps this many files.
func writeOnNode(t *testing.T, n, node *tnode, name string, files int) {
	t.Helper()
	fc, ok := n.Config().Folder("docs")
	if !ok {
		t.Fatal("no folder docs")
	}
	must(t, os.WriteFile(filepath.Join(fc.Path, name), []byte("content of "+name), 0o644))
	n.Rescan("docs")
	waitFor(t, name+" on "+node.Name(), 60*time.Second, func() bool {
		st, err := node.Folder("docs")
		return err == nil && st.Vault.Entries == files && st.Vault.Needed == 0
	})
}

// TestSheetAfterAnotherFolderOfTheSameID: the device had a folder of its own
// under the ID of one of the sheet, and the user removed it to make room. Its
// key stays, as that of every removed folder. It must not become the key of the
// restored one: the node would be asked to forget the keys of the sheet, which
// would open nothing any more.
func TestSheetAfterAnotherFolderOfTheSameID(t *testing.T) {
	a, node := newBackup(t, config.Folder{ID: "docs", Label: "Documents"})
	text := printSheet(t, a, node)
	onSheet := a.folderKeysPB("docs")
	a.Stop()

	d := newTestNode(t, "new")
	giveKey(t, d, "docs", &pb.FolderKey{Generation: 1, Key: someKey(0)}) // of two keys, the smaller one seals
	must(t, d.AddFolder(config.Folder{ID: "docs", Path: d.folder}))
	target := filepath.Join(d.dir, "restore")
	if _, err := d.Restore(text, target); err == nil {
		t.Fatal("setup: restored over another folder")
	}
	must(t, d.RemoveFolder("docs"))
	res, err := d.Restore(text, target)
	must(t, err)
	if !sameKeys(d, "docs", onSheet) {
		t.Errorf("%d keys, want those of the sheet alone", len(d.folderKeysPB("docs")))
	}
	restoredFile(t, res, "docs")
	writeOnNode(t, d, node, "since.txt", 2)

	// The other key may be the only one that opens what another node keeps.
	d = startAgain(t, d)
	d.keysMu.Lock()
	unused := slices.Clone(d.folderKeys["docs"].Unused)
	d.keysMu.Unlock()
	if len(unused) != 1 || !bytes.Equal(unused[0].Key, someKey(0)) {
		t.Errorf("%d unused keys, want that of the other folder", len(unused))
	}
	if !sameKeys(d, "docs", onSheet) || !bytes.Equal(d.keyring("docs").Current().ID, a.keyring("docs").Current().ID) {
		t.Error("the key of the other folder is back after a restart")
	}
	d.Stop()

	// The sheet is all that is left.
	e := newTestNode(t, "last")
	res, err = e.Restore(text, filepath.Join(e.dir, "restore"))
	must(t, err)
	restoredFile(t, res, "docs")
	since := filepath.Join(res.Folders["docs"], "since.txt")
	waitFor(t, since, 60*time.Second, func() bool { return readFile(since) == "content of since.txt" })
}

// TestSheetCopiedAgainWithoutItsMistake: a sheet of an earlier version is typed
// with a wrong key, then as it is on the paper, as the user is told to when no
// file arrives. Nothing is left of the first copy: neither its key nor what it
// said of the sheet, which would be missing in the eyes of this device.
func TestSheetCopiedAgainWithoutItsMistake(t *testing.T) {
	a, node := newBackup(t, config.Folder{ID: "docs", Label: "Documents"})
	sheet, err := vault.DecodeSheet(printSheet(t, a, node))
	must(t, err)
	a.Stop()
	right := uncheckedText(t, sheet.RecoverySheet)
	wrong := proto.CloneOf(sheet.RecoverySheet)
	wrong.Folders[0].Keys[0].Key = someKey(0)

	d := newTestNode(t, "new")
	target := filepath.Join(d.dir, "restore")
	res, err := d.Restore(uncheckedText(t, wrong), target)
	must(t, err)
	if !slices.Contains(res.Warnings, "sheet-unchecked") {
		t.Fatalf("setup: warnings %v", res.Warnings)
	}
	waitFor(t, "entries that the wrong key does not open", 60*time.Second, func() bool { return hasProblem(d, "vault-unreadable") })
	if _, err := d.Restore(right, target); err == nil {
		t.Fatal("setup: restored over the folder of the first copy")
	}
	must(t, d.RemoveFolder("docs"))
	res, err = d.Restore(right, target)
	must(t, err)
	if !sameKeys(d, "docs", sheet.Folders[0].Keys) {
		t.Errorf("%d keys, want those of the sheet alone", len(d.folderKeysPB("docs")))
	}
	restoredFile(t, res, "docs")
	writeOnNode(t, d, node, "since.txt", 2)
	waitFor(t, "end of the restoration", 20*time.Second, func() bool { return !hasProblem(d, "restore-pending") })
	if hasProblem(d, "no-recovery-sheet") {
		t.Error("the sheet that has just been used is said to be missing")
	}
	d.Stop()

	e := newTestNode(t, "last")
	res, err = e.Restore(right, filepath.Join(e.dir, "restore"))
	must(t, err)
	restoredFile(t, res, "docs")
}

// TestCopiesOfASheetThatDiffer: the key was renewed before the sheet was made,
// which has two keys, and only one of them is wrong in the first copy. The two
// copies have a key in common, and are not mixed all the same: the wrong one
// would seal everything, once every other time. A folder is not given a key
// that contradicts those it uses, whichever copy comes first.
func TestCopiesOfASheetThatDiffer(t *testing.T) {
	a, node := newBackup(t, config.Folder{ID: "docs", Label: "Documents"})
	if _, err := a.RotateKey("docs"); err != nil {
		t.Fatal(err)
	}
	sheet, err := vault.DecodeSheet(printSheet(t, a, node))
	must(t, err)
	right := uncheckedText(t, sheet.RecoverySheet)
	miscopied := proto.CloneOf(sheet.RecoverySheet)
	miscopied.Folders[0].Keys[1].Key = someKey(0)
	wrong := uncheckedText(t, miscopied)

	d := newTestNode(t, "new")
	target := filepath.Join(d.dir, "restore")
	if _, err := d.Restore(wrong, target); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Restore(right, target); err == nil || !sameKeys(d, "docs", miscopied.Folders[0].Keys) {
		t.Fatalf("%d keys after both copies (%v), want those of the first", len(d.folderKeysPB("docs")), err)
	}
	must(t, d.RemoveFolder("docs"))
	res, err := d.Restore(right, target)
	must(t, err)
	restoredFile(t, res, "docs")
	if _, err := d.Restore(wrong, target); err == nil || !sameKeys(d, "docs", sheet.Folders[0].Keys) {
		t.Fatalf("%d keys after the wrong copy (%v), want those of the paper", len(d.folderKeysPB("docs")), err)
	}
	if hasProblem(d, "no-recovery-sheet") {
		t.Error("the sheet that restored the folder is said to be missing")
	}
}

// TestKeysOfARemovedFolder: what becomes of the keys left by a removed folder
// when a sheet brings one of the same ID.
func TestKeysOfARemovedFolder(t *testing.T) {
	k := func(gen uint32, n byte) *pb.FolderKey { return &pb.FolderKey{Generation: gen, Key: someKey(n)} }
	first, second, renewed, other := k(1, 5), k(2, 5), k(3, 5), k(1, 1)
	for name, c := range map[string]struct {
		left, sheet, miscopied []*pb.FolderKey
		keys, unused           []*pb.FolderKey
	}{
		"nothing left":                       {sheet: []*pb.FolderKey{first, second}, keys: []*pb.FolderKey{first, second}},
		"stopped before the folder was here": {left: []*pb.FolderKey{first, second}, sheet: []*pb.FolderKey{first, second}, keys: []*pb.FolderKey{first, second}},
		"renewed after the sheet was made":   {left: []*pb.FolderKey{first, second, renewed}, sheet: []*pb.FolderKey{first, second}, keys: []*pb.FolderKey{first, second, renewed}},
		"another folder":                     {left: []*pb.FolderKey{other}, sheet: []*pb.FolderKey{first}, keys: []*pb.FolderKey{first}, unused: []*pb.FolderKey{other}},
		"the same key under another number":  {left: []*pb.FolderKey{k(7, 5)}, sheet: []*pb.FolderKey{first}, keys: []*pb.FolderKey{first}, unused: []*pb.FolderKey{k(7, 5)}},
		"another copy of the sheet":          {left: []*pb.FolderKey{first, k(2, 1)}, sheet: []*pb.FolderKey{first, second}, miscopied: []*pb.FolderKey{k(2, 1)}, keys: []*pb.FolderKey{first, second}, unused: []*pb.FolderKey{k(2, 1)}},
	} {
		t.Run(name, func(t *testing.T) {
			n := newTestNode(t, "new")
			for _, k := range c.left {
				giveKey(t, n, "docs", k)
			}
			var miscopied [][]byte
			for _, k := range c.miscopied {
				key, err := vault.NewKey("docs", k.Generation, k.Key)
				must(t, err)
				miscopied = append(miscopied, key.ID)
			}
			for range 2 { // the same sheet again changes nothing
				must(t, n.importFolderKeys(&pb.SheetFolder{Id: "docs", Keys: c.sheet}, miscopied))
				if !sameKeys(n, "docs", c.keys) {
					t.Errorf("%d keys, want %d", len(n.folderKeysPB("docs")), len(c.keys))
				}
				unused := &folderKey{Keys: n.folderKeys["docs"].Unused}
				if !slices.EqualFunc(unused.list(), c.unused, func(a, b *pb.FolderKey) bool { return proto.Equal(a, b) }) {
					t.Errorf("%d unused keys, want %d", len(unused.Keys), len(c.unused))
				}
			}
		})
	}
}

// unreadable counts the entries of the node that a device cannot open, in the
// folder "docs".
func unreadable(n *tnode) (count int) {
	for _, vp := range n.Model().VaultPeers("docs") {
		count += vp.Unreadable
	}
	return count
}

// TestNewerSheetOnADeviceThatHasTheFolder: a device that meets nobody but the
// node missed a renewal of the key, and gets the new one from a sheet made since.
// What it could not open is read again, as when a device sends the key: nothing
// else would bring what the others did meanwhile.
func TestNewerSheetOnADeviceThatHasTheFolder(t *testing.T) {
	a, node := newBackup(t, config.Folder{ID: "docs", Label: "Documents"})
	d := newTestNode(t, "new")
	target := filepath.Join(d.dir, "restore")
	res, err := d.Restore(printSheet(t, a, node), target)
	must(t, err)
	restoredFile(t, res, "docs")
	waitFor(t, "end of the restoration", 20*time.Second, func() bool { return !hasProblem(d, "restore-pending") })
	// An ordinary device of the node: it is not removed with the former key.
	_, err = usePair(t, d, node, pairing.Grant{})
	must(t, err)

	_, err = a.RotateKey("docs")
	must(t, err)
	text := printSheet(t, a, node)
	waitFor(t, "the former key forgotten by the node", 60*time.Second, func() bool { return hasProblem(d, "vault-key-retired") })
	writeOnNode(t, a, node, "since.txt", 2)
	waitFor(t, "two entries that the former key does not open", 60*time.Second, func() bool { return unreadable(d) == 2 })
	a.Stop()

	_, err = d.Restore(text, target)
	must(t, err)
	since := filepath.Join(res.Folders["docs"], "since.txt")
	waitFor(t, since, 60*time.Second, func() bool { return readFile(since) == "content of since.txt" })
	waitFor(t, "nothing left that is unreadable", 20*time.Second, func() bool { return unreadable(d) == 0 && !hasProblem(d, "vault-unreadable") })
}
