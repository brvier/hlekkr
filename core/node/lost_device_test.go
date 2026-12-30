package node

import (
	"errors"
	"testing"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/pairing"
)

// TestLostDeviceRemovedAfterARestoration: the untrusted node goes on trusting
// the devices of before the loss, a stolen one included, and the restored device
// does not know them. It removes one all the same, given its identifier: the
// node lets it in no more, and the keys that it had are to be renewed. The node
// ignores what a restored device signs until the two are paired: a removal made
// before takes effect then.
func TestLostDeviceRemovedAfterARestoration(t *testing.T) {
	for _, early := range []bool{false, true} {
		name := "once paired with the node"
		if early {
			name = "before the pairing with the node"
		}
		t.Run(name, func(t *testing.T) {
			stolen, node := newBackup(t, config.Folder{ID: "docs"})
			text := printSheet(t, stolen, node)
			stolen.Stop()
			d := restoredFrom(t, text)
			if early {
				must(t, d.RevokePeer(stolen.ID()))
				waitFor(t, "the revocation ignored by the node", 20*time.Second, func() bool { return hasEvent(node, "untrusted-statement", d.ID()) })
				if got := trustOfPeer(node, stolen.ID()); got != "trusted" {
					t.Fatalf("before the pairing, the node holds the stolen device as %s", got)
				}
			}
			_, err := useJoin(t, node, d, pairing.Grant{Trust: "untrusted"})
			must(t, err)
			if !early {
				must(t, d.RevokePeer(stolen.ID()))
			}
			waitFor(t, "the stolen device removed from the node", 20*time.Second, func() bool { return !node.Model().IsKnown(stolen.ID()) })
			if savedPeer(t, node, stolen) {
				t.Error("the node still has it in its configuration")
			}
			startAgain(t, stolen)
			waitFor(t, "a call of the stolen device refused", 20*time.Second, func() bool {
				node.mu.Lock()
				defer node.mu.Unlock()
				return node.told[stolen.ID()].revocation != [32]byte{}
			})
			if node.Model().Connected(stolen.ID()) || node.Model().IsKnown(stolen.ID()) {
				t.Error("the node took the stolen device back")
			}

			if !needsRenewal(d, "docs", stolen) {
				t.Errorf("nothing says that the key must be renewed: %v", problemKinds(d))
			}
			_, err = d.RotateKey("docs")
			must(t, err)
			if needsRenewal(d, "docs", stolen) {
				t.Error("still said once the key is renewed")
			}
		})
	}
}

// needsRenewal tells whether n says that the key of a folder must be renewed
// because of a device.
func needsRenewal(n *tnode, folder string, because *tnode) bool {
	for _, p := range n.Status().Problems {
		if p.Kind == "key-rotation-needed" && p.Folder == folder && p.Device == because.ID().String() {
			return true
		}
	}
	return false
}

// TestUnknownDeviceRemoved: the revocation of a device that this one does not
// know goes to the whole group. None is signed where nobody would follow it, on
// an untrusted node or on a device that is out of the group itself, nor against
// the device that is asked.
func TestUnknownDeviceRemoved(t *testing.T) {
	s := newGroup(t, "A", "B", "C", "U")
	x := newGroupSim(t, "X").node("X").ID()
	a, b, c, u := s.node("A"), s.node("B"), s.node("C"), s.node("U")
	s.revoke("A", "B")
	s.meet("A-U", "A-C")
	b.handleStatements(a.ID(), a.group.Statements())
	for _, n := range []*simNode{b, u} {
		if err := n.RevokePeer(x); !errors.Is(err, ErrNotFound) || n.group.Revoked(x) {
			t.Errorf("on %s: %v, revoked %v", n.name, err, n.group.Revoked(x))
		}
	}
	if err := a.RevokePeer(a.ID()); !errors.Is(err, ErrNotFound) || a.group.Revoked(a.ID()) {
		t.Errorf("a device against itself: %v, revoked %v", err, a.group.Revoked(a.ID()))
	}
	must(t, a.RevokePeer(x))
	if err := a.RevokePeer(x); !errors.Is(err, ErrNotFound) {
		t.Errorf("a second time: %v, want not found", err)
	}
	s.settle()
	for _, n := range []*simNode{a, c, u} {
		if !n.group.Revoked(x) {
			t.Errorf("%s does not hold the device revoked", n.name)
		}
	}
	s.members("A", "C", "U")
	s.members("C", "A", "U")
	s.members("U", "A", "C")
}

// TestKeysOfAnUnknownDevice: a device that is not known here may have had the
// key of every folder, and they are all to be renewed once it is removed. An
// untrusted node had none, here one that the user took out of the configuration
// by hand: the group still says what it is.
func TestKeysOfAnUnknownDevice(t *testing.T) {
	s := newGroup(t, "A", "U")
	cfg := s.node("A").Config()
	cfg.Peers = nil
	must(t, cfg.Save(s.node("A").paths.ConfigFile))
	s.restart("A")
	a := s.node("A")
	for _, f := range []string{"f", "g"} {
		must(t, a.ensureFolderKey(f, false))
	}
	must(t, a.RevokePeer(s.node("U").ID()))
	if len(a.keyRotation) > 0 {
		t.Errorf("keys to renew because of an untrusted node: %v", a.keyRotation)
	}
	x := newGroupSim(t, "X").node("X").ID()
	must(t, a.RevokePeer(x))
	s.restart("A")
	for _, f := range []string{"f", "g"} {
		if r := s.node("A").keyRotation[f]; r.Device != x.String() || r.Generation != 1 {
			t.Errorf("folder %s: %+v", f, r)
		}
	}
}
