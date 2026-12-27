package vault

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"testing"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

func testKey(t testing.TB, folder string, gen uint32, fill byte) *Key {
	t.Helper()
	k, err := NewKey(folder, gen, bytes.Repeat([]byte{fill}, KeySize))
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func sum(b []byte) []byte { h := sha256.Sum256(b); return h[:] }

// sealedFile builds an entry with encrypted blocks for name, as a trusted
// device would.
func sealedFile(t testing.TB, k *Key, name string, data []byte, version uint64) (*pb.FileInfo, *pb.SealedFile) {
	t.Helper()
	fi := &pb.FileInfo{Name: name, Size: int64(len(data)), ModifiedNs: 1234, Permissions: 0o644,
		Version: &pb.Vector{Counters: []*pb.Counter{{Id: 7, Value: version}}}, ModifiedBy: 7, Sequence: 3}
	for off := 0; off < len(data); off += index.BlockSize {
		p := data[off:min(off+index.BlockSize, len(data))]
		_, id, err := k.EncryptBlock(sum(p), p)
		if err != nil {
			t.Fatal(err)
		}
		fi.Blocks = append(fi.Blocks, &pb.BlockInfo{Hash: sum(p), Size: uint32(len(p)), EncryptedHash: id})
	}
	sf, err := k.Seal(fi)
	if err != nil {
		t.Fatal(err)
	}
	return fi, sf
}

func TestKeyDerivation(t *testing.T) {
	a, b := testKey(t, "f", 1, 1), testKey(t, "f", 1, 1)
	if !bytes.Equal(a.ID, b.ID) || !bytes.Equal(a.FileID("x"), b.FileID("x")) {
		t.Fatal("derivation is not deterministic")
	}
	for _, o := range []*Key{testKey(t, "g", 1, 1), testKey(t, "f", 2, 1), testKey(t, "f", 1, 2)} {
		if bytes.Equal(a.ID, o.ID) || bytes.Equal(a.FileID("x"), o.FileID("x")) {
			t.Fatalf("folder, generation and key must all change the derived values")
		}
	}
	if bytes.Equal(a.FileID("x"), a.FileID("y")) || len(a.FileID("x")) != FileIDSize || len(a.ID) != KeyIDSize {
		t.Fatal("bad file IDs")
	}
	if _, err := NewKey("f", 0, make([]byte, 32)); err == nil {
		t.Fatal("generation 0 accepted")
	}
	if _, err := NewKey("f", 1, make([]byte, 16)); err == nil {
		t.Fatal("short key accepted")
	}
}

func TestBlockEncryption(t *testing.T) {
	k := testKey(t, "f", 1, 1)
	p := []byte("some block content")
	c1, id1, err := k.EncryptBlock(sum(p), p)
	if err != nil {
		t.Fatal(err)
	}
	c2, id2, _ := k.EncryptBlock(sum(p), p)
	if !bytes.Equal(c1, c2) || !bytes.Equal(id1, id2) || !bytes.Equal(id1, sum(c1)) {
		t.Fatal("convergent encryption must be deterministic and addressed by the ciphertext hash")
	}
	if len(c1) != len(p)+Overhead || bytes.Contains(c1, p[:8]) {
		t.Fatal("unexpected ciphertext")
	}
	if c3, _, _ := testKey(t, "f", 1, 2).EncryptBlock(sum(p), p); bytes.Equal(c1, c3) {
		t.Fatal("another key gives the same ciphertext")
	}
	if got, err := k.DecryptBlock(sum(p), id1, c1); err != nil || !bytes.Equal(got, p) {
		t.Fatalf("decrypt: %v", err)
	}
	bad := bytes.Clone(c1)
	bad[3] ^= 1
	if _, err := k.DecryptBlock(sum(p), id1, bad); !errors.Is(err, ErrTampered) {
		t.Fatalf("altered block: %v", err)
	}
	if _, err := k.DecryptBlock(sum(p), sum(bad), bad); !errors.Is(err, ErrTampered) {
		t.Fatalf("altered block with matching ID: %v", err)
	}
	q := []byte("another block content")
	cq, idq, _ := k.EncryptBlock(sum(q), q)
	if _, err := k.DecryptBlock(sum(p), idq, cq); !errors.Is(err, ErrTampered) {
		t.Fatalf("substituted block: %v", err)
	}
	if _, _, err := k.EncryptBlock(sum(q), p); err == nil {
		t.Fatal("block encrypted under a wrong hash")
	}
}

func TestSealOpen(t *testing.T) {
	k := testKey(t, "f", 1, 1)
	ring := NewKeyring("f", []*Key{k})
	data := bytes.Repeat([]byte("abc"), index.BlockSize/2)
	fi, sf := sealedFile(t, k, "dir/doc.txt", data, 5)
	sf.Sequence = 42
	o, err := ring.Unseal(sf)
	if err != nil {
		t.Fatal(err)
	}
	want := proto.Clone(fi).(*pb.FileInfo)
	want.Sequence = 42
	if !proto.Equal(o.File, want) {
		t.Fatalf("got %v\nwant %v", o.File, want)
	}
	if bytes.Contains(sf.Envelope, []byte("doc.txt")) || bytes.Contains(sf.Sealed, []byte("doc.txt")) {
		t.Fatal("name in clear")
	}
	env, err := ParseEnvelope("f", sf)
	if err != nil || len(env.Blocks) != 2 || env.Blocks[0].Size != index.BlockSize+Overhead {
		t.Fatalf("envelope: %v %v", env, err)
	}
	// Sealing twice gives different ciphertexts (random nonce).
	_, sf2 := sealedFile(t, k, "dir/doc.txt", data, 5)
	if bytes.Equal(sf.Sealed, sf2.Sealed) || !bytes.Equal(sf.Envelope, sf2.Envelope) {
		t.Fatal("unexpected sealing")
	}
}

func TestParseEnvelopeRejectsNonCanonicalVersion(t *testing.T) {
	k := testKey(t, "f", 1, 1)
	_, sf := sealedFile(t, k, "a.txt", []byte("content"), 1)
	env := &pb.Envelope{}
	if err := proto.Unmarshal(sf.Envelope, env); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name    string
		version *pb.Vector
	}{
		{"duplicate", &pb.Vector{Counters: []*pb.Counter{{Id: 7, Value: 1}, {Id: 7, Value: 1}}}},
		{"unsorted", &pb.Vector{Counters: []*pb.Counter{{Id: 8, Value: 1}, {Id: 7, Value: 1}}}},
		{"zero", &pb.Vector{Counters: []*pb.Counter{{Id: 7, Value: 0}}}},
		{"nil counter", &pb.Vector{Counters: []*pb.Counter{nil}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := proto.Clone(env).(*pb.Envelope)
			e.Version = tc.version
			envelope, err := marshal(e)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := ParseEnvelope("f", &pb.SealedFile{Envelope: envelope, Sealed: sf.Sealed}); err == nil {
				t.Fatal("non-canonical envelope version accepted")
			}
		})
	}
}

