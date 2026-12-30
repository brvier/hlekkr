package node

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/identity"
	"hlekkr/core/model"
	"hlekkr/core/pairing"
	"hlekkr/core/protocol/pb"
	"hlekkr/core/transport"
)

func hasProblem(n *tnode, kind string) bool {
	for _, p := range n.Status().Problems {
		if p.Kind == kind {
			return true
		}
	}
	return false
}

func trustOfPeer(n *tnode, id identity.DeviceID) string {
	d, ok := n.Model().Device(id)
	if !ok {
		return "unknown"
	}
	return d.Trust.String()
}

func offered(n *tnode, folder string) bool {
	return slices.ContainsFunc(n.Status().Offered, func(o model.OfferedFolder) bool { return o.ID == folder })
}

// TestPairingBothDirections pairs b with a (QR shown by a), then c with a in
// the reverse direction (c has no screen: a adopts it), and checks that the
// group converges through signed announcements.
func TestPairingBothDirections(t *testing.T) {
	ctx := context.Background()
	a, b, c := newTestNode(t, "alpha"), newTestNode(t, "beta"), newTestNode(t, "gamma")
	if err := a.AddFolder(config.Folder{ID: "f", Path: a.folder}); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(a.folder, "hello.txt"), []byte("hello"), 0o644)

	// a shows a code, b scans it.
	offer, err := a.CreatePairing(pairing.KindPair, pairing.Grant{Folders: []string{"f"}})
	if err != nil {
		t.Fatal(err)
	}
	res, err := b.UsePairing(ctx, offer.Payload, pairing.Grant{})
	if err != nil {
		t.Fatal(err)
	}
	if res.SelfTrust != "trusted" || trustOfPeer(a, b.ID()) != "trusted" || trustOfPeer(b, a.ID()) != "trusted" {
		t.Fatalf("pair: %+v, a sees b %s, b sees a %s", res, trustOfPeer(a, b.ID()), trustOfPeer(b, a.ID()))
	}
	if _, err := b.UsePairing(ctx, offer.Payload, pairing.Grant{}); err != nil {
		t.Fatalf("second use by the same, now known, device: %v", err)
	}
	// The granted folder is proposed to b, which accepts it without
	// naming any device, and receives a's key and files.
	waitFor(t, "folder offered to beta", 10*time.Second, func() bool { return offered(b, "f") })
	if err := b.AddFolder(config.Folder{ID: "f", Path: b.folder}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "file on beta", 20*time.Second, func() bool { return readFile(filepath.Join(b.folder, "hello.txt")) == "hello" })
	waitFor(t, "folder key on beta", 10*time.Second, func() bool { return b.FolderKeyGeneration("f") == 1 })
	ka, _ := a.keysFor(b.ID(), "f")
	kb, _ := b.keysFor(a.ID(), "f")
	if len(ka) != 1 || len(kb) != 1 || string(ka[0].Key) != string(kb[0].Key) {
		t.Fatal("folder keys differ")
	}

	// c has no screen: it shows a join string, a adopts it as untrusted.
	join, err := c.CreatePairing(pairing.KindJoin, pairing.Grant{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.UsePairing(ctx, join.Payload, pairing.Grant{Trust: "untrusted"}); err != nil {
		t.Fatal(err)
	}
	if trustOfPeer(a, c.ID()) != "untrusted" || trustOfPeer(c, a.ID()) != "trusted" {
		t.Fatalf("join: a sees c %s, c sees a %s", trustOfPeer(a, c.ID()), trustOfPeer(c, a.ID()))
	}
	// b learns c from a's announcement, c learns b from the statements a
	// sent while adopting it.
	waitFor(t, "beta learns gamma", 10*time.Second, func() bool { return trustOfPeer(b, c.ID()) == "untrusted" })
	waitFor(t, "gamma learns beta", 10*time.Second, func() bool { return trustOfPeer(c, b.ID()) == "trusted" })
	if p, _ := b.Config().Peer(c.ID()); p == nil || p.IntroducedBy != a.ID().String() {
		t.Fatalf("introduced by: %+v", p)
	}
	if c.FolderKeyGeneration("f") != 0 {
		t.Fatal("untrusted device got a folder key")
	}

	// The untrusted device cannot revoke anyone: it says so, and a
	// revocation that it signs nevertheless is ignored and reported.
	waitFor(t, "gamma connected to alpha", 10*time.Second, func() bool { return c.Model().Connected(a.ID()) })
	if err := c.RevokePeer(b.ID()); err == nil || !c.Model().IsKnown(b.ID()) {
		t.Fatalf("an untrusted device removed another one: %v", err)
	}
	forged, err := pairing.Revoke(c.id, b.ID(), time.Now(), nil)
	if err != nil {
		t.Fatal(err)
	}
	c.relay(forged, identity.DeviceID{})
	waitFor(t, "untrusted statement reported on alpha", 10*time.Second, func() bool { return hasProblem(a, "untrusted-statement") })
	if !a.Model().IsKnown(b.ID()) {
		t.Fatal("revocation by an untrusted device applied")
	}
	if a.Dismiss("untrusted-statement", "", "") != 1 || hasProblem(a, "untrusted-statement") {
		t.Fatal("dismiss")
	}
	// The same statement relayed again (each new connection carries it)
	// stays quiet once reported.
	a.handleStatements(c.ID(), append(c.group.Statements(), forged.Signed))
	if hasProblem(a, "untrusted-statement") {
		t.Fatal("dismissed statement reported again")
	}

	// a revokes c: b applies it.
	if err := a.RevokePeer(c.ID()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "beta drops gamma", 10*time.Second, func() bool { return !b.Model().IsKnown(c.ID()) })
	if !a.group.Revoked(c.ID()) || !b.group.Revoked(c.ID()) {
		t.Fatal("not recorded as revoked")
	}
}

// hasEvent reports whether n published an event of a type about a device.
func hasEvent(n *tnode, typ string, device identity.DeviceID) bool {
	past, _, cancel := n.Events().Subscribe(0)
	cancel()
	for _, ev := range past {
		if ev.Type == typ && ev.Device == device.String() {
			return true
		}
	}
	return false
}

// pairAll pairs each of the others with a, as trusted devices.
func pairAll(t *testing.T, a *tnode, others ...*tnode) {
	t.Helper()
	for _, n := range others {
		offer, err := a.CreatePairing(pairing.KindPair, pairing.Grant{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := n.UsePairing(context.Background(), offer.Payload, pairing.Grant{}); err != nil {
			t.Fatal(err)
		}
	}
}

// TestRevocationSurvivesPostdatedAnnouncement: a trusted device that was
// compromised announces itself, to everyone, with a date as far ahead as
// allowed. Its revocation is still accepted by the other members, although
// the revoker holds that announcement, and only a new pairing brings the
// device back (docs/CRYPTO.md §4).
func TestRevocationSurvivesPostdatedAnnouncement(t *testing.T) {
	ctx := context.Background()
	a, b, c := newTestNode(t, "alpha"), newTestNode(t, "beta"), newTestNode(t, "gamma")
	pairAll(t, a, b, c)
	waitFor(t, "beta learns gamma", 10*time.Second, func() bool { return trustOfPeer(b, c.ID()) == "trusted" })

	announceBy := func(issuer *tnode, ahead time.Duration) *pairing.Statement {
		st, err := pairing.Announce(issuer.id, pairing.AnnounceInfo{Keys: pairing.KeysOf(c.id), Name: "gamma",
			Trust: pb.TrustLevel_TRUSTED}, time.Now().Add(ahead))
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	// Beyond the tolerance: not even recorded. Within it: recorded by
	// both, the device that will revoke included.
	far, near := announceBy(c, 30*24*time.Hour), announceBy(c, pairing.MaxClockSkew-time.Minute)
	for _, n := range []*tnode{a, b} {
		n.handleStatements(c.ID(), []*pb.SignedStatement{far.Signed, near.Signed})
		if st := n.group.Announcement(c.ID()); st == nil || st.Hash != near.Hash {
			t.Fatalf("recorded announcement of gamma on %s: %+v", n.Name(), st)
		}
	}

	if err := a.RevokePeer(c.ID()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "beta drops gamma", 10*time.Second, func() bool { return !b.Model().IsKnown(c.ID()) })
	if !b.group.Revoked(c.ID()) {
		t.Fatal("not recorded as revoked on beta")
	}
	// Announced again by itself, or by a member that names no revocation
	// and dates its announcement ahead, gamma does not come back.
	for _, st := range []*pairing.Statement{near, announceBy(c, pairing.MaxClockSkew-time.Second), announceBy(a, pairing.MaxClockSkew-time.Second)} {
		b.handleStatements(a.ID(), []*pb.SignedStatement{st.Signed})
		if b.Model().IsKnown(c.ID()) || !b.group.Revoked(c.ID()) {
			t.Fatalf("an announcement by %s reintroduced the revoked device", st.Issuer.Short())
		}
	}

	// A new pairing on alpha does, at once, although the announcement beta
	// holds is dated a day ahead: its announcement names the revocation.
	join, err := c.CreatePairing(pairing.KindJoin, pairing.Grant{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.UsePairing(ctx, join.Payload, pairing.Grant{Trust: "trusted"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "beta learns gamma again", 10*time.Second, func() bool { return trustOfPeer(b, c.ID()) == "trusted" })
	if a.group.Revoked(c.ID()) || b.group.Revoked(c.ID()) {
		t.Fatal("still revoked after the new pairing")
	}
}

// TestRevokedIssuer: what a device revoked or introduced stands when it is
// revoked itself, also for a device that joins afterwards
// (docs/CRYPTO.md §4).
func TestRevokedIssuer(t *testing.T) {
	a, b, c, x, d := newTestNode(t, "alpha"), newTestNode(t, "beta"), newTestNode(t, "gamma"), newTestNode(t, "xi"), newTestNode(t, "delta")
	pairAll(t, a, b, c, x)
	// gamma introduces delta, and revokes xi.
	pairAll(t, c, d)
	everyone := []*tnode{a, b, c, x, d}
	waitFor(t, "everyone knows everyone", 20*time.Second, func() bool {
		for _, n := range everyone {
			for _, o := range everyone {
				if n != o && !n.Model().IsKnown(o.ID()) {
					return false
				}
			}
		}
		return true
	})
	if p, _ := a.Config().Peer(d.ID()); p == nil || p.IntroducedBy != c.ID().String() {
		t.Fatalf("delta on alpha: %+v", p)
	}
	oldX, oldD := a.group.Announcement(x.ID()), a.group.Announcement(d.ID())
	if err := c.RevokePeer(x.ID()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "xi dropped", 10*time.Second, func() bool { return !a.Model().IsKnown(x.ID()) && !b.Model().IsKnown(x.ID()) })
	var byGamma *pb.SignedStatement
	for _, ss := range a.group.Statements() {
		if st, err := pairing.Decode(ss); err == nil && !st.IsAnnounce() && st.Issuer == c.ID() {
			byGamma = ss
		}
	}
	if byGamma == nil {
		t.Fatal("gamma's revocation of xi is not recorded on alpha")
	}

	// alpha revokes gamma: xi stays revoked, delta stays a member.
	if err := a.RevokePeer(c.ID()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "gamma dropped", 10*time.Second, func() bool { return !b.Model().IsKnown(c.ID()) && !d.Model().IsKnown(c.ID()) })
	for _, n := range []*tnode{a, b, d} {
		// Nothing gamma signed describes a member any more, and none of
		// its revocations is left: only its announcements of revoked
		// devices, which nobody makes again.
		waitFor(t, "state settled on "+n.Name(), 10*time.Second, func() bool {
			for _, ss := range n.group.Statements() {
				if st, _ := pairing.Decode(ss); st.Issuer == c.ID() && (!st.IsAnnounce() || !n.group.Revoked(st.Subject)) {
					return false
				}
			}
			return n.group.Revoked(x.ID()) && n.group.Revoked(c.ID())
		})
		if !n.Model().IsKnown(d.ID()) && n != d {
			t.Fatalf("%s dropped delta", n.Name())
		}
	}

	// A newcomer learns the members, delta included, and neither gamma nor
	// xi, whatever old statements it is shown.
	n := newTestNode(t, "nu")
	pairAll(t, a, n)
	waitFor(t, "newcomer learns beta and delta", 10*time.Second, func() bool {
		return n.Model().IsKnown(b.ID()) && n.Model().IsKnown(d.ID())
	})
	n.handleStatements(b.ID(), []*pb.SignedStatement{oldX.Signed, oldD.Signed, byGamma})
	n.handleStatements(b.ID(), a.group.Statements())
	if n.Model().IsKnown(x.ID()) || n.Model().IsKnown(c.ID()) || !n.group.Revoked(x.ID()) || !n.group.Revoked(c.ID()) {
		t.Fatal("a revoked device is known to the newcomer")
	}
	if hasEvent(n, "device-introduced", x.ID()) || hasEvent(n, "device-introduced", c.ID()) {
		t.Fatal("a revoked device was added to the newcomer, if only for a moment")
	}
}

func TestCheckGrantRejectsInvalidTrust(t *testing.T) {
	n := newTestNode(t, "alpha")
	if err := n.checkGrant(model.Trust(99), nil); err == nil {
		t.Fatal("invalid trust level accepted")
	}
}

func TestAcceptPeerRejectsRevokedKnownDevice(t *testing.T) {
	a, b := newTestNode(t, "alpha"), newTestNode(t, "beta")
	knows(t, a, b, "", false)
	if !a.Model().IsKnown(b.ID()) {
		t.Fatal("test peer is not known")
	}
	st, err := a.group.Revoke(a.id, b.ID(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	a.group.Record(st)
	if !a.group.Revoked(b.ID()) {
		t.Fatal("test peer was not marked revoked")
	}
	a.letHear(b.ID()) // the only call that is let in, to hear it
	if err := a.acceptPeer(transport.Peer{ID: b.ID(), Name: b.Name()}); err == nil {
		t.Fatal("a known peer marked revoked was accepted")
	}
}

func TestRevokedPeerCannotConnect(t *testing.T) {
	a, b := newTestNode(t, "alpha"), newTestNode(t, "beta")
	knows(t, a, b, "", false)
	st, err := a.group.Revoke(a.id, b.ID(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	a.group.Record(st)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	connect := func() (*transport.Conn, error) {
		raw, err := net.Dial("tcp", a.ListenAddrs()[0])
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { raw.Close() })
		return transport.Connect(ctx, raw, transport.Options{Identity: b.id, Name: b.Name()}, a.ID())
	}
	// The configuration still has it: it is told that it was removed, and gets
	// no session.
	c, err := connect()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	var got []string
	for closed := false; !closed; {
		m, err := c.ReadMessage()
		if err != nil {
			t.Fatalf("after %q: %v", got, err)
		}
		got, closed = append(got, fmt.Sprintf("%T", m.Body)), m.GetClose() != nil
	}
	if want := []string{"*pb.Message_DeviceRevoke", "*pb.Message_Close"}; !slices.Equal(got, want) {
		t.Fatalf("a revoked peer gets %q, want %q", got, want)
	}
	if a.session(b.ID()) != nil || a.Model().Connected(b.ID()) {
		t.Fatal("a revoked peer has a session")
	}
	if c, err := connect(); !errors.Is(err, transport.ErrRejected) {
		if c != nil {
			c.Close()
		}
		t.Fatalf("revoked peer connection error = %v, want transport.ErrRejected", err)
	}
}

// TestBatchEffectsAfterFixedPoint: a device that one batch announces and
// revokes is never added, also when the revoker is introduced by the same
// batch, and a device of the configuration that the registry holds revoked
// is removed at startup (docs/CRYPTO.md §4).
func TestBatchEffectsAfterFixedPoint(t *testing.T) {
	a, n := newTestNode(t, "alpha"), newTestNode(t, "nu")
	pairAll(t, a, n)
	b, x := newTestNode(t, "beta"), newTestNode(t, "xi")
	now := time.Now()
	announce := func(issuer, subject *tnode) *pb.SignedStatement {
		st, err := pairing.Announce(issuer.id, pairing.AnnounceInfo{Keys: pairing.KeysOf(subject.id), Name: subject.Name(),
			Trust: pb.TrustLevel_TRUSTED}, now)
		if err != nil {
			t.Fatal(err)
		}
		return st.Signed
	}
	rev, err := pairing.Revoke(b.id, x.ID(), now, nil)
	if err != nil {
		t.Fatal(err)
	}
	n.handleStatements(a.ID(), []*pb.SignedStatement{announce(a, x), rev.Signed, announce(a, b)})
	if !n.Model().IsKnown(b.ID()) || n.Model().IsKnown(x.ID()) || !n.group.Revoked(x.ID()) {
		t.Fatalf("beta known=%v, xi known=%v revoked=%v", n.Model().IsKnown(b.ID()), n.Model().IsKnown(x.ID()), n.group.Revoked(x.ID()))
	}
	if hasEvent(n, "device-introduced", x.ID()) {
		t.Fatal("xi was added for the time of the batch")
	}

	// The registry holds beta revoked while the configuration still has it.
	st, err := n.group.Revoke(n.id, b.ID(), now)
	if err != nil {
		t.Fatal(err)
	}
	n.group.Record(st)
	n.followRegistry()
	if n.Model().IsKnown(b.ID()) {
		t.Fatal("a device the registry holds revoked stays in the configuration")
	}
}

// TestPairingSessionsBounded: while a token is valid anyone who knows the
// device's ID may open a pairing session. Few wait for their request at a
// time and not for long, an oversized request ends one, and none of that
// keeps the device that holds the token out (docs/CRYPTO.md §5).
func TestPairingSessionsBounded(t *testing.T) {
	ctx := context.Background()
	a := newTestNodeWith(t, "alpha", func(o *Options) {
		o.Limiter = &transport.Limiter{Burst: 100, Every: time.Millisecond, PerSource: 64, Total: 64}
	})
	offer, err := a.CreatePairing(pairing.KindPair, pairing.Grant{})
	if err != nil {
		t.Fatal(err)
	}
	p, _ := pairing.Parse(offer.Payload)
	// The strangers come together: each one is let in for 5 s only.
	strangers := func(count int) []*transport.Conn {
		t.Helper()
		conns, errs := make([]*transport.Conn, count), make([]error, count)
		var wg sync.WaitGroup
		for i := range count {
			id, err := identity.Generate()
			if err != nil {
				t.Fatal(err)
			}
			wg.Go(func() {
				raw, err := net.Dial("tcp", a.ListenAddrs()[0])
				if err == nil {
					conns[i], err = transport.Connect(ctx, raw, transport.Options{Identity: id, Name: "stranger"}, a.ID())
				}
				errs[i] = err
			})
		}
		wg.Wait()
		if err := errors.Join(errs...); err != nil {
			t.Fatal(err)
		}
		for _, c := range conns {
			t.Cleanup(func() { c.Close() })
		}
		return conns
	}
	closed := func(c *transport.Conn, within time.Duration) bool {
		c.SetReadDeadline(time.Now().Add(within))
		_, err := c.ReadMessage()
		var ne net.Error
		return err != nil && !(errors.As(err, &ne) && ne.Timeout())
	}
	waiting := func() int {
		a.mu.Lock()
		defer a.mu.Unlock()
		return len(a.pairWaiting)
	}
	// With one more, the one that waited longest gives way, the others stay.
	// Tried again when the machine was so slow that they had to leave anyway.
	var held []*transport.Conn
	waitFor(t, "one more than every pairing session", 3*time.Minute, func() bool {
		start := time.Now()
		inTime := func() bool { return time.Since(start) < pairRequestTimeout }
		reach := func(count int) {
			for waiting() != count && inTime() {
				time.Sleep(10 * time.Millisecond)
			}
		}
		held = strangers(1)
		reach(1)
		held = append(held, strangers(maxPairSessions-1)...)
		reach(maxPairSessions)
		held = append(held, strangers(1)...)
		pushed, left := closed(held[0], pairRequestTimeout), waiting()
		if inTime() {
			if !pushed || left != maxPairSessions {
				t.Fatalf("a further session did not push the oldest out: %d waiting", left)
			}
			return true
		}
		for _, c := range held {
			c.Close()
		}
		waitFor(t, "no pairing session open", time.Minute, func() bool { return waiting() == 0 })
		return false
	})
	// A request larger than a group description: the session ends, and the
	// right token inside it is not used up.
	big := &pb.PairRequest{Token: p.Token, DeviceName: "stranger", Addresses: []string{string(make([]byte, maxPairRequest))}}
	if err := held[1].WriteMessage(&pb.Message{Body: &pb.Message_PairRequest{PairRequest: big}}); err != nil {
		t.Logf("oversized request: %v", err) // the node may close while it is written
	}
	if !closed(held[1], 5*time.Second) {
		t.Fatal("an oversized pairing request was read")
	}
	if a.Model().IsKnown(held[1].Peer.ID) {
		t.Fatal("oversized request: the device was paired")
	}
	// The device that holds the token pairs while the strangers wait.
	b := newTestNode(t, "beta")
	if _, err := b.UsePairing(ctx, offer.Payload, pairing.Grant{}); err != nil {
		t.Fatalf("pairing while strangers hold the sessions: %v", err)
	}
	// And the strangers do not wait for long.
	if !closed(held[len(held)-1], pairRequestTimeout+3*time.Second) {
		t.Fatal("a silent pairing session stayed open")
	}
	waitFor(t, "pairing sessions closed", 10*time.Second, func() bool { return waiting() == 0 })
}

func TestPairingRefusals(t *testing.T) {
	ctx := context.Background()
	a, b, x := newTestNode(t, "alpha"), newTestNode(t, "beta"), newTestNode(t, "other")
	offer, err := a.CreatePairing(pairing.KindPair, pairing.Grant{})
	if err != nil {
		t.Fatal(err)
	}
	p, _ := pairing.Parse(offer.Payload)

	// Wrong token: refused, the right one stays valid.
	bad := p
	bad.Token = make([]byte, pairing.TokenSize)
	badText, err := bad.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.UsePairing(ctx, badText, pairing.Grant{}); !errors.Is(err, ErrPairingRefused) {
		t.Fatalf("wrong token: %v", err)
	}
	if b.Model().IsKnown(a.ID()) || a.Model().IsKnown(b.ID()) {
		t.Fatal("registered after a refusal")
	}
	// Another device answering at the payload's address does not answer the
	// preamble (it is for another ID): the token is never sent.
	spoof := p
	spoof.ID = x.ID()
	spoofText, err := spoof.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	sctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	_, err = b.UsePairing(sctx, spoofText, pairing.Grant{})
	cancel()
	if !errors.Is(err, transport.ErrNoAnswer) {
		t.Fatalf("wrong identity: %v", err)
	}
	// The real token works once.
	if _, err := b.UsePairing(ctx, offer.Payload, pairing.Grant{}); err != nil {
		t.Fatal(err)
	}
	if _, err := x.UsePairing(ctx, offer.Payload, pairing.Grant{}); !errors.Is(err, ErrPairingRefused) {
		t.Fatalf("token used twice: %v", err)
	}
	// Expired (cancelled) tokens: unknown devices are rejected again before
	// the server says anything.
	offer2, _ := a.CreatePairing(pairing.KindPair, pairing.Grant{})
	a.CancelPairing()
	if _, err := x.UsePairing(ctx, offer2.Payload, pairing.Grant{}); !errors.Is(err, ErrPairingRefused) {
		t.Fatalf("cancelled token: %v", err)
	}
	if x.Model().IsKnown(a.ID()) {
		t.Fatal("x registered a")
	}
}

// TestRevokedTrustedDeviceNeedsKeyRotation: revoking a trusted device that
// knew a folder key puts the folder in warning until a new generation exists,
// on every member.
func TestRevokedTrustedDeviceNeedsKeyRotation(t *testing.T) {
	a, b, d := newTestNode(t, "alpha"), newTestNode(t, "beta"), newTestNode(t, "delta")
	link(t, a, b)
	link3 := func(x, y *tnode) {
		for _, p := range [][2]*tnode{{x, y}, {y, x}} {
			if err := p[0].AddPeer(config.Peer{ID: p[1].ID().String(), Name: p[1].Name(), Addresses: p[1].ListenAddrs()}); err != nil {
				t.Fatal(err)
			}
			if err := p[0].ShareFolder("f", p[1].ID()); err != nil {
				t.Fatal(err)
			}
		}
	}
	d.AddFolder(config.Folder{ID: "f", Path: d.folder})
	link3(a, d)
	waitFor(t, "keys converge", 20*time.Second, func() bool {
		return a.FolderKeyGeneration("f") == 1 && b.FolderKeyGeneration("f") == 1 && d.FolderKeyGeneration("f") == 1
	})
	waitFor(t, "beta learns delta", 10*time.Second, func() bool { return b.Model().IsKnown(d.ID()) })
	if err := b.ShareFolder("f", d.ID()); err != nil {
		t.Fatal(err)
	}
	if err := a.RevokePeer(d.ID()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "rotation needed on both", 10*time.Second, func() bool {
		return hasProblem(a, "key-rotation-needed") && hasProblem(b, "key-rotation-needed")
	})
	gen, err := a.RotateKey("f")
	if err != nil || gen != 2 {
		t.Fatalf("rotate: %d %v", gen, err)
	}
	waitFor(t, "new generation settles both", 10*time.Second, func() bool {
		return !hasProblem(a, "key-rotation-needed") && !hasProblem(b, "key-rotation-needed") && b.FolderKeyGeneration("f") == 2
	})
	if d.FolderKeyGeneration("f") != 1 {
		t.Fatal("the revoked device got the new key")
	}
}
