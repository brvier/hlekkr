package node

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/model"
	"hlekkr/core/pairing"
	"hlekkr/core/transport"
)

// TestAdoptedAfterItsLevelChanged: a device was removed, then taken back with
// another trust level, while the one that adopts it now was off. The adoption
// is where it hears of that: it announces the level that the group gives, or
// refuses to give another one.
func TestAdoptedAfterItsLevelChanged(t *testing.T) {
	setUp := func(t *testing.T, before, after string) (a, x *tnode) {
		c, a, x := newTestNode(t, "gamma"), newTestNode(t, "alpha"), newTestNode(t, "server")
		pairAll(t, c, a)
		_, err := useJoin(t, x, c, pairing.Grant{Trust: before})
		must(t, err)
		waitFor(t, "alpha to know the server", 20*time.Second, func() bool { return trustOfPeer(a, x.ID()) == before })
		a.Stop()
		must(t, c.RevokePeer(x.ID()))
		waitFor(t, "the server to know that it is out", 20*time.Second, func() bool { return hasProblem(x, "self-revoked") })
		_, err = useJoin(t, x, c, pairing.Grant{Trust: after})
		must(t, err)
		c.Stop()
		x = startAgain(t, x) // at another address
		return startAgain(t, a), x
	}
	for _, trust := range []string{"trusted", "untrusted"} {
		t.Run("without a level, now "+trust, func(t *testing.T) {
			before := map[string]string{"trusted": "untrusted", "untrusted": "trusted"}[trust]
			a, x := setUp(t, before, trust)
			res, err := useJoin(t, x, a, pairing.Grant{})
			must(t, err)
			said := trustFromPB(a.group.Announcement(x.ID()).Body.Trust).String()
			if res.Trust != trust || trustOfPeer(a, x.ID()) != trust || said != trust {
				t.Errorf("the group has it as %s: adopted as %s, held as %s, announced as %s", trust, res.Trust, trustOfPeer(a, x.ID()), said)
			}
			if x.selfUntrusted() != (trust == "untrusted") {
				t.Errorf("the server takes itself for an untrusted node: %v", x.selfUntrusted())
			}
		})
	}
	t.Run("with another level", func(t *testing.T) {
		a, x := setUp(t, "untrusted", "trusted")
		must(t, a.AddFolder(config.Folder{ID: "secret", Path: a.folder}))
		res, err := useJoin(t, x, a, pairing.Grant{Trust: "untrusted", Folders: []string{"secret"}})
		if err == nil || !strings.Contains(err.Error(), "remove it first") {
			t.Errorf("a trusted device is adopted as %s: %v", res.Trust, err)
		}
		if shares(a, "secret", x.ID()) {
			t.Error("it gets in clear what was meant to reach a node sealed")
		}
	})
}

// TestLevelHeardJustBeforeAPairing: the group takes a device back between the
// check of what is asked and the signature.
func TestLevelHeardJustBeforeAPairing(t *testing.T) {
	_, a, b, x := loweredOnA(t)
	b.handleStatements(a.ID(), a.group.Statements())
	k := pairing.KeysOf(x.id)
	_, err := b.addPairedDevice(transport.Peer{ID: x.ID(), EdPublic: k.Ed25519, MLPublic: k.MLDSA},
		config.Peer{ID: x.ID().String(), Name: x.name}, model.Trusted)
	if err == nil || trustFromPB(b.group.Announcement(x.ID()).Body.Trust) != model.Untrusted {
		t.Errorf("announced as a trusted device (%v)", err)
	}
}

