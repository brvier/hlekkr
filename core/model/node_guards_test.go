package model

import (
	"bytes"
	"context"
	"slices"
	"testing"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/engine"
	"hlekkr/core/identity"
	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
	"hlekkr/core/vault"
)

// What a trusted device checks before it relies on an untrusted node: that it
// knows all the node holds before having a key forgotten, and that what the
// node gives is what it should be (docs/CRYPTO.md §6.4 and §6.6).

// nodeSession is a session between a trusted device and an untrusted node
// that the test plays.
type nodeSession struct {
	*nodeSide
	w     *wiretap
	index string
	seq   uint64 // the last entry number the node sent
}

// openSession has the node say where its index ends; a nil last is a node of
// version 0.14.4, which does not.
func (n *nodeSide) openSession(indexID string, last *uint64) *nodeSession {
	n.t.Helper()
	s := &nodeSession{nodeSide: n, w: &wiretap{to: n.node}, index: indexID}
	if !n.m.OnConnected(s.w) {
		n.t.Fatal("session refused")
	}
	s.says(indexID, last)
	return s
}

func (s *nodeSession) says(indexID string, last *uint64) {
	s.t.Helper()
	s.receive(s.w, clusterConfig(&pb.ClusterFolder{Id: "f", IndexId: []byte(indexID), MaxSequence: last}))
}

// presents has the node send entries sealed with k, in the order given.
func (s *nodeSession) presents(k *vault.Key, files ...*pb.FileInfo) {
	s.t.Helper()
	follows := s.seq
	var sealed []*pb.SealedFile
	for _, fi := range files {
		s.seq++
		sealed = append(sealed, sealedAs(s.t, k, fi, s.seq))
	}
	s.sends(&follows, sealed...)
}

// sends has the node send one update, that says which entry it follows.
func (s *nodeSession) sends(follows *uint64, files ...*pb.SealedFile) {
	s.t.Helper()
	s.receive(s.w, &pb.Message{Body: &pb.Message_SealedIndexUpdate{SealedIndexUpdate: &pb.SealedIndexUpdate{
		Folder: "f", IndexId: []byte(s.index), PrevSequence: follows, Files: files}}})
}

// sealedAs seals an entry as the device that made it would for the node.
func sealedAs(t *testing.T, k *vault.Key, fi *pb.FileInfo, seq uint64) *pb.SealedFile {
	t.Helper()
	fi = proto.CloneOf(fi)
	fi.Sequence = seq
	for _, b := range fi.Blocks {
		// Only the device that has the content can tell the real identifier
		// of its encrypted block; here nobody asks for it.
		b.EncryptedHash = hashOf(string(k.ID) + string(b.Hash))
	}
	sf, err := k.Seal(fi)
	if err != nil {
		t.Fatal(err)
	}
	return sf
}

// mine is the entry of this device for a file.
func (n *nodeSide) mine(name string) *pb.FileInfo {
	n.t.Helper()
	fi, err := n.eng.DB().Local(name)
	if err != nil || fi == nil {
		n.t.Fatalf("local entry of %s: %v, %v", name, fi, err)
	}
	return fi
}

func (s *nodeSession) purgesAsked() (out []*pb.VaultPurge) {
	s.m.CheckPurges("f")
	for _, m := range s.w.sent {
		if p := m.GetVaultPurge(); p != nil {
			out = append(out, p)
		}
	}
	return out
}

