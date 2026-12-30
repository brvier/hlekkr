package node

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/pairing"
	"hlekkr/core/protocol/pb"
	"hlekkr/core/transport"
)

// TestCodeBetweenKnownDevices: a code used by a device that is already paired
// does what it says, in both directions: the folders are shared, the token is
// used up, and the screen that shows the code is told.
func TestCodeBetweenKnownDevices(t *testing.T) {
	a, b := newTestNode(t, "alpha"), newTestNode(t, "beta")
	pairAll(t, a, b)
	awaitLink(t, a, b)
	for _, n := range []*tnode{a, b} {
		if err := n.AddFolder(config.Folder{ID: "from-" + n.Name(), Path: n.folder}); err != nil {
			t.Fatal(err)
		}
	}
	keep := func(n, other *tnode) {
		t.Helper()
		if trustOfPeer(n, other.ID()) != "trusted" || n.deviceName(other.ID()) != other.Name() {
			t.Fatalf("%s holds %s as %s, named %q", n.Name(), other.Name(), trustOfPeer(n, other.ID()), n.deviceName(other.ID()))
		}
	}

	// alpha shows the code: its folder reaches beta.
	since := lastEvent(a)
	res, err := usePair(t, a, b, pairing.Grant{Folders: []string{"from-alpha"}})
	if err != nil || !res.Already || res.SelfTrust != "trusted" {
		t.Fatalf("code of a known device: %+v, %v", res, err)
	}
	waitFor(t, "alpha's folder shared", 20*time.Second, func() bool { return shares(a, "from-alpha", b.ID()) && offered(b, "from-alpha") })
	if a.tokens.Active() {
		t.Fatal("the token is still valid after its use")
	}
	told := func(n *tnode) {
		t.Helper()
		waitFor(t, "the screen of "+n.Name()+", which shows the code, told that it was used", 20*time.Second, func() bool {
			return len(eventsSince(n, since, "device-paired")) == 1
		})
	}
	told(a)
	keep(a, b)
	keep(b, a)

	// beta shows a code, alpha adopts it with a folder.
	awaitLink(t, a, b)
	since = lastEvent(b)
	res, err = useJoin(t, b, a, pairing.Grant{Trust: "trusted", Folders: []string{"from-alpha"}})
	if err != nil || !res.Already {
		t.Fatalf("adopting a known device: %+v, %v", res, err)
	}
	if b.tokens.Active() {
		t.Fatal("the adopted device did not use its token up")
	}
	told(b)

	// And beta shows one for its own folder.
	awaitLink(t, a, b)
	if res, err = usePair(t, b, a, pairing.Grant{Folders: []string{"from-beta"}}); err != nil || !res.Already {
		t.Fatalf("code of the other device: %+v, %v", res, err)
	}
	waitFor(t, "beta's folder shared", 20*time.Second, func() bool { return shares(b, "from-beta", a.ID()) })
	keep(a, b)
	keep(b, a)
}

// TestWrongCodeBetweenKnownDevices: being paired does not make a wrong or
// expired code good, and the session is not closed for it.
func TestWrongCodeBetweenKnownDevices(t *testing.T) {
	a, b := newTestNode(t, "alpha"), newTestNode(t, "beta")
	pairAll(t, a, b)
	awaitLink(t, a, b)
	offer, err := a.CreatePairing(pairing.KindPair, pairing.Grant{})
	if err != nil {
		t.Fatal(err)
	}
	a.CancelPairing()
	s := b.session(a.ID())
	if res, err := b.UsePairing(context.Background(), offer.Payload, pairing.Grant{}); !errors.Is(err, ErrPairingRefused) {
		t.Fatalf("a cancelled code between known devices: %+v, %v", res, err)
	}
	if b.session(a.ID()) != s {
		t.Fatal("the session was closed over a wrong code")
	}
	if !a.member(b.ID()) || !b.member(a.ID()) {
		t.Fatal("a wrong code undid the pairing")
	}
}