// TestMissingDeviceKeepsItsLevel: a device that is missing from the
// configuration alone, after the loss of the file for instance, comes back with
// the level that the group gives it.
func TestMissingDeviceKeepsItsLevel(t *testing.T) {
	s := newGroup(t, "A", "B", "X")
	b, x := s.node("B"), s.node("X")
	s.revoke("A", "X")
	s.pairAs("A", "X", model.Untrusted)
	s.settle()
	cfg := b.Config()
	cfg.Peers = slices.DeleteFunc(slices.Clone(cfg.Peers), func(p config.Peer) bool { return p.ID == x.ID().String() })
	must(t, cfg.Save(b.paths.ConfigFile))
	b.startOver(t)
	if b.holds(x) {
		t.Fatal("a device that the user took out of the file is back")
	}
	code := pairing.Payload{Kind: pairing.KindJoin, ID: x.ID()}
	if trust, err := b.checkUse(code, pairing.Grant{}); err != nil || trust != model.Untrusted {
		t.Errorf("adopted without a level, it would be %s (%v)", trust, err)
	}
	if trust, err := b.checkUse(code, pairing.Grant{Trust: "untrusted"}); err != nil || trust != model.Untrusted {
		t.Errorf("adopted with its level, it would be %s (%v)", trust, err)
	}
	_, adopt := b.checkUse(code, pairing.Grant{Trust: "trusted"})
	for what, err := range map[string]error{"adopted": adopt, "declared": b.AddPeer(config.Peer{ID: x.ID().String(), Trust: "trusted"})} {
		if err == nil || !strings.Contains(err.Error(), "without a trust level first") {
			t.Errorf("%s as a trusted device: %v", what, err)
		}
	}
	// What the refusal says to do works.
	must(t, b.AddPeer(config.Peer{ID: x.ID().String()}))
	if d, _ := b.model.Device(x.ID()); d.Trust != model.Untrusted {
		t.Errorf("declared without a level, it is %s", d.Trust)
	}
	s.revoke("B", "X")
	s.settle()
	s.pairAs("B", "X", model.Trusted)
	s.settle()
	for _, name := range []string{"A", "B"} {
		if d, _ := s.node(name).model.Device(x.ID()); d.Trust != model.Trusted {
			t.Errorf("once removed and paired again, it is %s for %s", d.Trust, name)
		}
	}
}

// TestReturnWithoutItsAnnouncement: the announcement that brought a device back
// may have left the registry before this device has followed it.
func TestReturnWithoutItsAnnouncement(t *testing.T) {
	s := newGroup(t, "A", "B", "X")
	a, b, x := s.node("A"), s.node("B"), s.node("X")
	s.revoke("A", "X")
	b.handleStatements(a.ID(), a.group.Statements())
	s.pairAs("A", "X", model.Untrusted)
	b.hear(a.ID(), a.group.Statements())
	if len(b.returned()) != 1 {
		t.Fatalf("%d returns to follow", len(b.returned()))
	}
	b.group = pairing.NewGroup(pairing.KeysOf(b.id))
	b.hear(a.ID(), nil)
	b.followGroup()
	if n := len(b.returned()); n != 0 || b.leaving(x.ID()) {
		t.Errorf("%d returns left, leaving: %v", n, b.leaving(x.ID()))
	}
}

