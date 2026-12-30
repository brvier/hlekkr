package model

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/engine"
	"hlekkr/core/identity"
	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

// wire is a connection to a peer that the test plays: it keeps what is sent
// to it and why it was closed.
type wire struct {
	peer   identity.DeviceID
	sent   []*pb.Message
	closed string
}

func (w *wire) DeviceID() identity.DeviceID { return w.peer }
func (w *wire) RemoteAddr() string          { return "mem" }
func (w *wire) Close(reason string)         { w.closed = reason }
func (w *wire) Send(m *pb.Message) error    { w.sent = append(w.sent, m); return nil }
func (w *wire) RequestBlock(context.Context, *pb.BlockRequest) (*pb.BlockResponse, error) {
	return nil, context.Canceled
}

// asked lists from where the peer's index of the folder was asked again.
func (w *wire) asked() (from []uint64) {
	for _, m := range w.sent {
		for _, cf := range m.GetClusterConfig().GetFolders() {
			if cf.Resend {
				from = append(from, cf.PeerMaxSequence)
			}
		}
	}
	return from
}

// receiver is a device with folder "f", connected to a peer the test plays.
type receiver struct {
	*side
	wire *wire
	path string // of the index
}

func newReceiver(t *testing.T) *receiver {
	t.Helper()
	r := &receiver{side: newSide(t, "receiver"), wire: &wire{peer: identity.ComputeID([]byte("peer"), nil)}}
	r.m.SetDevice(Device{ID: r.wire.peer})
	r.path = filepath.Join(t.TempDir(), "f.db")
	r.start(t)
	r.m.OnConnected(r.wire)
	return r
}

// start opens the folder, for the first time or again.
func (r *receiver) start(t *testing.T) {
	t.Helper()
	db, err := index.Open(r.path, index.Options{Synchronous: "OFF"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	cfg := engine.Config{ID: "f"}.WithDefaults()
	r.eng = engine.New(cfg, r.fs, db, r.id, nil, r.m.EngineEvent)
	if err := r.eng.Init(); err != nil {
		t.Fatal(err)
	}
	r.m.AddFolder(FolderSpec{Engine: cfg, Devices: []identity.DeviceID{r.wire.peer}}, r.eng)
}

// update hands in the entries first to last of the peer's index, sent after
// the entry prev (old: by a peer that does not say so).
func (r *receiver) update(t *testing.T, old bool, prev, first, last uint64) {
	t.Helper()
	iu := &pb.IndexUpdate{Folder: "f", IndexId: []byte("peer's index")}
	if !old {
		iu.PrevSequence = proto.Uint64(prev)
	}
	for seq := first; seq <= last; seq++ {
		iu.Files = append(iu.Files, &pb.FileInfo{Name: "file" + string(rune('0'+seq)), Sequence: seq,
			Version: &pb.Vector{Counters: []*pb.Counter{{Id: 1, Value: seq}}}})
	}
	if err := r.m.OnMessage(r.wire, &pb.Message{Body: &pb.Message_IndexUpdate{IndexUpdate: iu}}); err != nil {
		t.Fatalf("the update after %d ends the session: %v", prev, err)
	}
}

func (r *receiver) recorded(t *testing.T) uint64 {
	t.Helper()
	_, seq, err := r.eng.DB().RemoteState(r.wire.peer)
	if err != nil {
		t.Fatal(err)
	}
	return seq
}

// TestUpdatesAfterOneNotRecorded: an update of a peer's index cannot be
// recorded (full disk). Those that follow are left aside, as they would hide
// the gap; the session goes on, and the rest of the index is asked for once
// the disk has room, also from a peer that does not say what its updates
// follow.
func TestUpdatesAfterOneNotRecorded(t *testing.T) {
	for name, old := range map[string]bool{"present": false, "0.14.4": true} {
		t.Run(name, func(t *testing.T) {
			r := newReceiver(t)
			cf := &pb.ClusterFolder{Id: "f", IndexId: []byte("peer's index")}
			if !old {
				cf.MaxSequence = proto.Uint64(6)
			}
			if err := r.m.OnMessage(r.wire, &pb.Message{Body: &pb.Message_ClusterConfig{
				ClusterConfig: &pb.ClusterConfig{Folders: []*pb.ClusterFolder{cf}}}}); err != nil {
				t.Fatal(err)
			}
			r.update(t, old, 0, 1, 2)

			db, err := sql.Open("sqlite3", "file:"+r.path)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			run := func(q string) {
				t.Helper()
				if _, err := db.Exec(q); err != nil {
					t.Fatal(err)
				}
			}
			run(`CREATE TRIGGER full_disk BEFORE INSERT ON remote BEGIN SELECT RAISE(FAIL, 'disk is full'); END`)
			r.update(t, old, 2, 3, 3)
			if err := r.m.ReceiveError("f"); err == nil || !strings.Contains(err.Error(), "disk is full") {
				t.Fatalf("the failure is not reported: %v", err)
			}
			run(`DROP TRIGGER full_disk`)
			r.update(t, old, 3, 4, 4)
			if seq := r.recorded(t); seq != 2 {
				t.Fatalf("recorded up to %d past the entry that is missing", seq)
			}
			if r.wire.closed != "" || len(r.wire.asked()) != 0 {
				t.Fatalf("closed %q, asked again from %v, before the host said so", r.wire.closed, r.wire.asked())
			}

			r.m.ReceiveAgain("f")
			// Sent before the peer read what was asked.
			r.update(t, old, 4, 5, 5)
			if seq := r.recorded(t); seq != 2 {
				t.Fatalf("recorded up to %d past the entry that is missing", seq)
			}
			if r.wire.closed != "" {
				t.Fatalf("the session is closed: %s", r.wire.closed)
			}
			if from := r.wire.asked(); len(from) != 1 || from[0] != 2 {
				t.Fatalf("asked again from %v, want once from 2", from)
			}
			r.update(t, old, 2, 3, 6)
			if seq := r.recorded(t); seq != 6 {
				t.Fatalf("recorded up to %d, want 6", seq)
			}
			if err := r.m.ReceiveError("f"); err != nil {
				t.Fatalf("still reported: %v", err)
			}
		})
	}
}

// TestUpdateOfAFolderStartedAgain: a folder paused or changed while an update
// of its index arrives has its database closed under it. That says nothing
// about the folder as it runs from then on.
func TestUpdateOfAFolderStartedAgain(t *testing.T) {
	r := newReceiver(t)
	r.m.mu.Lock()
	p, before := r.m.peers[r.wire.peer], r.m.folders["f"]
	r.m.mu.Unlock()
	r.m.RemoveFolder("f")
	before.eng.DB().Close()
	_, err := before.eng.ApplyRemote(r.wire.peer, index.NewBatch([]byte("peer's index"), nil, nil))
	if err == nil {
		t.Fatal("an update recorded in a closed database")
	}
	r.start(t)
	r.m.notRecorded(p, before, span{}, err)
	if err := r.m.ReceiveError("f"); err != nil {
		t.Fatalf("the folder is shown as failing: %v", err)
	}
	r.update(t, false, 0, 1, 2)
	if seq := r.recorded(t); seq != 2 {
		t.Fatalf("recorded up to %d, want 2", seq)
	}
}
