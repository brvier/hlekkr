package vault

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/brand"
	"hlekkr/core/identity"
	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

// What a node refuses from a device, and what a trusted device refuses even
// from someone who holds the folder key: the sender may be mistaken, or its
// memory at fault, and what is stored here may be the last copy.

// A device that has not received the new key goes on sealing with the old
// one. The entry it adds after the asking device read the index is the only
// copy of that work, and there are not more entries under the old key than
// under the new one to give it away.
func TestPurgeKeepsAnEntryTheDeviceHasNotRead(t *testing.T) {
	old, cur := testKey(t, "f", 1, 1), testKey(t, "f", 2, 2)
	dev, late := identity.ComputeID([]byte("a"), nil), identity.ComputeID([]byte("late"), nil)
	st := newStore(t)
	f := NewFolder(st.Store, testClock, nil)
	n := keep(t, f, dev, 0, old, "x", "y")
	keep(t, f, dev, n, cur, "x", "y")
	request := &pb.VaultPurge{Folder: "f", Generation: 2, KeepKeyId: cur.ID, ForgetKeyIds: [][]byte{old.ID}, IndexId: st.IndexID(), MaxSequence: st.Sequence()}

	latest := []byte("the latest work, under the old key only")
	_, sf := sealedFile(t, old, "x", latest, 2)
	if _, err := f.ApplyRemote(late, []byte("L"), nil, []*pb.SealedFile{sf}); err != nil {
		t.Fatal(err)
	}
	blocks := blocksOf(t, old, latest)
	if pst, err := f.Pull(context.Background(), blocks); err != nil || pst.Applied != 1 {
		t.Fatalf("setup: %+v, %v", pst, err)
	}
	var refused PurgeRefused
	if removed, err := st.Purge(request); removed != 0 || !errors.As(err, &refused) {
		t.Fatalf("purge removed %d entries: %v", removed, err)
	}
	for id, data := range blocks {
		if got, err := st.ReadBlock([]byte(id)); err != nil || !bytes.Equal(got, data) {
			t.Fatalf("the latest work is gone from the node: %v", err)
		}
	}

	// Once the device read it and sealed it again, nothing is lost with it.
	_, again := sealedFile(t, cur, "x", latest, 2)
	again.Sequence = 9
	if _, err := f.ApplyRemote(dev, []byte("A"), nil, []*pb.SealedFile{again}); err != nil {
		t.Fatal(err)
	}
	if pst, err := f.Pull(context.Background(), blocksOf(t, cur, latest)); err != nil || pst.Applied != 1 {
		t.Fatalf("setup: %+v, %v", pst, err)
	}
	request.MaxSequence = st.Sequence()
	if removed, err := st.Purge(request); err != nil || removed != 2 {
		t.Fatalf("setup: valid purge removed %d entries: %v", removed, err)
	}
}

// An entry becomes the node's own only with every block it needs, and only if
// it is newer: the one it replaces may be the only copy of that file.
func TestStoreCommitsOnlyWholeAndNewerEntries(t *testing.T) {
	k := testKey(t, "f", 1, 1)
	st := newStore(t)
	entry := func(data string, version *pb.Vector) (*pb.SealedFile, *pb.Envelope, src) {
		fi, _ := sealedFile(t, k, "doc", []byte(data), 1)
		fi.Version = version
		sf, err := k.Seal(fi)
		if err != nil {
			t.Fatal(err)
		}
		env, err := ParseEnvelope("f", sf)
		if err != nil {
			t.Fatal(err)
		}
		return sf, env, blocksOf(t, k, []byte(data))
	}
	put := func(blocks src) {
		for id, data := range blocks {
			if err := st.PutBlock([]byte(id), data, testNow); err != nil {
				t.Fatal(err)
			}
		}
	}
	kept := func() *pb.Vector {
		files, err := st.LocalSince(0, 10)
		if err != nil {
			t.Fatal(err)
		}
		if len(files) == 0 {
			return nil
		}
		env, err := ParseEnvelope("f", files[0])
		if err != nil || len(files) != 1 {
			t.Fatalf("%d entries, %v", len(files), err)
		}
		return env.Version
	}
	vec := func(counters ...uint64) *pb.Vector {
		v := &pb.Vector{}
		for i := 0; i < len(counters); i += 2 {
			v.Counters = append(v.Counters, &pb.Counter{Id: counters[i], Value: counters[i+1]})
		}
		return v
	}

	current := vec(7, 5)
	sf, env, blocks := entry("the current version", current)
	if _, err := st.Commit(sf, env, testNow); !errors.Is(err, errBlockMissing) || kept() != nil {
		t.Fatalf("entry without its block: %v, kept %v", err, kept())
	}
	put(blocks)
	if _, err := st.Commit(sf, env, testNow); err != nil {
		t.Fatal(err)
	}
	for what, version := range map[string]*pb.Vector{"older": vec(7, 4), "the same version": vec(7, 5), "concurrent": vec(8, 9)} {
		sf, env, blocks := entry("another version, "+what, version)
		put(blocks)
		if _, err := st.Commit(sf, env, testNow); !errors.Is(err, errNotNewer) {
			t.Errorf("%s: %v", what, err)
		}
		if v := kept(); index.Compare(v, current) != index.Equal {
			t.Fatalf("%s replaced the current version: %v", what, v)
		}
	}
	sf, env, blocks = entry("the next version", vec(7, 6))
	put(blocks)
	if _, err := st.Commit(sf, env, testNow); err != nil || index.Compare(kept(), vec(7, 6)) != index.Equal {
		t.Fatalf("setup: newer entry: %v, kept %v", err, kept())
	}
}

