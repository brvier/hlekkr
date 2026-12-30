package node

import (
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"testing"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/config"
	"hlekkr/core/engine"
	"hlekkr/core/fsys"
	"hlekkr/core/identity"
	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

// bareFolder is a folder of n that only has an index, shared with a computer
// and an untrusted node that are not there.
func bareFolder(t *testing.T, n *tnode) (r *runner, pc, node identity.DeviceID) {
	t.Helper()
	pc, node = identity.DeviceID{1}, identity.DeviceID{2}
	must(t, n.AddPeer(config.Peer{ID: pc.String(), Name: "pc"}))
	must(t, n.AddPeer(config.Peer{ID: node.String(), Name: "node", Trust: "untrusted"}))
	db, err := index.Open(filepath.Join(t.TempDir(), "bare.db"), index.Options{Synchronous: "OFF"})
	must(t, err)
	t.Cleanup(func() { db.Close() })
	fs, err := fsys.NewBasicFS(t.TempDir())
	must(t, err)
	eng := engine.New(engine.Config{ID: "bare"}.WithDefaults(), fs, db, n.ID(), nil, nil)
	return &runner{n: n.Node, cfg: config.Folder{ID: "bare", Devices: []string{pc.String(), node.String()}},
		eng: eng, db: db, ctx: context.Background(), spread: spreader{ask: make(chan struct{}, 1)}}, pc, node
}

// photo is the entry of a file at a version of its content.
func photo(name string, version uint64) *pb.FileInfo {
	return &pb.FileInfo{Name: name, Type: pb.FileType_FILE, Size: 10, Version: &pb.Vector{Counters: []*pb.Counter{{Id: 7, Value: version}}},
		Blocks: []*pb.BlockInfo{{Size: 10, Hash: fmt.Appendf(nil, "content %d", version)}}}
}

// record writes local entries, and those that a device announced.
func (r *runner) record(t *testing.T, local []*pb.FileInfo, dev identity.DeviceID, remote ...*pb.FileInfo) {
	t.Helper()
	indexID, _, err := r.db.RemoteState(dev)
	must(t, err)
	if indexID == nil {
		indexID = []byte("its index")
	}
	must(t, r.db.Update(func(tx *index.Tx) error {
		for _, fi := range local {
			if err := tx.PutLocal(proto.CloneOf(fi)); err != nil {
				return err
			}
		}
		if len(remote) == 0 {
			return nil
		}
		_, err := tx.PutRemote(dev, index.NewBatch(indexID, nil, remote))
		return err
	}))
}

// TestSpread: the files are counted by where they are, and for each device
// those that it lacks and will take, apart from those that no other has.
func TestSpread(t *testing.T) {
	n := newTestNode(t, "phone")
	r, pc, node := bareFolder(t, n)
	change := func(fi *pb.FileInfo, set func(*pb.FileInfo)) *pb.FileInfo { set(fi); return fi }
	r.record(t, []*pb.FileInfo{
		photo("everywhere", 1), photo("on the node", 1), photo("nowhere", 1), photo("older on the pc", 2), photo("deleted on the pc", 1),
		change(photo("changed in a receive-only folder", 1), func(fi *pb.FileInfo) { fi.Invalid, fi.Blocks[0].Hash = true, []byte("mine") }),
		change(photo("large", 1), func(fi *pb.FileInfo) { fi.Size = 1000 }),
		change(photo("deleted here", 2), func(fi *pb.FileInfo) { fi.Deleted, fi.Size, fi.Blocks = true, 0, nil }),
		change(photo("directory", 1), func(fi *pb.FileInfo) { fi.Type, fi.Size, fi.Blocks = pb.FileType_DIRECTORY, 0, nil }),
	}, pc, photo("everywhere", 1), photo("older on the pc", 1), photo("changed in a receive-only folder", 1), photo("deleted here", 1),
		change(photo("deleted on the pc", 2), func(fi *pb.FileInfo) { fi.Deleted, fi.Size, fi.Blocks = true, 0, nil }))
	r.record(t, nil, node, photo("everywhere", 1), photo("on the node", 1))

	s, err := r.spreadNow()
	must(t, err)
	if want := (BackupSummary{Files: 7, Bytes: 1060, OnTrusted: 1, OnNodesOnly: 1, Nowhere: 5, NowhereBytes: 1040}); s.BackupSummary != want {
		t.Errorf("counted %+v, want %+v", s.BackupSummary, want)
	}
	if want := map[identity.DeviceID]int{pc: 4, node: 4}; !maps.Equal(s.lacking, want) {
		t.Errorf("the pc lacks %d files, the node %d; want 4 and 4", s.lacking[pc], s.lacking[node])
	}
	if want := map[identity.DeviceID]int{pc: 3, node: 4}; !maps.Equal(s.alone, want) {
		t.Errorf("alone: %d would go to the pc, %d to the node; want 3 and 4", s.alone[pc], s.alone[node])
	}

	if again, err := r.spreadNow(); err != nil || again != s {
		t.Errorf("counted again although nothing changed (%v)", err)
	}
	r.record(t, nil, pc, photo("nowhere", 1))
	if after, err := r.spreadNow(); err != nil || after.Nowhere != 4 || after.alone[pc] != 2 {
		t.Errorf("once the pc has one more: %+v, %v", after, err)
	}
}

// TestSmallFolderIsCountedWhenRead: who reads the state once, as the command
// line does, is told where the files are now, not where they were when
// someone last asked.
func TestSmallFolderIsCountedWhenRead(t *testing.T) {
	n := newTestNode(t, "phone")
	r, pc, _ := bareFolder(t, n)
	if s := r.lastSpread(); s != nil {
		t.Fatalf("counted by the first reader: %+v", s)
	}
	for i := range 3 {
		before, err := r.spreadNow()
		must(t, err)
		before.cost = 0 // even on a busy machine
		r.record(t, []*pb.FileInfo{photo(fmt.Sprint("photo", i), 1)}, pc)
		if s := r.lastSpread(); s.Nowhere != i+1 || s.alone[pc] != i+1 {
			t.Fatalf("after %d files: %d said to be nowhere else, %d to send to the computer", i+1, s.Nowhere, s.alone[pc])
		}
	}
}
