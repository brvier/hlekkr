package model

import (
	"slices"
	"testing"
	"time"

	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
)

// back removes the peer, then adds it again with another trust.
func (r *receiver) back(t *testing.T, trust Trust) {
	t.Helper()
	r.m.OnDisconnected(r.wire, nil)
	r.m.RemoveDevice(r.wire.peer)
	r.m.RemoveFolder("f")
	r.m.SetDevice(Device{ID: r.wire.peer, Trust: trust})
	r.start(t)
}

// TestShareOfAnotherTrust: what a device says of a folder is read with the
// trust it has now. An untrusted node that has the folder in clear does not
// keep it, nor does a trusted device that only has a vault, until they say
// otherwise. A device that is removed starts from nothing when it comes back.
func TestShareOfAnotherTrust(t *testing.T) {
	r := newReceiver(t)
	expect := func(when string, want Share, keeps bool) {
		t.Helper()
		got, err := r.m.Share("f", r.wire.peer)
		if err != nil || got != want || got.Keeps() != keeps {
			t.Errorf("%s: %+v (keeps: %v), %v; want %+v (%v)", when, got, got.Keeps(), err, want, keeps)
		}
		if nodes := r.m.VaultPeers("f"); len(nodes) == 1 != (keeps && !r.m.isTrusted(r.wire.peer)) {
			t.Errorf("%s: nodes %+v", when, nodes)
		}
	}
	says := func(is ...pb.FolderType) {
		t.Helper()
		cc := &pb.ClusterConfig{Shared: &pb.FolderList{}}
		for _, is := range is {
			cc.Folders = append(cc.Folders, &pb.ClusterFolder{Id: "f", Type: is, IndexId: []byte("peer's index")})
			cc.Shared.Ids = []string{"f"}
		}
		if err := r.m.OnMessage(r.wire, &pb.Message{Body: &pb.Message_ClusterConfig{ClusterConfig: cc}}); err != nil {
			t.Fatal(err)
		}
	}

	says(pb.FolderType_SEND_RECEIVE)
	expect("a trusted device", Share{}, true)
	r.back(t, Untrusted)
	expect("a node that said nothing yet", Share{}, true)
	r.m.OnConnected(r.wire)
	says(pb.FolderType_SEND_RECEIVE)
	expect("a node with the folder in clear", Share{InClear: true}, false)
	r.m.OnDisconnected(r.wire, nil)
	r.start(t)
	expect("the same, away, after a restart", Share{InClear: true}, false)
	r.m.OnConnected(r.wire)
	says()
	expect("a node that has the folder no more", Share{Stopped: true}, false)
	says(pb.FolderType_VAULT)
	expect("a node with a vault", Share{}, true)
	r.m.OnDisconnected(r.wire, nil)
	r.start(t)
	expect("the same, away, after a restart", Share{}, true)

	r.back(t, Trusted)
	expect("a trusted device that said nothing yet", Share{}, true)
	r.m.OnConnected(r.wire)
	says(pb.FolderType_VAULT)
	expect("a trusted device with a vault", Share{VaultOnly: true}, false)
	says(pb.FolderType_SEND_ONLY)
	expect("a trusted device that shares its files", Share{SendOnly: true}, true)
}

// TestNodeCreatesItsVault: a node that is offered a folder answers at first
// that it does not have it, and creates its vault. It counts meanwhile, and no
// longer after a while. One that had the folder, and has it no more, does not
// count from the moment it says so, nor does a trusted device, whose user may
// never accept the folder.
func TestNodeCreatesItsVault(t *testing.T) {
	r := newReceiver(t)
	r.back(t, Untrusted)
	r.m.OnConnected(r.wire)
	says := func(folders ...*pb.ClusterFolder) {
		t.Helper()
		cc := &pb.ClusterConfig{Folders: folders, Shared: &pb.FolderList{}}
		if err := r.m.OnMessage(r.wire, &pb.Message{Body: &pb.Message_ClusterConfig{ClusterConfig: cc}}); err != nil {
			t.Fatal(err)
		}
	}
	expect := func(when string, keeps bool) {
		t.Helper()
		if s, err := r.m.Share("f", r.wire.peer); err != nil || s.Keeps() != keeps || s.Stopped == keeps {
			t.Errorf("%s: %+v, %v", when, s, err)
		}
	}
	vault := &pb.ClusterFolder{Id: "f", Type: pb.FolderType_VAULT, IndexId: []byte("peer's index")}
	says()
	expect("a node that has just been offered the folder", true)
	r.start(t)
	expect("the same, after a restart", true)
	r.now = r.now.Add(vaultWait - time.Second)
	says(&pb.ClusterFolder{Id: "g", Type: pb.FolderType_VAULT, IndexId: []byte("another")})
	expect("a little later", true)
	r.now = r.now.Add(time.Second)
	expect("a node that does not take the folder", false)
	r.start(t)
	r.m.OnConnected(r.wire)
	says()
	expect("a node that still does not, after a restart", false)
	says(vault)
	expect("a node with a vault", true)

	r.back(t, Untrusted)
	r.m.OnConnected(r.wire)
	says()
	expect("a node that is taken back", true)
	says(vault)
	says()
	expect("a node whose vault was removed at once", false)

	r.back(t, Trusted)
	r.m.OnConnected(r.wire)
	says()
	expect("a trusted device that has just been offered the folder", false)
}