// A block is stored under the hash of what it holds: altered on the way, it
// would take the place of the good one for ever.
func TestStoreRefusesBlockThatIsNotItsID(t *testing.T) {
	st := newStore(t)
	good := []byte("an encrypted block")
	bad := bytes.Clone(good)
	bad[0] ^= 1
	if err := st.PutBlock(sum(good), bad, testNow); err == nil || errors.Is(err, ErrStorage) {
		t.Errorf("altered block: %v", err)
	}
	if ok, err := st.HasBlock(sum(good)); err != nil || ok {
		t.Errorf("altered block kept: %v, %v", ok, err)
	}
	huge := make([]byte, MaxBlockSize+1)
	if err := st.PutBlock(sum(huge), huge, testNow); err == nil {
		t.Error("block over the size limit accepted")
	}
	if err := st.PutBlock(sum(good), good, testNow); err != nil {
		t.Errorf("setup: %v", err)
	}
}

// What the envelope says, all that the node and its order of versions rely
// on, is what the sealed entry says, whoever sealed it.
func TestUnsealChecksEntryAgainstEnvelope(t *testing.T) {
	k := testKey(t, "f", 1, 1)
	ring := NewKeyring("f", []*Key{k})
	fi, sf := sealedFile(t, k, "doc", []byte("content"), 3)
	env, err := ParseEnvelope("f", sf)
	if err != nil {
		t.Fatal(err)
	}
	seal := func(fi *pb.FileInfo, envelope []byte) *pb.SealedFile {
		plain, err := marshal(fi)
		if err != nil {
			t.Fatal(err)
		}
		return &pb.SealedFile{Envelope: envelope, Sealed: k.meta.Seal(nil, nil, plain, envelope)}
	}
	if _, err := ring.Unseal(seal(fi, sf.Envelope)); err != nil {
		t.Fatalf("setup: %v", err)
	}
	for what, change := range map[string]func(fi *pb.FileInfo, env *pb.Envelope){
		"another version":      func(_ *pb.FileInfo, env *pb.Envelope) { env.Version.Counters[0].Value++ },
		"a concurrent version": func(_ *pb.FileInfo, env *pb.Envelope) { env.Version.Counters[0].Id++ },
		"a deletion": func(_ *pb.FileInfo, env *pb.Envelope) {
			env.Deleted, env.Blocks = true, nil
		},
		"a deletion of a file without a block": func(fi *pb.FileInfo, env *pb.Envelope) {
			fi.Blocks, env.Deleted, env.Blocks = nil, true, nil
		},
		"another block":        func(_ *pb.FileInfo, env *pb.Envelope) { env.Blocks[0].Id = sum([]byte("other")) },
		"another size":         func(_ *pb.FileInfo, env *pb.Envelope) { env.Blocks[0].Size++ },
		"one more block":       func(_ *pb.FileInfo, env *pb.Envelope) { env.Blocks = append(env.Blocks, env.Blocks[0]) },
		"another file, sealed": func(fi *pb.FileInfo, _ *pb.Envelope) { fi.Name = "other" },
	} {
		fi, env := proto.CloneOf(fi), proto.CloneOf(env)
		change(fi, env)
		envelope, err := marshal(env)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ring.Unseal(seal(fi, envelope)); !errors.Is(err, ErrTampered) {
			t.Errorf("%s: got %v, want tampering", what, err)
		}
	}

	// The envelope as it was sealed, to the byte: a field this version does
	// not know could otherwise be added on the way.
	extended := &pb.SealedFile{Envelope: append(bytes.Clone(sf.Envelope), 0xfa, 0x7f, 0x01, 'x'), Sealed: sf.Sealed}
	if _, err := ParseEnvelope("f", extended); err != nil {
		t.Fatalf("setup: %v", err)
	}
	if _, err := ring.Unseal(extended); !errors.Is(err, ErrTampered) {
		t.Errorf("envelope extended after sealing: got %v, want tampering", err)
	}
	// A node has no key to tell: the folder is written in the envelope.
	if _, err := ParseEnvelope("g", sf); err == nil {
		t.Error("the entry of a folder accepted in another one")
	}
}

// The hash of the content decides, even for a ciphertext that has the right
// identifier and opens with the right key.
func TestDecryptBlockChecksTheContent(t *testing.T) {
	k := testKey(t, "f", 1, 1)
	wanted, other := []byte("the block of the entry"), []byte("another content")
	aead, err := k.blockAEAD(sum(wanted))
	if err != nil {
		t.Fatal(err)
	}
	// Encrypted the way EncryptBlock does, without its own check.
	encrypted := func(p []byte) []byte { return aead.Seal(nil, zeroNonce, p, []byte(brand.BlockAD)) }
	c := encrypted(wanted)
	if got, err := k.DecryptBlock(sum(wanted), sum(c), c); err != nil || !bytes.Equal(got, wanted) {
		t.Fatalf("setup: %v", err)
	}
	c = encrypted(other)
	if _, err := k.DecryptBlock(sum(wanted), sum(c), c); !errors.Is(err, ErrTampered) {
		t.Fatalf("another content under the key of the block: %v", err)
	}
}
