package model

import (
	"testing"

	"hlekkr/core/vault"
)

// indexAsked counts how many times a device asked for the whole index of the
// node in a session.
func (c *groupConn) indexAsked() (n int) {
	for _, m := range c.sent {
		for _, f := range m.GetClusterConfig().GetFolders() {
			if f.Resend {
				n++
			}
		}
	}
	return n
}

// lacksKey makes a group where the node holds one file, sealed with k2 by a
// device that is gone, and adds a device that only has k1.
func lacksKey(t *testing.T, k1, k2 *vault.Key) (g *group, b *station) {
	t.Helper()
	g = newGroup(t)
	a := g.add("a", k2)
	a.write("doc", "only on the node")
	a.connect(-1)
	g.settle()
	a.disconnect()
	g.trusted = nil
	return g, g.add("b", k1)
}

// TestKeyComesWhileTheIndexIsOpened: a device that was just added gets the index
// of the node and the key at the same moment, over two connections. The entries
// that were being opened are read again: they were noted as unreadable after
// the key had asked for the index, and nothing more would come of the node.
func TestKeyComesWhileTheIndexIsOpened(t *testing.T) {
	k1, k2 := mustKey(t, 1, 1), mustKey(t, 2, 5)
	g, b := lacksKey(t, k1, k2)
	opening := false
	var later []func()
	b.m.hooks.Keyring = func(string) *vault.Keyring {
		ring := b.ring
		if opening {
			opening = false
			// What the key has sent waits for the database, which records the
			// entries first.
			b.m.hooks.Async = func(fn func()) { later = append(later, fn) }
			b.setKeys(k1, k2)
		}
		return ring
	}
	c := b.connect(-1)
	for !opening && later == nil {
		s := b
		if len(b.inbox) == 0 {
			s = g.node
		}
		if len(s.inbox) == 0 {
			t.Fatal("setup: the node sent nothing of its index")
		}
		e := s.inbox[0]
		s.inbox = s.inbox[1:]
		opening = s == b && e.msg.GetSealedIndexUpdate() != nil
		if err := s.m.OnMessage(e.over, e.msg); err != nil {
			t.Fatal(err)
		}
	}
	b.m.hooks.Async = func(fn func()) { fn() }
	for _, fn := range later {
		fn()
	}
	g.settle()
	if got := b.files()["doc"]; got != "only on the node" {
		_, seq, noted, err := b.db.NodeRead(g.node.id)
		t.Fatalf("files %q; index read up to %d (%v, %v), %+v", b.files(), seq, noted, err, b.m.VaultPeers("f")[0])
	}
	if n := c.indexAsked(); n > 3 { // when the session starts, for the key, and for these entries
		t.Errorf("index asked %d times", n)
	}
}

// TestStopAfterTheKeyIsStored: a device stores the key it lacked, and stops
// before it does anything with it. The entries it could not open are counted
// until they are read again, which the next session does, once.
func TestStopAfterTheKeyIsStored(t *testing.T) {
	k1, k2 := mustKey(t, 1, 1), mustKey(t, 2, 5)
	g, b := lacksKey(t, k1, k2)
	b.connect(-1)
	g.settle()
	if vp := b.m.VaultPeers("f")[0]; vp.Unreadable != 1 {
		t.Fatalf("setup: %+v", vp)
	}
	b.disconnect()
	b.ring = vault.NewKeyring("f", []*vault.Key{k1, k2})
	if vp := b.m.VaultPeers("f")[0]; vp.Unreadable != 1 {
		t.Errorf("an entry that was not read is not counted any more: %+v", vp)
	}
	c := b.connect(-1)
	g.settle()
	if got := b.files()["doc"]; got != "only on the node" {
		t.Fatalf("files %q", b.files())
	}
	if vp := b.m.VaultPeers("f")[0]; vp.Unreadable != 0 || c.indexAsked() != 1 {
		t.Errorf("%+v, index asked %d times, want once", vp, c.indexAsked())
	}
	c = b.connect(-1)
	g.settle()
	if n := c.indexAsked(); n != 0 {
		t.Errorf("index asked %d times in the session that follows", n)
	}
}
