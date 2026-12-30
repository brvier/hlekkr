package model

import (
	"fmt"
	"maps"
	"path/filepath"
	"runtime"
	"testing"

	"hlekkr/core/engine"
	"hlekkr/core/identity"
	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

// What waits for a device that is away, or that exchanges no file of this size
// for now, is counted without reading the entries: a state is read all the
// time, even while the first copy of 200,000 files is received.
func TestCountOfWhatWaitsForAnotherDevice(t *testing.T) {
	const files = 2000
	a := newSide(t, "a")
	hub, phone, tablet := identity.ComputeID([]byte("hub"), nil), identity.ComputeID([]byte("phone"), nil), identity.ComputeID([]byte("tablet"), nil)
	for _, d := range []identity.DeviceID{hub, phone, tablet} {
		a.m.SetDevice(Device{ID: d})
	}
	db, err := index.Open(filepath.Join(t.TempDir(), "f.db"), index.Options{Synchronous: "OFF"})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cfg := engine.Config{ID: "f"}.WithDefaults()
	a.eng = engine.New(cfg, a.fs, db, a.id, a.m.now, a.m.EngineEvent)
	a.m.AddFolder(FolderSpec{Engine: cfg, Devices: []identity.DeviceID{hub, phone, tablet}}, a.eng)

	version := func(author, count uint64) *pb.Vector {
		return &pb.Vector{Counters: []*pb.Counter{{Id: author, Value: count}}}
	}
	entry := func(i int, size int64, v *pb.Vector) *pb.FileInfo {
		return &pb.FileInfo{Name: fmt.Sprintf("photos/%06d.jpg", i), Size: size, ModifiedNs: 1, ModifiedBy: 1, Sequence: uint64(i + 1),
			Version: v, Blocks: []*pb.BlockInfo{{Hash: make([]byte, 32), Size: uint32(size)}}}
	}
	// The first three are here already: the phone has the same version of the
	// first one, a later one of the second, another one of the third.
	if err := db.Update(func(tx *index.Tx) error {
		for i := range 3 {
			if err := tx.PutLocal(entry(i, 1000, version(7, 1))); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, d := range []identity.DeviceID{hub, phone, tablet} {
		var list []*pb.FileInfo
		for i := range files {
			size, v := int64(1000), version(7, 2)
			switch {
			case i == 0 && d == phone:
				v = version(7, 1)
			case i == 2 && d == phone:
				v = version(8, 1)
			case i%10 == 0:
				size = 900_000 // more than the tablet exchanges
			}
			list = append(list, entry(i, size, v))
		}
		if _, err := a.eng.ApplyRemote(d, index.NewBatch([]byte("index"), nil, list)); err != nil {
			t.Fatal(err)
		}
	}
	closed := make(chan struct{})
	close(closed)
	for _, d := range []identity.DeviceID{hub, tablet} {
		cf := &pb.ClusterFolder{Id: "f", IndexId: []byte("index"), PeerIndexId: db.IndexID(), PeerMaxSequence: db.Sequence()}
		if d == tablet {
			cf.MaxFileSize = 500_000
		}
		c := &deafConn{id: d, closed: closed}
		a.m.OnConnected(c)
		if err := a.m.OnMessage(c, &pb.Message{Body: &pb.Message_ClusterConfig{ClusterConfig: &pb.ClusterConfig{Folders: []*pb.ClusterFolder{cf}}}}); err != nil {
			t.Fatal(err)
		}
	}

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	got, err := a.m.NeedSources("f")
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatal(err)
	}
	want := map[identity.DeviceID]int{phone: files - 1, tablet: files / 10}
	if !maps.Equal(got, want) {
		t.Errorf("waiting: %v, want %v", got, want)
	}
	if used := after.TotalAlloc - before.TotalAlloc; used > 1<<20 {
		t.Errorf("%d bytes allocated to count %d files", used, files)
	}
}
