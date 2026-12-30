package model

import (
	"slices"
	"testing"

	"hlekkr/core/engine"
	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
)

// reopen starts the folder of a device again with other settings, as the
// daemon does when they change.
func (s *station) reopen(typ engine.FolderType, ignores ...string) {
	s.g.t.Helper()
	s.m.RemoveFolder("f")
	cfg := engine.Config{ID: "f", MaxBlockParallelism: 1, Type: typ, Ignores: ignores}.WithDefaults()
	s.eng = engine.New(cfg, s.fs, s.db, s.id, s.g.clock, s.m.EngineEvent)
	if err := s.eng.Init(); err != nil {
		s.g.t.Fatal(err)
	}
	s.m.AddFolder(FolderSpec{Engine: cfg, Devices: []identity.DeviceID{s.g.node.id}}, s.eng)
}

// holds checks what the node waits for and how many files it has.
func (g *group) holds(when string, needed, entries int) {
	g.t.Helper()
	c, err := g.store().Counts()
	if err != nil {
		g.t.Fatal(err)
	}
	if c.Needed != needed || c.Entries != entries {
		g.t.Fatalf("%s: the node waits for %d files and has %d, want %d and %d", when, c.Needed, c.Entries, needed, entries)
	}
}

// A device that excludes files while the node receives them does not give
// their blocks any more. It says so: the node would wait for them for ever.
func TestExcludedFilesAreNotWaitedFor(t *testing.T) {
	g := newGroup(t)
	a, b := g.add("a", mustKey(t, 1, 1)), g.add("b", mustKey(t, 1, 1))
	a.write("kept", "kept")
	a.write("cache/one", "one")
	a.write("cache/both", "both")
	b.write("cache/both", "both")
	a.connect(-1)
	b.connect(-1)
	a.scan()
	b.scan()
	g.deliver()
	g.holds("announced", 4, 0) // with the directory

	a.reopen(engine.SendReceive, "cache")
	a.scan()
	g.deliver()
	g.holds("excluded", 3, 0) // b still offers the directory and its file
	g.settle()
	g.holds("received", 0, 3)

	// Gone while it was excluded, "cache/one" is not a deletion: nobody has
	// it any more, and nobody waits for it.
	if err := a.fs.Remove("cache/one"); err != nil {
		t.Fatal(err)
	}
	a.write("cache/two", "two")
	a.reopen(engine.SendReceive)
	g.settle()
	g.holds("shared again", 0, 4)
}

// The same goes for a file that was changed, or removed, once the folder only
// receives: the version that the node was offered is not there any more.
func TestLocalChangesAreNotWaitedFor(t *testing.T) {
	g := newGroup(t)
	a := g.add("a", mustKey(t, 1, 1))
	for _, name := range []string{"kept", "changed", "removed"} {
		a.write(name, name)
	}
	a.connect(-1)
	a.scan()
	g.deliver()
	g.holds("announced", 3, 0)

	a.reopen(engine.ReceiveOnly)
	a.write("changed", "for itself")
	a.write("new", "for itself")
	if err := a.fs.Remove("removed"); err != nil {
		t.Fatal(err)
	}
	a.scan()
	g.deliver()
	g.holds("changed", 1, 0)
	g.settle()
	g.holds("received", 0, 1)

	// It says nothing of the file that it never shared.
	key := a.ring.Current()
	for _, m := range a.conns[g.node].sent {
		for _, w := range m.GetSealedIndexUpdate().GetWithdrawn() {
			if slices.Equal(w.FileId, key.FileID("new")) {
				t.Fatal("the node was told of a file that never left the device")
			}
		}
	}

	// Once the folder sends again, what it changed goes as any other version;
	// a file removed meanwhile is not a deletion.
	a.reopen(engine.SendReceive)
	g.settle()
	g.holds("sent again", 0, 3)
}

// What a device withdraws counts among the numbers it has sent: an update
// that never came is noticed, and the withdrawal asked for again.
func TestLostWithdrawalIsAskedAgain(t *testing.T) {
	g := newGroup(t)
	a := g.add("a", mustKey(t, 1, 1))
	a.write("cache", "cache")
	link := a.connect(-1)
	a.scan()
	g.deliver()
	g.holds("announced", 1, 0)

	a.reopen(engine.SendReceive, "cache")
	link.room = 0
	a.scan() // the withdrawal is lost
	g.deliver()
	g.holds("lost", 1, 0)
	link.room = -1
	a.write("next", "next")
	a.scan()
	g.deliver()
	g.settle()
	g.holds("asked again", 0, 1)
}

func TestSealedSpan(t *testing.T) {
	file := func(n uint64) *pb.SealedFile { return &pb.SealedFile{Sequence: n} }
	gone := func(n uint64) *pb.WithdrawnFile { return &pb.WithdrawnFile{Sequence: n} }
	for _, c := range []struct {
		files       []*pb.SealedFile
		withdrawn   []*pb.WithdrawnFile
		first, last uint64
	}{
		{},
		{files: []*pb.SealedFile{file(3), file(5)}, first: 3, last: 5},
		{withdrawn: []*pb.WithdrawnFile{gone(4), gone(6)}, first: 4, last: 6},
		{files: []*pb.SealedFile{file(3), file(5)}, withdrawn: []*pb.WithdrawnFile{gone(4)}, first: 3, last: 5},
		{files: []*pb.SealedFile{file(3)}, withdrawn: []*pb.WithdrawnFile{gone(2), gone(9)}, first: 2, last: 9},
	} {
		if s := sealedSpan(&pb.SealedIndexUpdate{Files: c.files, Withdrawn: c.withdrawn}); s.first != c.first || s.last != c.last {
			t.Errorf("%v %v covers %d to %d, want %d to %d", c.files, c.withdrawn, s.first, s.last, c.first, c.last)
		}
	}
}
