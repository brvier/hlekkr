package model

import (
	"testing"

	"hlekkr/core/protocol/pb"
)

// TestShare: what a device says of a folder is kept until it says otherwise,
// in the session and after. A device of version 0.14.4 or before, which does
// not say that its network holds a folder, is taken for one that stopped it.
func TestShare(t *testing.T) {
	r := newReceiver(t)
	expect := func(when string, want Share) {
		t.Helper()
		if got, err := r.m.Share("f", r.wire.peer); err != nil || got != want {
			t.Errorf("%s: %+v, %v; want %+v", when, got, err, want)
		}
	}
	says := func(cc *pb.ClusterConfig) {
		t.Helper()
		if err := r.m.OnMessage(r.wire, &pb.Message{Body: &pb.Message_ClusterConfig{ClusterConfig: cc}}); err != nil {
			t.Fatal(err)
		}
	}
	as := func(is pb.FolderType) []*pb.ClusterFolder {
		return []*pb.ClusterFolder{{Id: "f", Type: is, IndexId: []byte("peer's index")}}
	}
	shared := &pb.FolderList{Ids: []string{"f"}}

	expect("before it says anything", Share{})
	says(&pb.ClusterConfig{Folders: as(pb.FolderType_SEND_RECEIVE), Shared: shared})
	expect("shared", Share{})
	says(&pb.ClusterConfig{Folders: as(pb.FolderType_SEND_ONLY), Shared: shared})
	expect("send-only", Share{SendOnly: true})
	says(&pb.ClusterConfig{Shared: shared})
	expect("held by its network", Share{SendOnly: true})
	says(&pb.ClusterConfig{Shared: &pb.FolderList{Ids: []string{"other"}}})
	expect("stopped", Share{Stopped: true})
	r.m.OnDisconnected(r.wire, nil)
	expect("away", Share{Stopped: true})
	r.start(t)
	expect("after the folder started again", Share{Stopped: true})
	r.m.OnConnected(r.wire)
	says(&pb.ClusterConfig{Folders: as(pb.FolderType_SEND_RECEIVE)})
	expect("shared again", Share{})
	says(&pb.ClusterConfig{})
	expect("no longer listed by version 0.14.4", Share{Stopped: true})
	r.m.RemoveFolder("f")
	says(&pb.ClusterConfig{Folders: as(pb.FolderType_SEND_ONLY), Shared: shared})
	r.start(t)
	expect("said while the folder was not here", Share{SendOnly: true})
}

// TestHeldFolderIsStillSaidToBeShared: a folder that the network of this
// device holds is left out of what it exchanges, and said to be shared.
func TestHeldFolderIsStillSaidToBeShared(t *testing.T) {
	r := newReceiver(t)
	last := func() *pb.ClusterConfig { return r.wire.sent[len(r.wire.sent)-1].GetClusterConfig() }
	expect := func(when string, exchanged int) {
		t.Helper()
		cc := last()
		if len(cc.GetFolders()) != exchanged || cc.GetShared() == nil || len(cc.Shared.Ids) != 1 || cc.Shared.Ids[0] != "f" {
			t.Errorf("%s: %d folders exchanged, shared %v", when, len(cc.GetFolders()), cc.GetShared())
		}
	}
	expect("on a network that allows it", 1)
	r.m.SetHeld("f", true)
	expect("on mobile data", 0)
	r.m.SetHeld("f", false)
	expect("back on Wi-Fi", 1)
	r.m.RemoveFolder("f")
	if cc := last(); cc.GetShared() == nil || len(cc.Shared.Ids) != 0 {
		t.Errorf("once stopped here: %v", cc.GetShared())
	}
}
