package node

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/identity"
	"hlekkr/core/model"
	"hlekkr/core/pairing"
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
	if _, err := a.UsePairing(ctx, join.Payload, pairing.Grant{Trust: "untrusted", Folders: []string{"f"}}); !errors.Is(err, config.ErrUntrustedShare) {
		t.Fatalf("sharing a folder with an untrusted device: %v", err)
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

	// The untrusted device cannot revoke anyone: its revocation is
	// ignored and reported.
	waitFor(t, "gamma connected to alpha", 10*time.Second, func() bool { return c.Model().Connected(a.ID()) })
	if err := c.RevokePeer(b.ID()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "untrusted statement reported on alpha", 10*time.Second, func() bool { return hasProblem(a, "untrusted-statement") })
	if !a.Model().IsKnown(b.ID()) {
		t.Fatal("revocation by an untrusted device applied")
	}
	if a.Dismiss("untrusted-statement", "", "") != 1 || hasProblem(a, "untrusted-statement") {
		t.Fatal("dismiss")
	}
	// The same statement relayed again (each new connection carries it)
	// stays quiet once reported.
	if st := c.group.Statements(); len(st) > 0 {
		a.handleStatements(c.ID(), st)
	}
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
	if _, err := b.UsePairing(ctx, bad.String(), pairing.Grant{}); !errors.Is(err, ErrPairingRefused) {
		t.Fatalf("wrong token: %v", err)
	}
	if b.Model().IsKnown(a.ID()) || a.Model().IsKnown(b.ID()) {
		t.Fatal("registered after a refusal")
	}
	// Another device answering at the payload's address is detected before
	// the token is sent.
	spoof := p
	spoof.ID = x.ID()
	if _, err := b.UsePairing(ctx, spoof.String(), pairing.Grant{}); err == nil || !strings.Contains(err.Error(), "not the expected device") {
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