// TestOneSideForgot: a device whose configuration was lost pairs again with
// one that still knows it, by either direction. Neither is told "already
// paired": one of them did not know the other.
func TestOneSideForgot(t *testing.T) {
	for _, dir := range []string{"pair", "join"} {
		t.Run(dir, func(t *testing.T) {
			a, b := newTestNode(t, "alpha"), newTestNode(t, "beta")
			pairAll(t, a, b)
			awaitLink(t, a, b)
			if err := a.AddFolder(config.Folder{ID: "docs", Path: a.folder}); err != nil {
				t.Fatal(err)
			}
			// beta forgets alpha, without a revocation.
			d, _ := b.Model().Device(a.ID())
			b.forgetPeer(a.ID(), d)
			var res PairResult
			var err error
			if dir == "pair" {
				res, err = usePair(t, a, b, pairing.Grant{Folders: []string{"docs"}})
			} else {
				res, err = useJoin(t, b, a, pairing.Grant{Trust: "trusted", Folders: []string{"docs"}})
			}
			if err != nil || res.Already {
				t.Fatalf("pairing again: %+v, %v", res, err)
			}
			if !b.member(a.ID()) || !a.member(b.ID()) {
				t.Fatal("not registered on both sides")
			}
			waitFor(t, "the folder of the code offered", 20*time.Second, func() bool { return shares(a, "docs", b.ID()) && offered(b, "docs") })
			awaitLink(t, a, b)
		})
	}
}