// TestUnsealRefusesTampering covers what a node could try on an entry.
func TestUnsealRefusesTampering(t *testing.T) {
	k := testKey(t, "f", 1, 1)
	ring := NewKeyring("f", []*Key{k})
	_, a := sealedFile(t, k, "a.txt", []byte("content of a"), 3)
	_, b := sealedFile(t, k, "b.txt", []byte("content of b"), 4)
	envOf := func(sf *pb.SealedFile) *pb.Envelope {
		e := &pb.Envelope{}
		proto.Unmarshal(sf.Envelope, e)
		return e
	}
	withEnv := func(sf *pb.SealedFile, mod func(*pb.Envelope)) *pb.SealedFile {
		e := envOf(sf)
		mod(e)
		eb, _ := marshal(e)
		return &pb.SealedFile{Envelope: eb, Sealed: sf.Sealed}
	}
	cases := map[string]*pb.SealedFile{
		"sealed byte flipped": {Envelope: a.Envelope, Sealed: func() []byte { s := bytes.Clone(a.Sealed); s[len(s)/2] ^= 1; return s }()},
		"envelopes swapped":   {Envelope: b.Envelope, Sealed: a.Sealed},
		"newer version":       withEnv(a, func(e *pb.Envelope) { e.Version.Counters[0].Value = 9 }),
		"forged deletion":     withEnv(a, func(e *pb.Envelope) { e.Deleted, e.Blocks = true, nil }),
		"block replaced":      withEnv(a, func(e *pb.Envelope) { e.Blocks[0].Id = b.Envelope[:0] }),
		"block substituted":   withEnv(a, func(e *pb.Envelope) { e.Blocks[0] = envOf(b).Blocks[0] }),
		"other folder":        withEnv(a, func(e *pb.Envelope) { e.Folder = "g" }),
		"file ID changed":     withEnv(a, func(e *pb.Envelope) { e.FileId = envOf(b).FileId }),
		"truncated":           {Envelope: a.Envelope, Sealed: a.Sealed[:20]},
		"garbage envelope":    {Envelope: []byte{0xff, 0xff}, Sealed: a.Sealed},
	}
	for name, sf := range cases {
		if _, err := ring.Unseal(sf); !errors.Is(err, ErrTampered) {
			t.Errorf("%s: got %v, want tampering", name, err)
		}
	}
	// A key this device lacks is not a tampering.
	other := NewKeyring("f", []*Key{testKey(t, "f", 1, 2)})
	if _, err := other.Unseal(a); !errors.Is(err, ErrUnknownKey) {
		t.Errorf("unknown key: %v", err)
	}
	// A trusted device holding the key could move an entry; the file ID
	// check still catches it.
	fi := &pb.FileInfo{Name: "b.txt", Version: &pb.Vector{Counters: []*pb.Counter{{Id: 1, Value: 1}}}}
	e := &pb.Envelope{Folder: "f", FileId: k.FileID("a.txt"), Generation: 1, KeyId: k.ID, Version: fi.Version}
	eb, _ := marshal(e)
	pt, _ := marshal(fi)
	moved := &pb.SealedFile{Envelope: eb, Sealed: k.meta.Seal(nil, nil, pt, eb)}
	if _, err := ring.Unseal(moved); !errors.Is(err, ErrTampered) {
		t.Errorf("moved entry: %v", err)
	}
}

