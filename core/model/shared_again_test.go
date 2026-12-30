package model

import (
	"path/filepath"
	"slices"
	"testing"

	"hlekkr/core/engine"
	"hlekkr/core/fsys"
	"hlekkr/core/identity"
	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

// TestShareWithADeviceThatIsAway: a device that is away has yet to answer for a
// folder shared with it since it left, for the first time or again: nothing says
// that it does not want it. What it said of a folder that is still shared with it
// holds, also when the folder starts again here.
func TestShareWithADeviceThatIsAway(t *testing.T) {
	l := newLab(t)
	a, b := l.add("a", Trusted), l.add("b", Trusted)
	a.start()
	b.start()
	b.connect(a)
	l.settle()
	b.disconnect(a)
	alone := func(when string, want bool) {
		t.Helper()
		if got := b.m.OneSided("f"); slices.Equal(got, []identity.DeviceID{a.id}) != want {
			t.Errorf("%s: shared without return with %v", when, got)
		}
	}
	b.shareWith(a)
	alone("shared for the first time", false)
	for range 2 {
		b.connect(a)
		l.settle()
		alone("once it has answered", true)
		b.disconnect(a)
		alone("once it has left", true)
		b.shareWith(a)
		alone("once the folder has started again", true)
		b.shareWith()
		alone("not shared with it any more", false)
		b.shareWith(a)
		alone("shared with it again", false)
	}
}

// TestOtherFoldersOfADeviceThatIsAway: a folder taken from a device that is away
// changes nothing to what it said of the others.
func TestOtherFoldersOfADeviceThatIsAway(t *testing.T) {
	r := newReceiver(t)
	db, err := index.Open(filepath.Join(t.TempDir(), "g.db"), index.Options{Synchronous: "OFF"})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cfg := engine.Config{ID: "g"}.WithDefaults()
	g := engine.New(cfg, fsys.NewMemFS("g", r.m.now), db, r.id, r.m.now, r.m.EngineEvent)
	if err := g.Init(); err != nil {
		t.Fatal(err)
	}
	r.m.AddFolder(FolderSpec{Engine: cfg, Devices: []identity.DeviceID{r.wire.peer}}, g)
	if err := r.m.OnMessage(r.wire, &pb.Message{Body: &pb.Message_ClusterConfig{ClusterConfig: &pb.ClusterConfig{Shared: &pb.FolderList{}}}}); err != nil {
		t.Fatal(err)
	}
	r.m.OnDisconnected(r.wire, nil)
	alone := func(folder string) bool { return slices.Contains(r.m.OneSided(folder), r.wire.peer) }
	if !alone("f") || !alone("g") {
		t.Fatalf("setup: f shared without return %v, g %v", alone("f"), alone("g"))
	}
	r.m.RemoveFolder("g")
	r.m.AddFolder(FolderSpec{Engine: cfg}, g)
	if !alone("f") || alone("g") {
		t.Errorf("g taken from it: f shared without return %v, g %v", alone("f"), alone("g"))
	}
}
