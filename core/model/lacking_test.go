package model

import (
	"testing"

	"hlekkr/core/engine"
	"hlekkr/core/identity"
	"hlekkr/core/index"
)

// reconfigure runs the folder of a device again, with other settings.
func (s *station) reconfigure(set func(*engine.Config)) {
	s.g.t.Helper()
	cfg := engine.Config{ID: "f", MaxBlockParallelism: 1}
	set(&cfg)
	cfg = cfg.WithDefaults()
	s.m.RemoveFolder("f")
	s.eng = engine.New(cfg, s.fs, s.db, s.id, s.g.clock, s.m.EngineEvent)
	if err := s.eng.Init(); err != nil {
		s.g.t.Fatal(err)
	}
	s.shareWith(cfg, s.g.node.id)
}

// shareWith shares the folder of a device with others, and no longer with those
// that are not named.
func (s *station) shareWith(cfg engine.Config, devices ...identity.DeviceID) {
	s.m.RemoveFolder("f")
	s.m.AddFolder(FolderSpec{Engine: cfg, Devices: devices}, s.eng)
}

// asLeftByAnEarlierVersion takes away what version 0.14.4 does not write down:
// what the node holds, and what it was not sent.
func (s *station) asLeftByAnEarlierVersion() {
	s.g.t.Helper()
	s.exec(`DELETE FROM unsent`)
	s.exec(`DELETE FROM node_entries`)
	s.exec(`UPDATE remote_state SET noted=-1`)
	s.exec(`DELETE FROM meta WHERE key LIKE 'x:node-%'`)
}

// withLockedFile makes a group where the node has all the files of a device,
// except one that could not be read when they were sealed.
func withLockedFile(t *testing.T) (g *group, a *station) {
	t.Helper()
	g = newGroup(t)
	a = g.add("a", mustKey(t, 1, 1))
	a.write("1-before", "1")
	a.write("2-locked", "2")
	a.write("3-after", "3")
	a.scan()
	a.fs.unreadable["2-locked"] = true
	a.connect(-1)
	g.settle()
	if n := g.kept()[1]; n != 2 || len(a.m.Unannounced("f")) != 1 {
		t.Fatalf("setup: the node holds %d files, %d said not to be sent", n, len(a.m.Unannounced("f")))
	}
	return g, a
}

// TestFileThatTheNodeLacksIsSentAgain: a file that could not be read when it was
// sealed is noted, and tried again. The node has what comes after that file, and
// does not ask for it: without the note, when the folder was taken back from the
// node for a while, or when version 0.14.4 sent the others, nothing would ever
// say that it is not saved.
func TestFileThatTheNodeLacksIsSentAgain(t *testing.T) {
	cfg := engine.Config{ID: "f"}.WithDefaults()
	for name, during := range map[string]func(g *group, a *station){
		"shared again": func(g *group, a *station) {
			a.shareWith(cfg)
			g.settle()
			if list := a.m.Unannounced("f"); len(list) != 0 {
				t.Errorf("said of a folder that is shared with nobody: %+v", list)
			}
			a.shareWith(cfg, g.node.id)
		},
		"shared again in another session": func(g *group, a *station) {
			a.shareWith(cfg)
			a.connect(-1)
			g.settle()
			a.shareWith(cfg, g.node.id)
			a.connect(-1)
		},
		"left out by an earlier version": func(_ *group, a *station) {
			a.disconnect()
			a.asLeftByAnEarlierVersion()
			a.connect(-1)
		},
	} {
		t.Run(name, func(t *testing.T) {
			g, a := withLockedFile(t)
			last := a.db.Sequence()
			during(g, a)
			g.settle()
			if list := a.m.Unannounced("f"); len(list) != 1 || list[0].Name != "2-locked" {
				t.Errorf("files said not to be sent: %+v", list)
			}
			delete(a.fs.unreadable, "2-locked")
			g.now = g.now.Add(unsentRetry)
			g.settle()
			if n := g.kept()[1]; n != 3 || len(a.m.Unannounced("f")) != 0 {
				t.Errorf("the node holds %d files, want 3; said not to be sent: %+v", n, a.m.Unannounced("f"))
			}
			if n := a.db.Sequence() - last; n > 2 { // looked for, then read
				t.Errorf("%d numbers given for one file", n)
			}
		})
	}
}

// TestEntriesThatWaitAreNotSentAtEachSession: a node that has the entries of a
// device, and not their blocks yet, lacks them all. The device does not give
// them new numbers for that: every other device would get them again, at each
// session of a first backup.
func TestEntriesThatWaitAreNotSentAtEachSession(t *testing.T) {
	g := newGroup(t)
	a := g.add("a", mustKey(t, 1, 1))
	a.write("held", "the node has this one")
	const files = 30
	for i := range files {
		a.write(content(i))
	}
	a.scan()
	last := a.db.Sequence()
	a.connect(-1)
	g.deliver()
	for i := range files {
		name, _ := content(i)
		a.fs.unreadable[name] = true
	}
	g.receive()
	clear(a.fs.unreadable)
	session := func() {
		a.connect(-1)
		g.deliver() // no pull: the node takes no block
		a.m.CheckPurges("f")
		g.deliver()
	}
	for range 4 {
		session()
	}
	if c, err := g.store().Counts(); err != nil || c.Needed != files || c.Entries != 1 {
		t.Fatalf("setup: %+v, %v", c, err)
	}
	if n := a.db.Sequence() - last; n != 0 {
		t.Errorf("%d entries sent again to a node that waits for their blocks", n)
	}

	// With an index that an earlier version sent, they may have been left out:
	// once settles it.
	a.disconnect()
	a.asLeftByAnEarlierVersion()
	for range 4 {
		session()
	}
	if n := a.db.Sequence() - last; n != files {
		t.Errorf("%d entries sent again, want each of the %d files once", n, files)
	}
}