// TestDoubtfulLevelIsNotSpread: an old configuration put back on B makes a
// trusted device of an untrusted node, for B alone: what B signs about the
// group afterwards does not make one of it for the others.
func TestDoubtfulLevelIsNotSpread(t *testing.T) {
	for what, next := range map[string]func(s *groupSim){
		"pairs a new device":     func(s *groupSim) { s.pair("B", "N") },
		"removes another member": func(s *groupSim) { s.revoke("B", "C") },
		"removes the member that announced it": func(s *groupSim) {
			s.revoke("B", "A")
			s.pair("B", "N")
		},
	} {
		t.Run(what, func(t *testing.T) {
			s := newGroupSim(t, "A", "B", "C", "X", "N")
			b, x, newcomer := s.node("B"), s.node("X"), s.node("N")
			for _, dev := range []string{"B", "C", "X"} {
				s.pair("A", dev)
			}
			s.settle()
			old, err := os.ReadFile(b.paths.ConfigFile)
			must(t, err)
			s.revoke("A", "X")
			s.pairAs("A", "X", model.Untrusted)
			s.settle()
			must(t, os.WriteFile(b.paths.ConfigFile, old, 0o600))
			b.startOver(t)
			s.settle()
			next(s)
			s.settle()
			for _, n := range s.nodes {
				if st := n.group.Announcement(x.ID()); st != nil && trustFromPB(st.Body.Trust) == model.Trusted {
					t.Errorf("%s has it announced as a trusted device by %s", n.name, s.nameOf(st.Issuer))
				}
				if d, ok := n.model.Device(x.ID()); ok && n != b && d.Trust == model.Trusted {
					t.Errorf("%s holds it as a trusted device", n.name)
				}
			}
			if what == "pairs a new device" && !newcomer.holds(x) {
				t.Error("the newcomer never learns of it")
			}
			if !x.selfUntrusted() {
				t.Error("the node takes itself for a trusted device")
			}
			b.Dismiss("trust-mismatch", "", "")
			if b.startOver(t); b.problem("trust-mismatch", x) == nil {
				t.Error("nothing says any more that B alone holds it as a trusted device")
			}
		})
	}
}

// TestLowerLevelIsTold: the other way round, the user reads that B alone holds
// a trusted device as an untrusted node before B tells it to a new device.
func TestLowerLevelIsTold(t *testing.T) {
	s := newGroupSim(t, "A", "B", "X")
	b, x := s.node("B"), s.node("X")
	s.pair("A", "B")
	s.pairAs("A", "X", model.Untrusted)
	s.settle()
	old, err := os.ReadFile(b.paths.ConfigFile)
	must(t, err)
	s.revoke("A", "X")
	s.pair("A", "X")
	s.settle()
	must(t, os.WriteFile(b.paths.ConfigFile, old, 0o600))
	if b.startOver(t); b.problem("trust-mismatch", x) == nil {
		t.Error("nothing says that the others hold it as a trusted device")
	}
}

// TestReturnAnnouncedTwice: two members take a device back at the same time,
// with two trust levels, and a third one hears both before it follows the
// first. The last one counts, and the device is not kept out.
func TestReturnAnnouncedTwice(t *testing.T) {
	s := newGroup(t, "A", "B", "C", "X")
	a, b, c, x := s.node("A"), s.node("B"), s.node("C"), s.node("X")
	s.revoke("A", "X")
	for _, n := range []*simNode{b, c} {
		n.handleStatements(a.ID(), a.group.Statements())
	}
	s.pairAs("A", "X", model.Untrusted)
	s.now = s.now.Add(time.Minute)
	c.declare(t, x, model.Trusted)
	b.hear(a.ID(), a.group.Statements())
	b.hear(c.ID(), c.group.Statements())
	b.followGroup()
	if d, _ := b.model.Device(x.ID()); !b.member(x.ID()) || d.Trust != model.Trusted || len(b.returned()) > 0 {
		t.Errorf("X counts: %v, as %s, with %d returns left to follow", b.member(x.ID()), d.Trust, len(b.returned()))
	}
}

// TestNodeGivesUpItsOwnRemovals: X removed A when it was a trusted device, and
// nobody heard of it. Taken back as an untrusted node, it follows the group:
// it would otherwise refuse A, and never hear that A removed B.
func TestNodeGivesUpItsOwnRemovals(t *testing.T) {
	s := newGroup(t, "A", "B", "D", "X")
	a, b, x := s.node("A"), s.node("B"), s.node("X")
	s.revoke("X", "A")
	s.revoke("D", "X")
	s.pairAs("D", "X", model.Untrusted)
	s.settle()
	if !linked(a, x) {
		t.Fatal("the node refuses a member of its group")
	}
	s.revoke("A", "B")
	if s.settle(); !x.group.Revoked(b.ID()) || x.holds(b) {
		t.Error("the node still serves a device that the group removed")
	}
}