func TestKeyringCurrent(t *testing.T) {
	k1, k2a, k2b := testKey(t, "f", 1, 9), testKey(t, "f", 2, 5), testKey(t, "f", 2, 3)
	r := NewKeyring("f", []*Key{k1, k2a, k2b, testKey(t, "g", 7, 1)})
	if r.Current() != k2b {
		t.Fatal("current key: highest generation, then smallest key")
	}
	if r.Find(2, k2a.ID) != k2a || r.Find(1, k2a.ID) != nil || r.ByID(k1.ID) != k1 {
		t.Fatal("lookup")
	}
	if (*Keyring)(nil).Current() != nil || NewKeyring("f", nil).Current() != nil {
		t.Fatal("empty ring")
	}
}

func FuzzUnseal(f *testing.F) {
	k := testKey(f, "f", 1, 1)
	ring := NewKeyring("f", []*Key{k})
	fi, sf := sealedFile(f, k, "a.txt", []byte("hello"), 1)
	fi.Sequence = 0
	f.Add(sf.Envelope, sf.Sealed)
	f.Add([]byte{}, []byte{})
	f.Fuzz(func(t *testing.T, env, sealed []byte) {
		in := &pb.SealedFile{Envelope: env, Sealed: sealed}
		o, err := ring.Unseal(in)
		// Only an entry sealed with the key opens: here, the one seed
		// (sealed again in each fuzzing process, with another nonce, but
		// always with the same envelope and content).
		if err == nil && (!bytes.Equal(env, sf.Envelope) || !proto.Equal(o.File, fi)) {
			t.Fatalf("forged entry accepted: %v", o.File)
		}
		ParseEnvelope("f", in)
	})
}