// A device has the entries under an old key forgotten only once it read all
// that the node holds and found each of them again under the current key.
// Asked too early, the only copy of a file goes with them.
func TestPurgeIsNotAskedTooEarly(t *testing.T) {
	old, cur := mustKey(t, 1, 1), mustKey(t, 2, 5)
	end := func(n uint64) *uint64 { return &n }
	for name, tc := range map[string]struct {
		play  func(n *nodeSide) *nodeSession
		asked bool
	}{
		"everything was read and is there under both keys": {asked: true, play: func(n *nodeSide) *nodeSession {
			s := n.openSession("index-1", end(4))
			s.presents(old, n.mine("doc"), n.mine("notes"))
			s.presents(cur, n.mine("doc"), n.mine("notes"))
			return s
		}},
		"entries of the node are still on their way": {play: func(n *nodeSide) *nodeSession {
			s := n.openSession("index-1", end(5))
			s.presents(old, n.mine("doc"), n.mine("notes"))
			s.presents(cur, n.mine("doc"), n.mine("notes"))
			return s
		}},
		"an update never arrived": {play: func(n *nodeSide) *nodeSession {
			s := n.openSession("index-1", end(5))
			s.presents(old, n.mine("doc"), n.mine("notes"))
			s.seq++ // what this device does not know it missed
			s.presents(cur, n.mine("doc"), n.mine("notes"))
			return s
		}},
		"an update that does not say what it follows": {play: func(n *nodeSide) *nodeSession {
			s := n.openSession("index-1", end(4))
			s.presents(old, n.mine("doc"), n.mine("notes"))
			s.sends(nil, sealedAs(t, cur, n.mine("doc"), 3), sealedAs(t, cur, n.mine("notes"), 4))
			return s
		}},
		"the node started another index": {play: func(n *nodeSide) *nodeSession {
			s := n.openSession("index-1", end(4))
			s.presents(old, n.mine("doc"), n.mine("notes"))
			s.presents(cur, n.mine("doc"), n.mine("notes"))
			s.says("index-2", end(2))
			return s
		}},
		"a node that does not say where its index ends": {play: func(n *nodeSide) *nodeSession {
			s := n.openSession("index-1", nil)
			s.presents(old, n.mine("doc"), n.mine("notes"))
			s.presents(cur, n.mine("doc"), n.mine("notes"))
			return s
		}},
		"a file under the old key only": {play: func(n *nodeSide) *nodeSession {
			s := n.openSession("index-1", end(3))
			s.presents(old, n.mine("doc"), n.mine("notes"))
			s.presents(cur, n.mine("doc"))
			return s
		}},
		"a more recent version under the old key": {play: func(n *nodeSide) *nodeSession {
			s := n.openSession("index-1", end(4))
			later := proto.CloneOf(n.mine("doc"))
			later.Version = index.Update(later.Version, 77, n.now.Unix()+5)
			later.Blocks[0].Hash = hashOf("written by a device that lacks the new key")
			s.presents(old, later, n.mine("notes"))
			s.presents(cur, n.mine("doc"), n.mine("notes"))
			return s
		}},
		"an entry that says to be under the old key and does not open": {play: func(n *nodeSide) *nodeSession {
			s := n.openSession("index-1", end(4))
			s.presents(old, n.mine("doc"))
			broken := sealedAs(t, old, n.mine("notes"), 2)
			broken.Sealed[len(broken.Sealed)/2] ^= 1
			s.sends(end(1), broken)
			s.seq = 2
			s.presents(cur, n.mine("doc"), n.mine("notes"))
			return s
		}},
		// A device whose configuration came back from a backup: the key it
		// now takes for the current one is the one to forget.
		"the other key is the more recent one": {play: func(n *nodeSide) *nodeSession {
			s := n.openSession("index-1", end(4))
			s.presents(old, n.mine("doc"), n.mine("notes"))
			s.presents(cur, n.mine("doc"), n.mine("notes"))
			n.ring = vault.NewKeyring("f", []*vault.Key{old})
			return s
		}},
	} {
		t.Run(name, func(t *testing.T) {
			n := newNodeSide(t, old, cur)
			n.write(map[string]string{"doc": "content of the document", "notes": "content of the notes"})
			s := tc.play(n)
			got := s.purgesAsked()
			if !tc.asked {
				if len(got) != 0 {
					t.Fatalf("purge asked: %v", got)
				}
				return
			}
			// The node refuses a request that does not say exactly what was
			// read, and which keys are meant (vault.Store.Purge).
			if len(got) != 1 {
				t.Fatalf("setup: %d purges asked, want one", len(got))
			}
			p := got[0]
			if !bytes.Equal(p.KeepKeyId, cur.ID) || p.Generation != 2 || len(p.ForgetKeyIds) != 1 || !bytes.Equal(p.ForgetKeyIds[0], old.ID) ||
				string(p.IndexId) != "index-1" || p.MaxSequence != 4 {
				t.Fatalf("purge asked: %v", p)
			}
		})
	}
}

