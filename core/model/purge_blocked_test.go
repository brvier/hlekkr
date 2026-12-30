package model

import (
	"testing"

	"hlekkr/core/engine"
	"hlekkr/core/protocol/pb"
	"hlekkr/core/vault"
)

// blocked is how many entries a device says keep an older key open on the node.
func (s *station) blocked() int {
	s.g.t.Helper()
	nodes := s.m.VaultPeers("f")
	if len(nodes) != 1 {
		s.g.t.Fatalf("%d untrusted nodes", len(nodes))
	}
	return nodes[0].PurgeBlocked
}

// TestFileNoLongerTakenIsCounted: a device renews the key while the node has a
// file that it does not take any more, or not in that version. It never sends it
// under the new key: the node keeps it, with the former key and everything that
// one seals, and the device says so until the file goes again.
func TestFileNoLongerTakenIsCounted(t *testing.T) {
	k1, k2 := mustKey(t, 1, 1), mustKey(t, 2, 5)
	ignoring := func(pattern ...string) func(*engine.Config) {
		return func(c *engine.Config) { c.Ignores = pattern }
	}
	typed := func(typ engine.FolderType) func(*engine.Config) {
		return func(c *engine.Config) { c.Type = typ }
	}
	for _, tc := range []struct {
		name string
		// leave has the device leave out the file "doc", which other changed
		// last if need be, take has it take the file again.
		leave func(g *group, a, other *station)
		take  func(*engine.Config)
	}{
		{"excluded since", func(_ *group, a, _ *station) { a.reconfigure(ignoring("doc")) }, ignoring()},
		{"changed here, receive-only", func(g *group, a, _ *station) {
			a.reconfigure(typed(engine.ReceiveOnly))
			a.write("doc", "changed here")
		}, typed(engine.SendReceive)},
		{"changed elsewhere, send-only", func(g *group, a, other *station) {
			a.reconfigure(typed(engine.SendOnly))
			other.write("doc", "changed elsewhere")
		}, typed(engine.SendReceive)},
		{"deleted elsewhere, send-only", func(g *group, a, other *station) {
			a.reconfigure(typed(engine.SendOnly))
			if err := other.fs.Remove("doc"); err != nil {
				t.Fatal(err)
			}
		}, typed(engine.SendReceive)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newGroup(t)
			a, other := g.add("a", k1), g.add("other", k1)
			a.write("notes", "taken by both")
			a.write("doc", "first")
			a.connect(-1)
			other.connect(-1)
			g.settle()
			tc.leave(g, a, other)
			a.connect(-1)
			g.settle()
			other.disconnect() // for good
			g.trusted = []*station{a}
			if n := a.blocked(); n != 0 {
				t.Errorf("%d entries counted before the key is renewed", n)
			}
			a.setKeys(k1, k2)
			g.settle()
			if g.kept()[1] == 0 {
				t.Fatalf("setup: nothing keeps the former key: %v", g.kept())
			}
			if n := a.blocked(); n != 1 {
				t.Errorf("%d entries counted, want the one that this device does not take", n)
			}

			a.reconfigure(tc.take)
			a.connect(-1)
			g.settle()
			if got := g.kept(); got[1] != 0 || got[2] != 2 || a.blocked() != 0 {
				t.Errorf("once it takes the file again: %v on the node, %d counted", got, a.blocked())
			}
		})
	}
}

// TestConflictNoLongerTakenIsCounted: the node has two versions of a file, each
// under its own key, and the device takes neither, or not the one it did not make.
func TestConflictNoLongerTakenIsCounted(t *testing.T) {
	k1, k2 := mustKey(t, 1, 1), mustKey(t, 2, 5)
	sides := func(g *group) (x, y *station, fx, fy *pb.FileInfo) {
		x, y = g.add("x", k1), g.add("y", k2)
		x.write("doc", "side x")
		y.write("doc", "side y")
		x.step()
		y.step()
		fx, _ = x.db.Local("doc")
		fy, _ = y.db.Local("doc")
		return x, y, fx, fy
	}
	t.Run("excluded", func(t *testing.T) {
		g := newGroup(t)
		x, y, fx, fy := sides(g)
		g.adopt(x, k1, fx)
		g.adopt(y, k2, fy)
		g.trusted = nil
		b := g.addExcluding("b", []string{"doc"}, k1, k2)
		b.connect(-1)
		g.settle()
		if got := g.kept(); got[1] != 1 || got[2] != 1 {
			t.Fatalf("setup: %v", got)
		}
		if n := b.blocked(); n != 1 {
			t.Errorf("%d entries counted, want 1", n)
		}
	})
	t.Run("send-only", func(t *testing.T) {
		g := newGroup(t)
		x, y, fx, _ := sides(g)
		g.adopt(x, k1, fx)
		g.trusted = []*station{y}
		y.ring = vault.NewKeyring("f", []*vault.Key{k1, k2})
		y.reconfigure(func(c *engine.Config) { c.Type = engine.SendOnly })
		y.connect(-1)
		g.settle()
		if got := g.kept(); got[1] != 1 || got[2] != 1 || len(y.files()) != 1 {
			t.Fatalf("setup: %v on the node, files %q", got, y.files())
		}
		if n := y.blocked(); n != 1 {
			t.Errorf("%d entries counted, want 1", n)
		}
	})
}

// TestNothingIsCountedOnTheWay: a renewal takes time, and so does a conflict
// between two keys, of which a device reads one side, then the other. Nothing
// says meanwhile that the former key stays: this device is at it.
func TestNothingIsCountedOnTheWay(t *testing.T) {
	k1, k2 := mustKey(t, 1, 1), mustKey(t, 2, 5)
	g := newGroup(t)
	a, x := g.add("a", k1), g.add("x", k1)
	for i := range 5 {
		a.write(content(i))
	}
	a.write("doc", "base")
	a.connect(-1)
	x.connect(-1)
	g.settle()
	a.disconnect()
	x.write("doc", "last work of a device that is lost since")
	x.write("new", "its last file")
	g.settle()
	x.disconnect()
	g.trusted = []*station{a}
	a.write("doc", "work of this one")
	a.scan()
	a.setKeys(k1, k2)

	never := func(when string) {
		t.Helper()
		if n := a.blocked(); n != 0 {
			t.Errorf("%s: %d entries counted", when, n)
		}
	}
	a.connect(-1)
	for range 12 {
		for _, s := range []*station{a, g.node} {
			for len(s.inbox) > 0 {
				e := s.inbox[0]
				s.inbox = s.inbox[1:]
				if err := s.m.OnMessage(e.over, e.msg); err != nil {
					t.Fatal(err)
				}
				never("after a message")
			}
		}
		a.step()
		never("after a pull")
		g.receive()
		never("after a pull of the node")
	}
	g.settle()
	if got := g.kept(); got[1] != 0 || len(a.files()) != 8 {
		t.Fatalf("at the end: %v on the node, files %q", got, a.files())
	}
	never("at the end")
}
