package node

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/model"
	"hlekkr/core/pairing"
	"hlekkr/core/protocol/pb"
	"hlekkr/core/vault"
)

func TestRestoreFolderName(t *testing.T) {
	for _, tc := range []struct {
		label string
		index int
		want  string
	}{
		{"Documents", 0, "Documents"},
		{"", 0, "folder-1"},
		{"../escape", 1, "folder-2"},
		{".", 2, "folder-3"},
	} {
		if got := restoreFolderName(tc.label, tc.index); got != tc.want {
			t.Errorf("restoreFolderName(%q, %d) = %q, want %q", tc.label, tc.index, got, tc.want)
		}
	}
}

func restoreTestFolder(id, label string, keyByte byte) *pb.SheetFolder {
	return &pb.SheetFolder{Id: id, Label: label, Keys: []*pb.FolderKey{{
		Generation: 1, Key: bytes.Repeat([]byte{keyByte}, vault.KeySize),
	}}}
}

func restoreTestSheet(t *testing.T, folders ...*pb.SheetFolder) string {
	t.Helper()
	text, err := vault.EncodeSheet(vault.NewSheet(bytes.Repeat([]byte{0x42}, 32), folders, nil, time.Now()))
	if err != nil {
		t.Fatal(err)
	}
	return text
}

// TestRestoreGivesEachFolderADirectory: folders whose names are the same, or
// differ by what a disk may ignore, do not end in one directory, and none of
// them keeps the others from being restored.
func TestRestoreGivesEachFolderADirectory(t *testing.T) {
	for _, tc := range []struct{ labels, dirs []string }{
		{[]string{"same", "same", "other", "same"}, []string{"same", "same (2)", "other", "same (3)"}},
		{[]string{"", "folder-1"}, []string{"folder-1", "folder-1 (2)"}},
		{[]string{"Photos", "photos", "Photos (2)"}, []string{"Photos", "photos (2)", "Photos (2) (2)"}},
		{[]string{"\u00e9t\u00e9", "e\u0301te\u0301"}, []string{"\u00e9t\u00e9", "e\u0301te\u0301 (2)"}},
	} {
		n := newTestNode(t, "restore-names")
		base := filepath.Join(n.dir, "restore")
		folders := make([]*pb.SheetFolder, len(tc.labels))
		for i, label := range tc.labels {
			folders[i] = restoreTestFolder(fmt.Sprintf("folder-%d", i), label, byte(i+1))
		}
		res, err := n.Restore(restoreTestSheet(t, folders...), base)
		if err != nil {
			t.Errorf("%q: %v", tc.labels, err)
			continue
		}
		for i, dir := range tc.dirs {
			if got := res.Folders[folders[i].Id]; got != filepath.Join(base, dir) {
				t.Errorf("%q: %q in %q, want %q", tc.labels, tc.labels[i], got, dir)
			}
		}
		if hasProblem(n, "restore-pending") {
			t.Errorf("%q: waits for a node, and the sheet lists none", tc.labels)
		}
	}
}

