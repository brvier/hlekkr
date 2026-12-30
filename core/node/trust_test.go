package node

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/identity"
	"hlekkr/core/model"
	"hlekkr/core/pairing"
)

// adoptUntrusted makes a adopt node as an untrusted device that keeps folder
// "f" of a.
func adoptUntrusted(t *testing.T, a, node *tnode) {
	t.Helper()
	must(t, a.AddFolder(config.Folder{ID: "f", Path: a.folder}))
	join, err := node.CreatePairing(pairing.KindJoin, pairing.Grant{})
	must(t, err)
	_, err = a.UsePairing(context.Background(), join.Payload, pairing.Grant{Trust: "untrusted", Folders: []string{"f"}})
	must(t, err)
	waitFor(t, "the vault on the node", 20*time.Second, func() bool {
		st, err := node.Folder("f")
		return err == nil && st.Vault != nil
	})
	awaitListed(t, a, node, "f")
}

// TestAddPeerKeepsWhatIsNotGiven: declaring a known device again gives it a
// new address, nothing more. Its trust above all is not raised by leaving it
// out: an untrusted node would then receive the folder keys.
func TestAddPeerKeepsWhatIsNotGiven(t *testing.T) {
	a, node := newTestNode(t, "alpha"), newTestNode(t, "vps")
	adoptUntrusted(t, a, node)
	_, err := a.updateConfig(func(c *config.Config) error {
		p, _ := c.Peer(node.ID())
		p.Hub, p.IntroducedBy, p.Restored = true, a.ID().String(), true
		return nil
	})
	must(t, err)

	must(t, a.AddPeer(config.Peer{ID: node.ID().String(), Addresses: []string{"203.0.113.7:22100"}}))
	p, _ := a.Config().Peer(node.ID())
	if p.Name != "vps" || !p.Hub || p.IntroducedBy != a.ID().String() || !p.Restored {
		t.Errorf("only the addresses were given: %+v", p)
	}
	if !slices.Equal(p.Addresses, []string{"203.0.113.7:22100"}) {
		t.Errorf("addresses %q", p.Addresses)
	}
	if p.Trust != "untrusted" || trustOfPeer(a, node.ID()) != "untrusted" {
		t.Errorf("trust %q in the configuration, %q in the model", p.Trust, trustOfPeer(a, node.ID()))
	}
	if keys, _ := a.keysFor(node.ID(), "f"); len(keys) != 0 {
		t.Errorf("%d folder keys for an untrusted node", len(keys))
	}

	must(t, a.AddPeer(config.Peer{ID: node.ID().String(), Name: "rented server"}))
	if p, _ := a.Config().Peer(node.ID()); p.Name != "rented server" || len(p.Addresses) != 1 {
		t.Errorf("only the name was given: %+v", p)
	}
	must(t, a.AddPeer(config.Peer{ID: node.ID().String(), Addresses: []string{}}))
	if p, _ := a.Config().Peer(node.ID()); len(p.Addresses) != 0 {
		t.Errorf("addresses not removed: %q", p.Addresses)
	}
}

// TestAddPeerRefusesOtherTrust: the trust of a device is given when it is
// paired, for the whole group. Changing it here alone is refused, in both
// directions, and the message says what to do.
func TestAddPeerRefusesOtherTrust(t *testing.T) {
	a, node, b := newTestNode(t, "alpha"), newTestNode(t, "vps"), newTestNode(t, "beta")
	adoptUntrusted(t, a, node)
	pairAll(t, a, b)
	for _, c := range []struct {
		id    identity.DeviceID
		trust string
	}{{node.ID(), "trusted"}, {b.ID(), "untrusted"}} {
		before := trustOfPeer(a, c.id)
		err := a.AddPeer(config.Peer{ID: c.id.String(), Name: "renamed", Trust: c.trust})
		if err == nil || !strings.Contains(err.Error(), "pair") {
			t.Errorf("%s made %s: %v", before, c.trust, err)
		}
		if p, _ := a.Config().Peer(c.id); p.Trust != before || p.Name == "renamed" || trustOfPeer(a, c.id) != before {
			t.Errorf("refused, yet the device is now %+v", p)
		}
		must(t, a.AddPeer(config.Peer{ID: c.id.String(), Trust: before})) // no change asked
	}
}

// TestAddPeerRefusesRevokedDevice: a revocation is final (SPEC.md §5). A
// device declared by hand would only disappear again at the next statement or
// at the next start; the message sends to the pairing, which lifts it.
func TestAddPeerRefusesRevokedDevice(t *testing.T) {
	a, b := newTestNode(t, "alpha"), newTestNode(t, "beta")
	pairAll(t, a, b)
	must(t, a.RevokePeer(b.ID()))
	err := a.AddPeer(config.Peer{ID: b.ID().String(), Name: "beta", Addresses: b.ListenAddrs()})
	if err == nil || !strings.Contains(err.Error(), "pair") {
		t.Fatalf("a revoked device is declared by hand: %v", err)
	}
	if a.Model().IsKnown(b.ID()) {
		t.Fatal("the revoked device is known again")
	}
}

// TestUnreadableTrustIsNotTrusted: a level that cannot be read never stands
// for the one that gives the keys.
func TestUnreadableTrustIsNotTrusted(t *testing.T) {
	if trust, err := model.ParseTrust("Untrusted"); err == nil || trust == model.Trusted {
		t.Errorf("trust %v, error %v", trust, err)
	}
	a, b := newTestNode(t, "alpha"), newTestNode(t, "beta")
	a.applyPeer(config.Peer{ID: b.ID().String(), Name: "beta", Trust: "Untrusted"})
	if got := trustOfPeer(a, b.ID()); got == "trusted" {
		t.Errorf("a device with an unreadable trust is %s", got)
	}
}
