package node

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/pairing"
	"hlekkr/core/protocol/pb"
)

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
	if !hasProblem(c, "vault-block-corrupt") {
		t.Fatal("corrupt block not reported on the node")
	}
}

// assertNothingReadable walks dir and fails if a file name or content of
// files appears in any file there (names are checked in paths too).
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