// TestShareNotedTwiceAtOnce: a device says that it has the folder while its
// former answer is being recorded, as when the folder is added here at that
// moment. Its last answer is the one that stays.
func TestShareNotedTwiceAtOnce(t *testing.T) {
	r := newReceiver(t)
	p, f := r.m.peers[r.wire.peer], r.m.folders["f"]
	answer := func(folders map[string]*listing) {
		r.m.mu.Lock()
		p.listed = folders
		r.m.mu.Unlock()
	}
	for i := range 100 {
		answer(map[string]*listing{})
		started, done := make(chan struct{}), make(chan struct{})
		go func() {
			defer close(done)
			close(started)
			r.m.noteShare(p, f)
		}()
		<-started
		answer(map[string]*listing{"f": {ClusterFolder: &pb.ClusterFolder{Id: "f"}}})
		r.m.noteShare(p, f)
		<-done
		if s, err := r.m.Share("f", r.wire.peer); err != nil || !s.Keeps() {
			t.Fatalf("round %d: %+v, %v", i, s, err)
		}
	}
}

// adoptedAgain makes a group of a, b and c, which all have the files "doc" and
// "old". The two others then remove c and take it back with the other trust:
// c keeps the folder as it was, in clear or as a vault.
func adoptedAgain(t *testing.T, now Trust) (l *lab, a, b, c *member) {
	t.Helper()
	was := Trusted
	if now == Trusted {
		was = Untrusted
	}
	l = newLab(t)
	a, b, c = l.add("a", Trusted), l.add("b", Trusted), l.add("c", was)
	l.share()
	a.connect(b, c)
	a.write("doc", "one")
	a.write("old", "two")
	l.settle()
	if c.index() == 0 {
		t.Fatal("setup: c has nothing to announce")
	}
	a.disconnect(c)
	for _, d := range []*member{a, b} {
		d.m.RemoveDevice(c.id)
		d.m.SetDevice(Device{ID: c.id, Name: "c", Trust: now})
		d.shareWith(d.with...)
	}
	l.settle()
	return l, a, b, c
}

// index is the last number of what d announces.
func (d *member) index() uint64 {
	d.lab.t.Helper()
	d.m.mu.Lock()
	f := d.m.folders["f"]
	d.m.mu.Unlock()
	if f.vault != nil {
		return f.vault.Store().Sequence()
	}
	return f.eng.DB().Sequence()
}

// TestNothingIsWaitedForFromTheOtherForm: a device that has the folder in the
// form of another trust announces an index that is never received. It is not
// waited for: the deletions of the other devices are applied, and nothing is
// sent to it.
func TestNothingIsWaitedForFromTheOtherForm(t *testing.T) {
	for _, now := range []Trust{Untrusted, Trusted} {
		t.Run("now "+now.String(), func(t *testing.T) {
			l, a, b, c := adoptedAgain(t, now)
			a.connect(c)
			for a.deliverOne(c) || c.deliverOne(a) || a.deliverOne(b) || b.deliverOne(a) {
				for _, m := range a.conns[c].queue {
					if m.GetSealedIndexUpdate() != nil || m.GetIndexUpdate() != nil {
						t.Fatalf("a part of the index is sent to c: %T", m.Body)
					}
				}
			}
			if a.m.IndexPending("f") {
				t.Error("the index of c is waited for")
			}
			if got := a.m.SharingPeers("f"); !slices.Equal(got, []identity.DeviceID{b.id}) {
				t.Errorf("exchanged with %v", got)
			}
			if got := c.m.OtherForm("f"); !slices.Equal(got, []identity.DeviceID{a.id}) {
				t.Errorf("c is told by %v", got)
			}
			if got := slices.Concat(a.m.OtherForm("f"), b.m.OtherForm("f")); len(got) != 0 {
				t.Errorf("a and b are told by %v", got)
			}
			b.remove("old")
			b.scan()
			l.deliver()
			if _, err := a.eng.Pull(t.Context(), a.m); err != nil {
				t.Fatal(err)
			}
			a.check(map[string]string{"doc": "one"})
		})
	}
}

// TestVaultRemovedOnAnOlderNode: version 0.14.4 does not say what it shares.
// A node that no longer lists a folder keeps nothing of it, which is said: a
// vault waits for no network.
func TestVaultRemovedOnAnOlderNode(t *testing.T) {
	l := newLab(t)
	a, node := l.add("a", Trusted), l.add("node", Untrusted)
	node.old = true
	l.share()
	a.write("doc", "one")
	a.connect(node)
	l.settle()
	if got := a.m.OneSided("f"); len(got) != 0 || len(a.m.VaultPeers("f")) != 1 {
		t.Fatalf("setup: one-sided with %v, nodes %+v", got, a.m.VaultPeers("f"))
	}
	node.m.RemoveFolder("f")
	l.deliver()
	if got := a.m.OneSided("f"); !slices.Equal(got, []identity.DeviceID{node.id}) {
		t.Errorf("one-sided with %v", got)
	}
	if got := a.m.VaultPeers("f"); len(got) != 0 {
		t.Errorf("still kept by %+v", got)
	}
	l.now = l.now.Add(time.Hour)
	a.disconnect(node)
	if got := a.m.VaultPeers("f"); len(got) != 0 {
		t.Errorf("kept by %+v once away", got)
	}
}