// Whoever holds a folder key can seal any name: an entry the node presents is
// checked like the entry of any device, and the others of the update count.
func TestSealedEntryWithForbiddenNameIsIgnored(t *testing.T) {
	k := mustKey(t, 1, 1)
	n := newNodeSide(t, k)
	forbidden := []string{"../outside", "/etc/passwd", ".hlekkr/trash/note", "a/../../b"}
	s := n.openSession("index-1", nil)
	for i, name := range append(forbidden, "good") {
		s.presents(k, &pb.FileInfo{Name: name, Type: pb.FileType_DIRECTORY, Permissions: 0o755, Version: vec(42, uint64(i+1)), ModifiedBy: 42})
	}
	n.pull()
	for _, name := range forbidden {
		if fi, err := n.eng.DB().Remote(n.node, name); err != nil || fi != nil {
			t.Errorf("%s was kept: %v, %v", name, fi, err)
		}
	}
	if got := n.count(string(engine.EventRemoteRejected)); got != len(forbidden) {
		t.Errorf("%d refused entries reported, want %d", got, len(forbidden))
	}
	if _, err := n.fs.Lstat("good"); err != nil {
		t.Fatalf("setup: the valid entry was not applied: %v", err)
	}
}

// An encrypted block that a trusted device serves altered (its disk, or its
// memory) is asked of the next one: a node that stopped there would hold an
// entry nobody can restore, or none.
func TestAlteredBlockIsAskedOfTheNextDevice(t *testing.T) {
	k := mustKey(t, 1, 1)
	g := newGroup(t)
	data := []byte("content of a block")
	sealed, id, err := k.EncryptBlock(hashOf(string(data)), data)
	if err != nil {
		t.Fatal(err)
	}
	altered := bytes.Clone(sealed)
	altered[0] ^= 1
	var asked []string
	device := func(name string, serves []byte) identity.DeviceID {
		w := &wiretap{to: identity.ComputeID([]byte(name), nil), serve: func(req *pb.BlockRequest) *pb.BlockResponse {
			asked = append(asked, name)
			if !req.Encrypted || !bytes.Equal(req.Hash, id) {
				return &pb.BlockResponse{Error: pb.BlockError_BLOCK_NOT_FOUND}
			}
			return &pb.BlockResponse{Data: bytes.Clone(serves)}
		}}
		g.node.m.SetDevice(Device{ID: w.to, Name: name, Trust: Trusted})
		g.members = append(g.members, w.to)
		g.node.m.AddVault(FolderSpec{Engine: engine.Config{ID: "f"}, Devices: slices.Clone(g.members)}, g.node.vf)
		if !g.node.m.OnConnected(w) {
			t.Fatal("session refused")
		}
		g.node.receive(w, clusterConfig(&pb.ClusterFolder{Id: "f", IndexId: w.to[:8]}))
		return w.to
	}
	order := []identity.DeviceID{device("altered", altered), device("cut short", sealed[:len(sealed)-1]), device("good", sealed)}
	got, err := g.node.m.FetchSealed(context.Background(), order, "f", id, uint32(len(sealed)))
	if err != nil || !bytes.Equal(got, sealed) {
		t.Fatalf("block fetched: %q, %v (asked of %v)", got, err, asked)
	}
	if len(asked) != 3 {
		t.Fatalf("setup: asked of %v", asked)
	}
}

func (s *station) receive(from *wiretap, m *pb.Message) {
	s.g.t.Helper()
	if err := s.m.OnMessage(from, m); err != nil {
		s.g.t.Fatal(err)
	}
}