// TestWhatIsNotForTheNodeIsNotSentAgain: what the rules in force hold back is
// not lacking, and what cannot be sent is noted, not given a number each time
// the index of the node is read.
func TestWhatIsNotForTheNodeIsNotSentAgain(t *testing.T) {
	g := newGroup(t)
	a := g.add("a", mustKey(t, 1, 1))
	a.write("held", "the node has this one")
	a.connect(-1)
	g.settle()
	a.disconnect()
	a.write("clip", "over the size limit of this device")
	a.write("disk.iso", "sent, then excluded")
	a.write("locked", "3")
	a.scan()
	a.fs.unreadable["clip"] = true
	a.connect(-1)
	g.deliver() // the node takes no block yet, and never heard of the clip
	a.disconnect()
	delete(a.fs.unreadable, "clip")
	a.reconfigure(func(c *engine.Config) { c.Ignores = []string{"*.iso"} })
	a.m.SetSizeLimit("f", 20)
	a.scan()
	a.connect(-1)
	g.deliver() // the node is told of the exclusion
	a.disconnect()
	a.asLeftByAnEarlierVersion()
	sequence := func(name string) uint64 {
		t.Helper()
		fi, err := a.db.Local(name)
		if err != nil || fi == nil {
			t.Fatalf("%s: %v", name, err)
		}
		return fi.Sequence
	}
	a.fs.unreadable["locked"] = true
	a.exec(`DELETE FROM vault_blocks WHERE hash IN (SELECT hash FROM blockmap WHERE name='locked')`)
	iso, clip := sequence("disk.iso"), sequence("clip")
	a.connect(-1)
	g.settle()
	if sequence("disk.iso") != iso || sequence("clip") != clip {
		t.Error("sent again: a file that is excluded, or over the size limit")
	}
	if list := a.m.Unannounced("f"); len(list) != 1 || list[0].Name != "locked" {
		t.Errorf("files said not to be sent: %+v", list)
	}
	last := a.db.Sequence()
	for range 3 {
		a.connect(-1)
		if err := a.db.RereadNode(g.node.id); err != nil {
			t.Fatal(err)
		}
		a.m.askIndex(a.m.peers[g.node.id], "f")
		g.settle()
	}
	if n := a.db.Sequence() - last; n != 0 {
		t.Errorf("%d numbers given for nothing", n)
	}

	// Off the mobile network, the file that was held back is looked for too.
	onNode := func() bool {
		t.Helper()
		e, err := g.store().Entry(mustKey(t, 1, 1).FileID("clip"))
		if err != nil {
			t.Fatal(err)
		}
		return e != nil
	}
	if onNode() {
		t.Fatal("setup: the node has the file that is over the limit")
	}
	a.m.SetSizeLimit("f", 0)
	g.settle()
	if !onNode() {
		t.Error("the file that was over the limit is not on the node")
	}
	last = a.db.Sequence()
	a.connect(-1)
	g.settle()
	if n := a.db.Sequence() - last; n != 0 {
		t.Errorf("%d numbers given for nothing once the limit is gone", n)
	}
}

// TestNodeWithoutTheFolderIsAskedNothing: a connected node that does not list the
// folder says neither what it holds nor what it has received.
func TestNodeWithoutTheFolderIsAskedNothing(t *testing.T) {
	g := newGroup(t)
	a := g.add("a", mustKey(t, 1, 1))
	a.write("doc", "1")
	g.node.m.RemoveFolder("f")
	c := a.connect(-1)
	g.deliver()
	a.scan()
	a.m.CheckPurges("f")
	g.deliver()
	if n := len(c.purges()); n != 0 {
		t.Errorf("%d purges asked", n)
	}
}

// TestDeviceBehindTheNodeSendsNothingAgain: a file that the node has in a later
// version, or in another one that this device has yet to put together with its
// own, is not lacking.
func TestDeviceBehindTheNodeSendsNothingAgain(t *testing.T) {
	g := newGroup(t)
	k1 := mustKey(t, 1, 1)
	a, b := g.add("a", k1), g.add("b", k1)
	a.write("doc", "first")
	a.write("other", "unchanged")
	a.connect(-1)
	b.connect(-1)
	g.settle()
	a.disconnect()
	g.trusted = []*station{b}
	b.write("doc", "changed elsewhere")
	g.settle()

	g.trusted = []*station{a}
	a.reconfigure(func(c *engine.Config) { c.Type = engine.SendOnly })
	a.asLeftByAnEarlierVersion()
	last := a.db.Sequence()
	a.connect(-1)
	g.settle()
	if n := a.db.Sequence() - last; n != 0 {
		t.Errorf("%d entries sent again, want none", n)
	}
	local, err := a.db.Local("doc")
	if err != nil {
		t.Fatal(err)
	}
	remote, err := a.db.Remote(g.node.id, "doc")
	if err != nil || remote == nil {
		t.Fatalf("setup: %v", err)
	}
	if order := index.Compare(local.Version, remote.Version); order != index.Lesser {
		t.Fatalf("setup: the version of the device compares %v with that of the node", order)
	}
}
