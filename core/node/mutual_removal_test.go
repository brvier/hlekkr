package node

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/pairing"
)

// TestThirdMemberAfterMutualRemoval: two members removed each other, then one
// adopts the other again. The third member receives both revocations and both
// announcements, in any order, and again at each connection. It ends with
// everybody, and does not take one out each time it hears of the other.
func TestThirdMemberAfterMutualRemoval(t *testing.T) {
	a, b, c := newTestNode(t, "alpha"), newTestNode(t, "beta"), newTestNode(t, "gamma")
	pairAll(t, a, b, c)
	together := func() bool { return inSession(a, b) && inSession(a, c) && inSession(b, c) }
	waitFor(t, "the first sessions", 20*time.Second, together)
	if err := a.RemovePeer(b.ID()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "beta out of the group", 20*time.Second, func() bool { return !c.Model().IsKnown(b.ID()) && !b.Model().Connected(a.ID()) })
	if err := b.RemovePeer(a.ID()); err != nil {
		t.Fatal(err)
	}
	if _, err := useJoin(t, b, a, pairing.Grant{Trust: "trusted"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "everybody together again", 20*time.Second, together)

	share := func(n *tnode, others ...*tnode) {
		t.Helper()
		var ids []string
		for _, o := range others {
			ids = append(ids, o.ID().String())
		}
		if err := n.AddFolder(config.Folder{ID: "f", Path: n.folder, Devices: ids}); err != nil {
			t.Fatal(err)
		}
	}
	share(a, c)
	share(b, c)
	share(c, a, b)
	for _, name := range []string{"one", "two", "three"} {
		c = startAgain(t, c)
		for _, n := range []*tnode{a, b} {
			// It arrives after the statements that open the connection.
			file := name + " from " + n.Name()
			os.WriteFile(filepath.Join(n.folder, file), []byte(file), 0o644)
			n.Rescan("f")
			waitFor(t, file, 30*time.Second, func() bool { return readFile(filepath.Join(c.folder, file)) == file })
		}
		if out := c.Events().Recent(ringSize, func(e Event) bool { return e.Type == "device-revoked" }); len(out) > 0 {
			t.Fatalf("gamma knew everything, and took out %d devices: %+v", len(out), out)
		}
	}
}
