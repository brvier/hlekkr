package index

import (
	"cmp"
	"crypto/sha256"
	"fmt"
	"slices"
	"testing"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
)

func fileOf(name string, contents ...string) *pb.FileInfo {
	fi := &pb.FileInfo{Name: name, Type: pb.FileType_FILE, Version: ver(1, 1)}
	for _, c := range contents {
		h := sha256.Sum256([]byte(c))
		fi.Blocks = append(fi.Blocks, &pb.BlockInfo{Hash: h[:], Size: uint32(len(c))})
	}
	return fi
}

func sealedBlock(key byte, content string) VaultBlock {
	h := sha256.Sum256([]byte(content))
	id := sha256.Sum256(append([]byte{key}, h[:]...))
	return VaultBlock{KeyID: keyID(key), Hash: h[:], ID: id[:]}
}

// The encrypted ID of a block is kept for as long as a file has the block:
// after that, nothing here could answer a node that asks for it, and a large
// file written again every day would fill the index.
func TestSealedBlocksOfNoFileAreForgotten(t *testing.T) {
	d, _ := openTest(t)
	put := func(files ...*pb.FileInfo) {
		t.Helper()
		if err := d.Update(func(tx *Tx) error {
			for _, fi := range files {
				if err := tx.PutLocal(fi); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	defer func(n int64) { sealedPage = n }(sealedPage)
	sealedPage = 7 // a clean-up of many pages

	put(fileOf("kept", "a", "b"), fileOf("changed", "b", "c"), fileOf("deleted", "d"))
	var blocks []VaultBlock
	for _, c := range []string{"a", "b", "c", "d"} {
		blocks = append(blocks, sealedBlock(1, c), sealedBlock(2, c))
	}
	for i := range 40 {
		blocks = append(blocks, sealedBlock(1, fmt.Sprint("earlier ", i)))
	}
	if err := d.PutVaultBlocks(blocks); err != nil {
		t.Fatal(err)
	}
	put(fileOf("changed", "b", "e"), &pb.FileInfo{Name: "deleted", Type: pb.FileType_FILE, Deleted: true, Version: ver(1, 2)})

	n, err := d.ForgetVaultBlocks()
	if err != nil || n != 44 {
		t.Fatalf("%d blocks forgotten (%v), want 44", n, err)
	}
	for _, b := range blocks {
		got, err := d.VaultBlockID(b.KeyID, b.Hash)
		if err != nil {
			t.Fatal(err)
		}
		a, bb := sealedBlock(1, "a"), sealedBlock(1, "b")
		want := slices.Equal(b.Hash, a.Hash) || slices.Equal(b.Hash, bb.Hash)
		if (got != nil) != want {
			t.Fatalf("block %x under key %x: known %v, want %v", b.Hash[:4], b.KeyID[:1], got != nil, want)
		}
	}
	if n, err := d.ForgetVaultBlocks(); err != nil || n != 0 {
		t.Fatalf("%d more blocks forgotten (%v)", n, err)
	}
}

// The encrypted IDs of a replaced key go with the ones of no file, whatever
// their number: a folder whose key is renewed would keep one row more per
// block each time.
func TestSealedBlocksOfReplacedKeysAreForgotten(t *testing.T) {
	d, _ := openTest(t)
	defer func(n int64) { sealedPage = n }(sealedPage)
	sealedPage = 7
	const files = 30
	var blocks []VaultBlock
	if err := d.Update(func(tx *Tx) error {
		for i := range files {
			c := fmt.Sprint("content ", i)
			blocks = append(blocks, sealedBlock(1, c), sealedBlock(2, c), sealedBlock(3, c))
			if err := tx.PutLocal(fileOf(fmt.Sprint(i), c)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.PutVaultBlocks(append(blocks, sealedBlock(3, "of no file"))); err != nil {
		t.Fatal(err)
	}
	if n, err := d.ForgetVaultBlocks(keyID(1), keyID(2), keyID(4)); err != nil || n != 2*files+1 {
		t.Fatalf("%d forgotten (%v), want the %d of both keys and one", n, err, 2*files)
	}
	for _, b := range blocks {
		if got, err := d.VaultBlockID(b.KeyID, b.Hash); err != nil || (got != nil) != slices.Equal(b.KeyID, keyID(3)) {
			t.Fatalf("block %x under key %x: known %v (%v)", b.Hash[:4], b.KeyID[:1], got != nil, err)
		}
	}
}

// A node may hold something under a replaced key until it says that it retired
// it, or until what it presents shows that it never had anything under it.
func TestNodeMayHold(t *testing.T) {
	entry := func(name string, key byte) NodeEntry {
		return NodeEntry{FileID: []byte(fmt.Sprint(name, key)), KeyID: keyID(key), Generation: uint32(key), Name: name}
	}
	file := func(name string, seq uint64) *pb.FileInfo { return &pb.FileInfo{Name: name, Sequence: seq} }
	dev, start := identity.DeviceID{1}, proto.Uint64(0)
	for _, tt := range []struct {
		name string
		read func(t *testing.T, d *DB) error
		want bool
	}{
		{"nothing read", func(*testing.T, *DB) error { return nil }, true},
		{"holds some", func(t *testing.T, d *DB) error {
			d.put(t, dev, "i", start, []NodeEntry{entry("a", 1), entry("a", 2)}, file("a", 1))
			return nil
		}, true},
		{"not read up to the current key", func(t *testing.T, d *DB) error {
			d.put(t, dev, "i", start, []NodeEntry{entry("a", 3)}, file("a", 1))
			return nil
		}, true},
		{"never had any", func(t *testing.T, d *DB) error {
			d.put(t, dev, "i", start, []NodeEntry{entry("a", 2)}, file("a", 1))
			return nil
		}, false},
		{"retired", func(t *testing.T, d *DB) error {
			d.put(t, dev, "i", start, []NodeEntry{entry("a", 1)}, file("a", 1))
			return d.RetireNodeKeys(dev, [][]byte{keyID(1)})
		}, false},
		{"retired, about to be read again", func(t *testing.T, d *DB) error {
			return cmp.Or(d.RetireNodeKeys(dev, [][]byte{keyID(1)}), d.RereadNode(dev))
		}, false},
		{"another one is retired", func(t *testing.T, d *DB) error {
			d.put(t, dev, "i", start, []NodeEntry{entry("a", 1), entry("a", 2)}, file("a", 1))
			return d.RetireNodeKeys(dev, [][]byte{keyID(3)})
		}, true},
		{"about to be read again", func(t *testing.T, d *DB) error {
			d.put(t, dev, "i", start, []NodeEntry{entry("a", 2)}, file("a", 1))
			return d.RereadNode(dev)
		}, true},
		{"does not say what it presents", func(t *testing.T, d *DB) error { // 0.14.4
			d.put(t, dev, "i", nil, []NodeEntry{entry("a", 2)}, file("a", 1))
			return nil
		}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d, _ := openTest(t)
			if err := tt.read(t, d); err != nil {
				t.Fatal(err)
			}
			if got, err := d.NodeMayHold(dev, keyID(1), keyID(2)); err != nil || got != tt.want {
				t.Errorf("may hold something: %v (%v), want %v", got, err, tt.want)
			}
		})
	}
}

// Unrecorded names the files that a device sent without knowing by which IDs
// a node asks for their blocks.
func TestUnrecordedBlocks(t *testing.T) {
	d, _ := openTest(t)
	if err := d.Update(func(tx *Tx) error {
		for _, fi := range []*pb.FileInfo{fileOf("a", "1", "2"), fileOf("b", "1"), fileOf("c", "3"), fileOf("empty"), fileOf("later", "4")} {
			if err := tx.PutLocal(fi); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.PutVaultBlocks([]VaultBlock{sealedBlock(1, "1"), sealedBlock(2, "2")}); err != nil {
		t.Fatal(err)
	}
	list := func(key byte, after string, limit int) []string {
		t.Helper()
		names, err := d.Unrecorded(keyID(key), 4, after, limit)
		if err != nil {
			t.Fatal(err)
		}
		return names
	}
	if got := list(1, "", 10); !slices.Equal(got, []string{"a", "c"}) {
		t.Fatalf("under the first key: %v", got)
	}
	if got := list(2, "", 2); !slices.Equal(got, []string{"a", "b"}) {
		t.Fatalf("first page under the second key: %v", got)
	}
	if got := list(2, "b", 2); !slices.Equal(got, []string{"c"}) {
		t.Fatalf("second page under the second key: %v", got)
	}
}

// A file sent again gets a number after all the others, and is otherwise the
// same.
func TestSendAgain(t *testing.T) {
	d, _ := openTest(t)
	if err := d.Update(func(tx *Tx) error {
		if err := tx.PutLocalCtime(fileOf("a", "1"), 7); err != nil {
			return err
		}
		return tx.PutLocal(fileOf("b", "2"))
	}); err != nil {
		t.Fatal(err)
	}
	last := d.Sequence()
	for _, name := range []string{"a", "none"} {
		if err := d.SendAgain(name); err != nil {
			t.Fatal(err)
		}
	}
	files, err := d.LocalSince(last, 10)
	if err != nil || len(files) != 1 || files[0].Name != "a" {
		t.Fatalf("to be sent again: %v (%v)", files, err)
	}
	if _, ctime, err := d.LocalCtime("a"); err != nil || ctime != 7 {
		t.Fatalf("change time %d (%v), want 7", ctime, err)
	}
	h := sha256.Sum256([]byte("1"))
	if locs, err := d.BlockLocations(h[:]); err != nil || len(locs) != 1 {
		t.Fatalf("blocks of the file: %v (%v)", locs, err)
	}
	if all, err := d.LocalSince(0, 10); err != nil || len(all) != 2 {
		t.Fatalf("%d entries (%v), want 2", len(all), err)
	}
}