func TestRestoreRejectsUnsafeNames(t *testing.T) {
	for _, tc := range []struct {
		name   string
		labels []string
		setup  func(t *testing.T, base string)
	}{
		{name: "unsafe label existing target", labels: []string{"../escape"}, setup: func(t *testing.T, base string) {
			if err := os.MkdirAll(filepath.Join(base, "folder-1"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(base, "folder-1", "keep"), []byte("keep"), 0o644); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := newTestNode(t, "restore-validation")
			base := filepath.Join(n.dir, "restore")
			if tc.setup != nil {
				tc.setup(t, base)
			}
			folders := make([]*pb.SheetFolder, len(tc.labels))
			for i, label := range tc.labels {
				folders[i] = restoreTestFolder(fmt.Sprintf("folder-%d", i), label, byte(i+1))
			}
			if _, err := n.Restore(restoreTestSheet(t, folders...), base); err == nil {
				t.Fatal("invalid restoration layout accepted")
			}
			if len(n.Config().Folders) != 0 {
				t.Fatal("a rejected restoration added folders")
			}
			if _, err := os.Stat(filepath.Join(base, "escape")); !os.IsNotExist(err) {
				t.Fatalf("unsafe label escaped the restore directory: %v", err)
			}
		})
	}
}

func TestRestoreUsesNeutralNamesAndAcceptsEmptyDirectories(t *testing.T) {
	n := newTestNode(t, "restore-names")
	base := filepath.Join(n.dir, "restore")
	folderID := "folder-id-must-not-be-used-as-a-name"
	// A directory named like the folder ID is unrelated to the destination.
	// Its existence must not become a naming oracle for an unsafe label.
	if err := os.MkdirAll(filepath.Join(base, folderID), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, folderID, "keep"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	empty := filepath.Join(base, "Documents")
	if err := os.MkdirAll(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	sheet := restoreTestSheet(t,
		restoreTestFolder(folderID, "../escape", 1),
		restoreTestFolder("second", "Documents", 2),
	)
	res, err := n.Restore(sheet, base)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := res.Folders[folderID], filepath.Join(base, "folder-1"); got != want {
		t.Fatalf("unsafe label destination = %q, want %q", got, want)
	}
	if got, want := res.Folders["second"], empty; got != want {
		t.Fatalf("empty directory destination = %q, want %q", got, want)
	}
	if got := readFile(filepath.Join(base, folderID, "keep")); got != "keep" {
		t.Fatalf("unrelated directory was changed: %q", got)
	}
}

// TestUntrustedNode: a trusted device shares a folder with an untrusted
// node, which keeps it as a vault without a readable byte; a new device
// restores it bit for bit from the recovery sheet and the node alone, and
// the two trusted devices, which never meet, then converge through the node
// (SPEC.md §12, phase 4).
func TestUntrustedNode(t *testing.T) {
	ctx := context.Background()
	a, c := newTestNode(t, "alpha"), newTestNode(t, "vault")
	if err := a.AddFolder(config.Folder{ID: "f", Label: "Documents", Path: a.folder}); err != nil {
		t.Fatal(err)
	}
	big := make([]byte, 3<<20+12345)
	rand.Read(big)
	files := map[string][]byte{
		"secret-name.txt":          []byte("very secret content of the first file"),
		"private-dir/notes.md":     []byte("private notes, never readable on the node"),
		"private-dir/big-file.bin": big,
		"empty.txt":                {},
	}
	for name, data := range files {
		p := filepath.Join(a.folder, name)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, data, 0o640); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.Rescan("f"); err != nil {
		t.Fatal(err)
	}

	// c joins as an untrusted node and is given the folder: it keeps it
	// as a vault on its own.
	join, err := c.CreatePairing(pairing.KindJoin, pairing.Grant{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.UsePairing(ctx, join.Payload, pairing.Grant{Trust: "untrusted", Folders: []string{"f"}}); err != nil {
		t.Fatal(err)
	}
	// 4 files and 1 directory.
	waitFor(t, "vault complete on the node", 30*time.Second, func() bool {
		st, err := c.Folder("f")
		return err == nil && st.Vault != nil && st.Vault.Entries == 5 && st.Vault.Needed == 0
	})
	if c.FolderKeyGeneration("f") != 0 {
		t.Fatal("the node holds a folder key")
	}
	assertNothingReadable(t, c.dir, files)
	st, _ := a.Folder("f")
	if len(st.Nodes) != 1 || st.Nodes[0].Device != c.ID() {
		t.Fatalf("nodes seen by alpha: %+v", st.Nodes)
	}

	// No sheet yet: the folder is in warning until one is made.
	waitFor(t, "no-recovery-sheet on alpha", 10*time.Second, func() bool { return hasProblem(a, "no-recovery-sheet") })
	sheet, err := a.CreateRecoverySheet()
	if err != nil {
		t.Fatal(err)
	}
	if hasProblem(a, "no-recovery-sheet") || len(sheet.Folders) != 1 || len(sheet.Nodes) != 1 || sheet.QR == nil {
		t.Fatalf("sheet %+v", sheet)
	}
	waitFor(t, "record on the node", 10*time.Second, func() bool { return len(c.recoveryRecords()) == 1 })
	if _, err := c.CreateRecoverySheet(); err == nil {
		t.Fatal("a node made a recovery sheet")
	}

	// d, a new device, restores from the sheet and the node only.
	d := newTestNode(t, "delta")
	target := filepath.Join(d.dir, "restore")
	os.MkdirAll(filepath.Join(target, "Documents"), 0o755)
	os.WriteFile(filepath.Join(target, "Documents", "keep.txt"), []byte("mine"), 0o644)
	if _, err := d.Restore(sheet.Text, target); err == nil {
		t.Fatal("restored into a non-empty directory")
	}
	os.Remove(filepath.Join(target, "Documents", "keep.txt"))
	res, err := d.Restore(sheet.Text, target)
	if err != nil {
		t.Fatal(err)
	}
	dst := res.Folders["f"]
	waitFor(t, "files restored", 60*time.Second, func() bool {
		for name, data := range files {
			b, err := os.ReadFile(filepath.Join(dst, name))
			if err != nil || !bytes.Equal(b, data) {
				return false
			}
		}
		return true
	})
	for name := range files {
		sa, _ := os.Stat(filepath.Join(a.folder, name))
		sd, _ := os.Stat(filepath.Join(dst, name))
		if sa.Mode() != sd.Mode() || !sa.ModTime().Equal(sd.ModTime()) {
			t.Fatalf("%s: mode or time differ: %v %v / %v %v", name, sa.Mode(), sa.ModTime(), sd.Mode(), sd.ModTime())
		}
	}
	waitFor(t, "restoration settled", 10*time.Second, func() bool { return !hasProblem(d, "restore-pending") })
	if d.Model().IsKnown(a.ID()) || a.Model().IsKnown(d.ID()) {
		t.Fatal("alpha and delta know each other")
	}

	// Relay: alpha and delta never meet, the node carries their changes.
	os.WriteFile(filepath.Join(dst, "from-delta.txt"), []byte("written on delta"), 0o644)
	d.Rescan("f")
	waitFor(t, "delta's file on alpha", 30*time.Second, func() bool {
		return readFile(filepath.Join(a.folder, "from-delta.txt")) == "written on delta"
	})
	os.WriteFile(filepath.Join(a.folder, "from-alpha.txt"), []byte("written on alpha"), 0o644)
	a.Rescan("f")
	waitFor(t, "alpha's file on delta", 30*time.Second, func() bool {
		return readFile(filepath.Join(dst, "from-alpha.txt")) == "written on alpha"
	})
	assertNothingReadable(t, c.dir, map[string][]byte{"from-delta.txt": []byte("written on delta"), "from-alpha.txt": []byte("written on alpha")})
	for _, n := range []*tnode{a, d} {
		for _, p := range n.Status().Problems {
			if p.Level == StateError {
				t.Fatalf("%s: %+v", n.Name(), p)
			}
		}
	}

	// The node knows delta through the sheet alone, until it is paired with
	// it: delta is then an ordinary trusted device of the node, which a key
	// change does not cut off (docs/CRYPTO.md §6.7).
	if !c.isRestored(d.ID()) {
		t.Fatal("delta is not marked as restored on the node")
	}
	offerD, err := d.CreatePairing(pairing.KindPair, pairing.Grant{})
	if err != nil {
		t.Fatal(err)
	}
	if res, err := c.UsePairing(ctx, offerD.Payload, pairing.Grant{}); err != nil || !res.Already || c.isRestored(d.ID()) {
		t.Fatalf("pairing the node with delta: %+v %v, restored=%v", res, err, c.isRestored(d.ID()))
	}

	// A new key: the node gets everything again from alpha, sealed with
	// it, then forgets the old one. delta, which never meets alpha, does not
	// get the new key and says so (documented limit, docs/CRYPTO.md §6.6).
	gen, err := a.RotateKey("f")
	if err != nil || gen != 2 {
		t.Fatalf("rotate: %d %v", gen, err)
	}
	waitFor(t, "old key retired on the node", 60*time.Second, func() bool {
		st, err := c.Folder("f")
		r, _ := c.runner("f")
		retired, _ := r.store.Retired()
		return err == nil && len(retired) == 1 && st.Vault.Needed == 0
	})
	if !hasProblem(a, "no-recovery-sheet") {
		t.Fatal("the sheet does not cover generation 2, a problem is expected")
	}
	waitFor(t, "delta told its key is retired", 30*time.Second, func() bool { return hasProblem(d, "vault-key-retired") })

	// The sheet made before the rotation opens nothing any more: whoever
	// holds it is not registered by the node (docs/CRYPTO.md §6.7).
	e := newTestNode(t, "epsilon")
	if _, err := e.Restore(sheet.Text, filepath.Join(e.dir, "restore")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "sheet made before the rotation refused by the node", 30*time.Second, func() bool {
		past, _, cancel := c.Events().Subscribe(0)
		cancel()
		for _, ev := range past {
			if ev.Type == "recovery-refused" && ev.Device == e.ID().String() {
				return true
			}
		}
		return false
	})
	if c.Model().IsKnown(e.ID()) || !hasProblem(e, "restore-pending") {
		t.Fatal("the holder of an outdated sheet was registered by the node")
	}
	e.Stop()
	// A sheet made after it does.
	sheet2, err := a.CreateRecoverySheet()
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "new record on the node", 10*time.Second, func() bool { return len(c.recoveryRecords()) == 2 })
	g := newTestNode(t, "eta")
	res2, err := g.Restore(sheet2.Text, filepath.Join(g.dir, "restore"))
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "files restored from the new sheet", 60*time.Second, func() bool {
		return readFile(filepath.Join(res2.Folders["f"], "secret-name.txt")) == string(files["secret-name.txt"])
	})

	// A block altered on the node's own disk is never served, and the node
	// says so.
	var blockFile string
	filepath.WalkDir(c.dir, func(p string, e fs.DirEntry, err error) error {
		if err == nil && !e.IsDir() && filepath.Base(filepath.Dir(filepath.Dir(p))) == "blocks" {
			blockFile = p
			return fs.SkipAll
		}
		return nil
	})
	b, err := os.ReadFile(blockFile)
	if err != nil {
		t.Fatal(err)
	}
	id, err := hex.DecodeString(filepath.Base(blockFile))
	if err != nil {
		t.Fatal(err)
	}
	b[len(b)/2] ^= 1
	os.WriteFile(blockFile, b, 0o600)
	resp := c.model.HandleBlockRequest(a.id.ID, &pb.BlockRequest{Id: 1, Folder: "f", Hash: id, Size: uint32(len(b)), Encrypted: true})
	if len(resp.Data) > 0 || resp.Error != pb.BlockError_BLOCK_NOT_FOUND {
		t.Fatalf("corrupt block served: %v, %d bytes", resp.Error, len(resp.Data))
	}
	// The first request that meets the block reports it: maybe another
	// device's, a moment before this one.
	waitFor(t, "corrupt block reported on the node", 10*time.Second, func() bool {
		past, _, cancel := c.Events().Subscribe(0)
		cancel()
		return slices.ContainsFunc(past, func(e Event) bool { return e.Type == "vault-block-corrupt" })
	})
	// It asks the block again of a device that has the file, and the problem
	// goes with it.
	waitFor(t, "corrupt block received again", 10*time.Second, func() bool {
		b, _ := os.ReadFile(blockFile)
		sum := sha256.Sum256(b)
		return bytes.Equal(sum[:], id) && !hasProblem(c, "vault-block-corrupt")
	})
}

// assertNothingReadable walks dir and fails if a file name or content of
// files appears in any file there (names are checked in paths too).
// TestRestoredDeviceLimitedToItsSheet: a device the node knows through a
// recovery sheet gets the vaults the sheet opens and nothing else, before
// and after a key change, and what it signs or registers is ignored
// (docs/CRYPTO.md §6.7).
func TestRestoredDeviceLimitedToItsSheet(t *testing.T) {
	ctx := context.Background()
	a, c := newTestNode(t, "alpha"), newTestNode(t, "vault")
	for id, path := range map[string]string{"f": a.folder, "g": filepath.Join(a.dir, "sync2")} {
		os.MkdirAll(path, 0o755)
		if err := os.WriteFile(filepath.Join(path, id+".txt"), []byte("content of "+id), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := a.AddFolder(config.Folder{ID: id, Label: "folder-" + id, Path: path}); err != nil {
			t.Fatal(err)
		}
	}
	join, err := c.CreatePairing(pairing.KindJoin, pairing.Grant{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.UsePairing(ctx, join.Payload, pairing.Grant{Trust: "untrusted", Folders: []string{"f", "g"}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "vaults complete on the node", 30*time.Second, func() bool {
		for _, id := range []string{"f", "g"} {
			if st, err := c.Folder(id); err != nil || st.Vault == nil || st.Vault.Entries != 1 || st.Vault.Needed != 0 {
				return false
			}
		}
		return true
	})
	sheet, err := a.CreateRecoverySheet()
	if err != nil || len(sheet.Folders) != 2 {
		t.Fatalf("sheet: %+v %v", sheet, err)
	}
	waitFor(t, "record on the node", 10*time.Second, func() bool { return len(c.recoveryRecords()) == 1 })
	shares := func(folder string, n *tnode) bool {
		fc, ok := c.Config().Folder(folder)
		return ok && slices.Contains(fc.Devices, n.ID().String())
	}
	restore := func(name string) (*tnode, map[string]string) {
		t.Helper()
		n := newTestNode(t, name)
		res, err := n.Restore(sheet.Text, filepath.Join(n.dir, "restore"))
		if err != nil {
			t.Fatal(err)
		}
		return n, res.Folders
	}

	// Restored before any key change: both vaults.
	early, dirs := restore("early")
	waitFor(t, "both folders restored", 60*time.Second, func() bool {
		return readFile(filepath.Join(dirs["f"], "f.txt")) == "content of f" && readFile(filepath.Join(dirs["g"], "g.txt")) == "content of g"
	})
	if !c.isRestored(early.ID()) || !shares("f", early) || !shares("g", early) {
		t.Fatal("restored device: not marked, or a vault its sheet opens is missing")
	}
	// What it signs is no statement of the group for the node, and the
	// record of a sheet it makes is not registered.
	rev, err := pairing.Revoke(early.id, a.ID(), time.Now(), nil)
	if err != nil {
		t.Fatal(err)
	}
	c.handleStatements(early.ID(), []*pb.SignedStatement{rev.Signed})
	if !c.Model().IsKnown(a.ID()) || !hasEvent(c, "untrusted-statement", early.ID()) || hasProblem(c, "untrusted-statement") {
		t.Fatal("the node applied a revocation signed by a restored device, or made a problem of it")
	}
	if _, err := early.CreateRecoverySheet(); err != nil {
		t.Fatal(err)
	}
	c.receiveRecords(early.ID(), early.recoveryRecords())
	if len(c.recoveryRecords()) != 1 {
		t.Fatal("the node registered a recovery record sent by a restored device")
	}
	// Nor does it get a vault made for it.
	c.acceptOffer(early.ID(), "h")
	if _, err := c.runner("h"); err == nil {
		t.Fatal("a restored device had a vault created")
	}

	// The key of f changes: the sheet stops opening f, for the device that
	// was restored before as for one that comes after.
	if gen, err := a.RotateKey("f"); err != nil || gen != 2 {
		t.Fatalf("rotate: %d %v", gen, err)
	}
	waitFor(t, "f taken from the device restored before the key change", 60*time.Second, func() bool {
		return !shares("f", early) && shares("g", early) && hasEvent(c, "recovery-refused", early.ID())
	})
	if !c.Model().IsKnown(early.ID()) || !c.isRestored(early.ID()) {
		t.Fatal("device restored before the key change: removed although its sheet still opens a vault")
	}
	late, dirs := restore("late")
	waitFor(t, "g restored after the key change", 60*time.Second, func() bool {
		return readFile(filepath.Join(dirs["g"], "g.txt")) == "content of g"
	})
	// Both offer f as well, in every cluster configuration.
	c.acceptOffer(late.ID(), "f")
	c.acceptOffer(early.ID(), "f")
	if shares("f", late) || shares("f", early) || !shares("g", late) || !shares("f", a) {
		t.Fatal("an outdated sheet got the vault it no longer opens")
	}
	if _, err := os.Stat(filepath.Join(dirs["f"], "f.txt")); err == nil {
		t.Fatal("f restored from an outdated sheet")
	}

	// The key of g changes too: nothing is left to them, they are removed.
	if gen, err := a.RotateKey("g"); err != nil || gen != 2 {
		t.Fatalf("rotate: %d %v", gen, err)
	}
	waitFor(t, "restored devices removed", 60*time.Second, func() bool {
		return !c.Model().IsKnown(early.ID()) && !c.Model().IsKnown(late.ID()) && !c.isRestored(early.ID()) && !c.isRestored(late.ID())
	})
	if !c.Model().IsKnown(a.ID()) {
		t.Fatal("alpha removed")
	}
}

// A node that presents altered entries over and over makes one notice, written
// to the disk when it appears: what follows does not wear it out.
func TestRepeatedAlterationsAreWrittenOnce(t *testing.T) {
	n := newTestNode(t, "alpha")
	altered := model.Event{Type: "vault-tampered", Folder: "f", Device: n.ID().String(), Count: 1, Message: "altered entry"}
	written := func() os.FileInfo {
		t.Helper()
		fi, err := os.Stat(n.statePath())
		if err != nil {
			t.Fatal(err)
		}
		return fi
	}
	n.modelEvent(altered)
	first := written()
	for range 50 {
		n.modelEvent(altered)
	}
	if now := written(); !os.SameFile(first, now) || !first.ModTime().Equal(now.ModTime()) {
		t.Fatal("the state is written again for a notice it holds")
	}
	if got := n.Dismiss("vault-tampered", "f", ""); got != 1 {
		t.Fatalf("%d notices dismissed, want 1", got)
	}
	n.modelEvent(altered)
	raw, err := os.ReadFile(n.statePath())
	if err != nil || !bytes.Contains(raw, []byte("vault-tampered")) {
		t.Fatalf("a notice that comes back is not written (%v)", err)
	}
}

func assertNothingReadable(t *testing.T, dir string, files map[string][]byte) {
	t.Helper()
	var needles [][]byte
	for name, data := range files {
		needles = append(needles, []byte(filepath.Base(name)))
		if len(data) >= 16 {
			needles = append(needles, data[:16])
		}
	}
	needles = append(needles, []byte("private-dir"))
	err := filepath.WalkDir(dir, func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		for _, n := range needles {
			if bytes.Contains([]byte(path), n) {
				t.Errorf("name %q in path %s", n, path)
			}
		}
		if e.IsDir() {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, n := range needles {
			if bytes.Contains(b, n) {
				t.Errorf("%q in clear in %s", n, path)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