// TestPairingNeverChangesTrust: a device keeps the trust level it has here
// whatever a code grants, and both sides are told. A device known as
// untrusted would otherwise become trusted by a code meant for another one;
// a device that has the keys and the files cannot become a node by a code.
func TestPairingNeverChangesTrust(t *testing.T) {
	a, b, node := newTestNode(t, "alpha"), newTestNode(t, "beta"), newTestNode(t, "node")
	pairAll(t, a, b)
	if err := a.AddFolder(config.Folder{ID: "f", Path: a.folder}); err != nil {
		t.Fatal(err)
	}
	adoptNode(t, a, node)
	awaitLink(t, a, b)

	// A code for a trusted device, used by the node: it gets the folder
	// sealed.
	res, err := usePair(t, a, node, pairing.Grant{Trust: "trusted", Folders: []string{"f"}})
	if err != nil || res.SelfTrust != "untrusted" {
		t.Fatalf("the node used a code: %+v, %v", res, err)
	}
	waitFor(t, "the folder shared with the node", 20*time.Second, func() bool { return shares(a, "f", node.ID()) })
	if trustOfPeer(a, node.ID()) != "untrusted" || !hasProblem(a, "trust-mismatch") {
		t.Fatalf("alpha holds the node as %s; warned: %v", trustOfPeer(a, node.ID()), hasProblem(a, "trust-mismatch"))
	}
	if node.FolderKeyGeneration("f") != 0 {
		t.Fatal("the node got the key of the folder")
	}
	if a.Dismiss("trust-mismatch", "", node.ID().String()); hasProblem(a, "trust-mismatch") {
		t.Fatal("the warning cannot be dismissed")
	}

	// A code for an untrusted node, used by a trusted device: refused, and
	// still good for the node it is meant for.
	offer, err := a.CreatePairing(pairing.KindPair, pairing.Grant{Trust: "untrusted", Folders: []string{"f"}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = b.UsePairing(context.Background(), offer.Payload, pairing.Grant{})
	if err == nil || errors.Is(err, ErrPairingRefused) || !strings.Contains(err.Error(), "trusted") {
		t.Fatalf("a trusted device used a code for a node: %v", err)
	}
	if trustOfPeer(a, b.ID()) != "trusted" || shares(a, "f", b.ID()) || !hasProblem(a, "trust-mismatch") || !a.tokens.Active() {
		t.Fatalf("beta is %s, shares f: %v, warned: %v, token still valid: %v", trustOfPeer(a, b.ID()), shares(a, "f", b.ID()),
			hasProblem(a, "trust-mismatch"), a.tokens.Active())
	}
	other := newTestNode(t, "other")
	if res, err := other.UsePairing(context.Background(), offer.Payload, pairing.Grant{}); err != nil || res.SelfTrust != "untrusted" {
		t.Fatalf("the node the code is for: %+v, %v", res, err)
	}

	// Adopting with another level is refused before anything is sent.
	for _, c := range []struct {
		n     *tnode
		trust string
	}{{b, "untrusted"}, {node, "trusted"}} {
		since := lastEvent(c.n)
		if _, err := useJoin(t, c.n, a, pairing.Grant{Trust: c.trust}); err == nil || !strings.Contains(err.Error(), "remove") {
			t.Fatalf("adopting %s as %s: %v", c.n.Name(), c.trust, err)
		}
		if !c.n.tokens.Active() || len(eventsSince(c.n, since, "device-paired")) != 0 {
			t.Fatalf("the code of %s was used", c.n.Name())
		}
		c.n.CancelPairing()
	}
	if trustOfPeer(a, b.ID()) != "trusted" || trustOfPeer(a, node.ID()) != "untrusted" {
		t.Fatal("a refused adoption changed a trust level")
	}
}

// TestRestoredDevicePairedWithItsNode: a device the node knows through a
// recovery sheet alone adopts it with the node's code, and becomes an
// ordinary trusted device there; for it, the node stays untrusted.
func TestRestoredDevicePairedWithItsNode(t *testing.T) {
	a, node := newTestNode(t, "alpha"), newTestNode(t, "node")
	if err := a.AddFolder(config.Folder{ID: "f", Path: a.folder}); err != nil {
		t.Fatal(err)
	}
	adoptNode(t, a, node, "f")
	d := newTestNode(t, "delta")
	// What a recovery sheet leaves behind on each side.
	knows(t, node, d, "trusted", false)
	node.mu.Lock()
	node.restored[d.ID()] = nil
	node.mu.Unlock()
	knows(t, d, node, "untrusted", true)
	awaitLink(t, d, node)
	if !node.isRestored(d.ID()) {
		t.Fatal("not a restored device to begin with")
	}
	res, err := useJoin(t, node, d, pairing.Grant{Trust: "untrusted"})
	if err != nil || !res.Already {
		t.Fatalf("adopting the node: %+v, %v", res, err)
	}
	if node.isRestored(d.ID()) || trustOfPeer(node, d.ID()) != "trusted" || trustOfPeer(d, node.ID()) != "untrusted" {
		t.Fatalf("restored: %v; the node holds delta as %s, delta holds the node as %s", node.isRestored(d.ID()),
			trustOfPeer(node, d.ID()), trustOfPeer(d, node.ID()))
	}
}

// TestCodeUsedAgain: a device that did not get the answer presents the token
// again, and gets the same one. Nothing is granted twice, and a device removed
// since then does not come back with it.
func TestCodeUsedAgain(t *testing.T) {
	a, b := newTestNode(t, "alpha"), newTestNode(t, "beta")
	if err := a.AddFolder(config.Folder{ID: "f", Path: a.folder}); err != nil {
		t.Fatal(err)
	}
	offer, err := a.CreatePairing(pairing.KindPair, pairing.Grant{Folders: []string{"f"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.UsePairing(context.Background(), offer.Payload, pairing.Grant{}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the folder shared", 20*time.Second, func() bool { return shares(a, "f", b.ID()) })
	if err := a.UnshareFolder("f", b.ID()); err != nil {
		t.Fatal(err)
	}
	awaitLink(t, a, b)
	if res, err := b.UsePairing(context.Background(), offer.Payload, pairing.Grant{}); err != nil || !res.Already {
		t.Fatalf("the same code, by the same device: %+v, %v", res, err)
	}
	if shares(a, "f", b.ID()) {
		t.Fatal("a code used up shared a folder again")
	}
	if err := a.RemovePeer(b.ID()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the end of the session", 20*time.Second, func() bool { return !b.Model().Connected(a.ID()) })
	if res, err := b.UsePairing(context.Background(), offer.Payload, pairing.Grant{}); err == nil {
		t.Fatalf("a removed device came back with its old code: %+v", res)
	} else if errors.Is(err, ErrPairingRefused) || !strings.Contains(err.Error(), "removed from the group") {
		t.Fatalf("a removed device is not told why it is refused: %v", err)
	}
	if a.member(b.ID()) {
		t.Fatal("beta is a member again")
	}
}

// TestCodeOfOlderVersion: a creator of an older version ignores a request in
// the session of a device it knows. The pairing ends all the same, with each
// side knowing the other.
func TestCodeOfOlderVersion(t *testing.T) {
	b := newTestNode(t, "beta")
	asked := make(chan string, 10)
	id, addr := byHand(t, "old", func(c *transport.Conn) {
		c.WriteMessage(&pb.Message{Body: &pb.Message_ClusterConfig{ClusterConfig: &pb.ClusterConfig{DeviceName: "old"}}})
		for {
			m, err := c.ReadMessage()
			if err != nil {
				return
			}
			if r := m.GetPairRequest(); r != nil {
				asked <- r.DeviceName
			}
		}
	})
	payload, err := pairing.Payload{Kind: pairing.KindPair, ID: id.ID, Token: make([]byte, pairing.TokenSize), Addresses: []string{addr}}.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	// beta does not know it, although it knows beta.
	res, err := b.UsePairing(context.Background(), payload, pairing.Grant{})
	if err != nil || res.Already || !b.member(id.ID) {
		t.Fatalf("the creator knows this device, not the reverse: %+v, %v", res, err)
	}
	// Then each knows the other, with a session or without one.
	waitFor(t, "a session with the older device", 20*time.Second, func() bool { return b.session(id.ID) != nil })
	s := b.session(id.ID)
	if res, err := b.UsePairing(context.Background(), payload, pairing.Grant{}); err != nil || !res.Already || res.SelfTrust != "trusted" {
		t.Fatalf("a code between known devices: %+v, %v", res, err)
	}
	if b.session(id.ID) != s {
		t.Fatal("the session was lost over the code")
	}
	if len(asked) != 2 {
		t.Fatalf("%d requests sent", len(asked))
	}
}

// TestCodeOfOlderNode: an untrusted node of an older version still shows
// "pair" codes. The newcomer, which reads in the answer what the node is,
// does not take it for a trusted device.
func TestCodeOfOlderNode(t *testing.T) {
	a, phone := newTestNode(t, "alpha"), newTestNode(t, "phone")
	var answer *pb.PairResponse
	node, addr := byHand(t, "node", func(c *transport.Conn) {
		if m, err := c.ReadMessage(); err == nil && m.GetPairRequest() != nil {
			c.WriteMessage(&pb.Message{Body: &pb.Message_PairResponse{PairResponse: answer}})
		}
	})
	st, err := pairing.Announce(a.id, pairing.AnnounceInfo{Keys: pairing.KeysOf(node), Name: "node", Trust: pb.TrustLevel_UNTRUSTED}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	answer = &pb.PairResponse{Accepted: true, DeviceName: "node", Trust: pb.TrustLevel_TRUSTED, Statements: []*pb.SignedStatement{st.Signed}}
	payload, err := pairing.Payload{Kind: pairing.KindPair, ID: node.ID, Token: make([]byte, pairing.TokenSize), Addresses: []string{addr}}.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if res, err := phone.UsePairing(context.Background(), payload, pairing.Grant{}); err == nil || !strings.Contains(err.Error(), "join") {
		t.Fatalf("the code of a node: %+v, %v", res, err)
	}
	if phone.Model().IsKnown(node.ID) {
		t.Fatalf("the phone holds the node as %s", trustOfPeer(phone, node.ID))
	}
}

// TestAnnouncementAgainstLocalTrust: an announcement does not change the
// trust level a device has here, and one that contradicts it is reported: the
// two members would not send the same things to that device.
func TestAnnouncementAgainstLocalTrust(t *testing.T) {
	a, b, x := newTestNode(t, "alpha"), newTestNode(t, "beta"), newTestNode(t, "server")
	pairAll(t, a, b)
	knows(t, b, x, "trusted", false)
	announce := func(trust pb.TrustLevel, ahead time.Duration) {
		t.Helper()
		st, err := pairing.Announce(a.id, pairing.AnnounceInfo{Keys: pairing.KeysOf(x.id), Name: x.Name(), Trust: trust}, time.Now().Add(ahead))
		if err != nil {
			t.Fatal(err)
		}
		b.handleStatements(a.ID(), []*pb.SignedStatement{st.Signed})
	}
	announce(pb.TrustLevel_TRUSTED, time.Minute)
	if hasProblem(b, "trust-mismatch") {
		t.Fatal("an announcement with the same level is reported")
	}
	announce(pb.TrustLevel_UNTRUSTED, 2*time.Minute)
	if trustOfPeer(b, x.ID()) != "trusted" || !hasProblem(b, "trust-mismatch") {
		t.Fatalf("beta holds the server as %s; warned: %v", trustOfPeer(b, x.ID()), hasProblem(b, "trust-mismatch"))
	}

	// A node does not make an ordinary device of one it knows through a
	// recovery sheet because the group announces it as untrusted.
	b.mu.Lock()
	b.restored[x.ID()] = nil
	b.mu.Unlock()
	announce(pb.TrustLevel_UNTRUSTED, 3*time.Minute)
	if !b.isRestored(x.ID()) {
		t.Fatal("a restored device announced as untrusted became an ordinary trusted one")
	}
	announce(pb.TrustLevel_TRUSTED, 4*time.Minute)
	if b.isRestored(x.ID()) {
		t.Fatal("a restored device announced as trusted is still limited to its sheet")
	}
}

// TestCodeOfARemovedDevice: a member removed by its group shows a code to a
// newcomer, which reads the removal in the answer, signed by a member it has
// just been introduced to. The pairing fails and says so, instead of
// announcing a success with a device that is gone at once.
func TestCodeOfARemovedDevice(t *testing.T) {
	a, c, newcomer := newTestNode(t, "alpha"), newTestNode(t, "gamma"), newTestNode(t, "delta")
	pairAll(t, a, c)
	rev, err := pairing.Revoke(c.id, a.ID(), time.Now(), nil)
	if err != nil {
		t.Fatal(err)
	}
	a.handleStatements(c.ID(), []*pb.SignedStatement{rev.Signed})
	if !a.group.Revoked(a.ID()) {
		t.Fatal("alpha does not hold its own revocation")
	}
	res, err := usePair(t, a, newcomer, pairing.Grant{})
	if err == nil || !strings.Contains(err.Error(), "removed alpha") {
		t.Fatalf("the code of a removed device: %+v, %v; alpha known: %v", res, err, newcomer.Model().IsKnown(a.ID()))
	}
	if newcomer.Model().IsKnown(a.ID()) {
		t.Fatal("the removed device is known all the same")
	}
}

// TestCodeWhenTheSessionDies: the session a code is sent over ends before the
// answer, as when the creator restarts or no longer has it. The code goes
// through over a new connection, and what it grants is granted once.
func TestCodeWhenTheSessionDies(t *testing.T) {
	a, b := newTestNode(t, "alpha"), newTestNode(t, "beta")
	pairAll(t, a, b)
	awaitLink(t, a, b)
	if err := a.AddFolder(config.Folder{ID: "f", Path: a.folder}); err != nil {
		t.Fatal(err)
	}
	offer, err := a.CreatePairing(pairing.KindPair, pairing.Grant{Folders: []string{"f"}})
	if err != nil {
		t.Fatal(err)
	}
	s := b.session(a.ID())
	link := b.sessionLink(context.Background(), a.ID())
	s.Close("cut")
	if _, _, err := link.ask(&pb.PairRequest{}); !errors.Is(err, errLinkLost) {
		t.Fatalf("asking in a session that ended: %v", err)
	}
	// The node still holds that session when the code is used.
	b.mu.Lock()
	b.sessions[a.ID()] = &sessionEntry{s: s, since: time.Now()}
	b.mu.Unlock()
	if res, err := b.UsePairing(context.Background(), offer.Payload, pairing.Grant{}); err != nil || res.SelfTrust != "trusted" {
		t.Fatalf("a code used as the session ends: %+v, %v", res, err)
	}
	waitFor(t, "the folder shared", 20*time.Second, func() bool { return shares(a, "f", b.ID()) })
}
