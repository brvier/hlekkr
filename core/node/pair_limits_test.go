package node

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/identity"
	"hlekkr/core/pairing"
	"hlekkr/core/protocol/pb"
	"hlekkr/core/transport"
)

// TestCodeWithManyAddresses: a machine with containers and virtual networks
// has more addresses than a code holds. It makes one all the same, with those
// that are the most likely to work, and the pairing goes through.
func TestCodeWithManyAddresses(t *testing.T) {
	const public = "home.example.org:22100"
	a := newTestNode(t, "alpha")
	if _, err := a.updateConfig(func(c *config.Config) error { c.Device.PublicAddress = public; return nil }); err != nil {
		t.Fatal(err)
	}
	// The address of the listener last, behind forty others.
	a.mu.Lock()
	for range 40 {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			a.mu.Unlock()
			t.Fatal(err)
		}
		a.listeners = append(a.listeners, ln)
	}
	a.mu.Unlock()
	offer, err := a.CreatePairing(pairing.KindPair, pairing.Grant{})
	if err != nil {
		t.Fatalf("no code can be made: %v", err)
	}
	p, err := pairing.Parse(offer.Payload)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Addresses) != maxDeviceAddresses || !slices.Contains(p.Addresses, public) {
		t.Fatalf("%d addresses, with the public one: %v", len(p.Addresses), slices.Contains(p.Addresses, public))
	}

	// A device with that many addresses pairs in both directions, whatever
	// the side they are on.
	b := newTestNode(t, "beta")
	if res, err := usePair(t, b, a, pairing.Grant{}); err != nil || !b.member(a.ID()) {
		t.Fatalf("a device with many addresses uses a code: %+v, %v", res, err)
	}
	c := newTestNode(t, "gamma")
	if _, err := useJoin(t, c, a, pairing.Grant{Trust: "trusted"}); err != nil {
		t.Fatalf("a device with many addresses adopts another one: %v", err)
	}
	if peer, _ := b.Config().Peer(a.ID()); peer == nil || len(peer.Addresses) != maxDeviceAddresses {
		t.Fatalf("what beta keeps: %+v", peer)
	}
}

// TestAddressRank: the first addresses of a code are the ones another device
// is the most likely to reach.
func TestAddressRank(t *testing.T) {
	want := []string{
		"home.example.org:22100", "192.168.1.20:22100", "[2001:db8::1]:22100", "100.101.102.103:22100", "[fd00::1]:22100",
		"172.17.0.1:22100", "127.0.0.1:22100",
	}
	got := slices.Clone(want)
	slices.Reverse(got)
	slices.SortStableFunc(got, func(a, b string) int { return addressRank(a) - addressRank(b) })
	// Two private ways, neither better than the other: in the order given.
	want[3], want[4] = want[4], want[3]
	if !slices.Equal(got, want) {
		t.Fatalf("order %v", got)
	}
	if addressRank("10.0.0.5:1") != addressRank("203.0.113.4:1") {
		t.Fatal("a local and a public IPv4 address are not equal")
	}
}

// slowToStop makes a folder take its time to stop, as when it is reading a
// large file, until the function returned is called.
func slowToStop(t *testing.T, n *tnode, folder string) (release func()) {
	t.Helper()
	waitFor(t, "the folder read once", 20*time.Second, func() bool {
		st, err := n.Folder(folder)
		return err == nil && !st.LastScan.IsZero()
	})
	r, err := n.runner(folder)
	if err != nil {
		t.Fatal(err)
	}
	r.disk.enter()
	release = sync.OnceFunc(r.disk.leave)
	t.Cleanup(release)
	return release
}

// TestAnswerDoesNotWaitForFolders: sharing a folder stops it and opens it
// again, which may take longer than the other device waits for the answer.
func TestAnswerDoesNotWaitForFolders(t *testing.T) {
	a, b := newTestNode(t, "alpha"), newTestNode(t, "beta")
	if err := a.AddFolder(config.Folder{ID: "f", Path: a.folder}); err != nil {
		t.Fatal(err)
	}
	release := slowToStop(t, a, "f")
	if _, err := usePair(t, a, b, pairing.Grant{Folders: []string{"f"}}); err != nil {
		t.Fatalf("pairing while the folder is busy: %v", err)
	}
	if !a.member(b.ID()) || !b.member(a.ID()) {
		t.Fatal("answered before the device was registered")
	}
	release()
	waitFor(t, "the folder shared", 20*time.Second, func() bool { return shares(a, "f", b.ID()) && offered(b, "f") })
}

// TestPairingInterrupted: a pairing whose caller gave up ends at once, and
// lets another one start; two at a time are refused, since the calls of a
// creator are expected in one place.
func TestPairingInterrupted(t *testing.T) {
	a, b := newTestNode(t, "alpha"), newTestNode(t, "beta")
	asked := make(chan bool, 1)
	id, addr := byHand(t, "silent", func(c *transport.Conn) {
		c.ReadMessage()
		asked <- true
		c.ReadMessage() // until the other side closes
	})
	silent, err := pairing.Payload{Kind: pairing.KindPair, ID: id.ID, Token: make([]byte, pairing.TokenSize), Addresses: []string{addr}}.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ended := make(chan error, 1)
	go func() {
		_, err := b.UsePairing(ctx, silent, pairing.Grant{})
		ended <- err
	}()
	<-asked
	if _, err := usePair(t, a, b, pairing.Grant{}); err == nil || !strings.Contains(err.Error(), "in progress") {
		t.Fatalf("a second pairing at the same time: %v", err)
	}
	start := time.Now()
	cancel()
	if err := <-ended; !errors.Is(err, context.Canceled) || time.Since(start) > pairTimeout/2 {
		t.Fatalf("interrupted after %v: %v", time.Since(start), err)
	}
	if _, err := usePair(t, a, b, pairing.Grant{}); err != nil {
		t.Fatal(err)
	}
}

// TestSizeOfAStrangersRequest: what an unknown device may send is small,
// unless this device waits to be adopted: the request then describes a group.
func TestSizeOfAStrangersRequest(t *testing.T) {
	a := newTestNode(t, "alpha")
	offer, err := a.CreatePairing(pairing.KindPair, pairing.Grant{})
	if err != nil {
		t.Fatal(err)
	}
	p, _ := pairing.Parse(offer.Payload)
	send := func(token []byte) identity.DeviceID {
		t.Helper()
		id, err := identity.Generate()
		if err != nil {
			t.Fatal(err)
		}
		raw, err := net.Dial("tcp", a.ListenAddrs()[0])
		if err != nil {
			t.Fatal(err)
		}
		c, err := transport.Connect(context.Background(), raw, transport.Options{Identity: id, Name: "stranger"}, a.ID())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		c.WriteMessage(&pb.Message{Body: &pb.Message_PairRequest{PairRequest: &pb.PairRequest{Token: token, DeviceName: strings.Repeat("x", 2*maxPlainRequest)}}})
		c.SetReadDeadline(time.Now().Add(10 * time.Second))
		c.ReadMessage() // until the node is done with it
		return id.ID
	}
	id := send(p.Token)
	if a.Model().IsKnown(id) || !a.tokens.Active() {
		t.Fatalf("a request of %d bytes was read: device known %v, token still valid %v", 2*maxPlainRequest, a.Model().IsKnown(id), a.tokens.Active())
	}
	if _, err := a.CreatePairing(pairing.KindJoin, pairing.Grant{}); err != nil {
		t.Fatal(err)
	}
	id = send(p.Token)
	if !a.Model().IsKnown(id) {
		t.Fatal("a request of that size is refused while this device waits to be adopted")
	}
	if name := a.deviceName(id); len(name) != maxDeviceName {
		t.Fatalf("a name of %d bytes was kept", len(name))
	}
}

// TestNoSessionWithRevokedDevice: when the configuration could not be written,
// a revoked device is still in it. This device dials it no more than it
// answers it.
func TestNoSessionWithRevokedDevice(t *testing.T) {
	a := newTestNode(t, "alpha")
	got := make(chan bool, 16)
	id, addr := byHand(t, "removed", func(c *transport.Conn) {
		_, err := c.ReadMessage()
		select {
		case got <- err == nil:
		default:
		}
	})
	if err := a.AddPeer(config.Peer{ID: id.ID.String(), Name: "removed"}); err != nil {
		t.Fatal(err)
	}
	st, err := a.group.Revoke(a.id, id.ID, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	a.group.Record(st)
	a.deviceFound(id.ID, addr)
	select {
	case sent := <-got:
		if sent {
			t.Fatal("a revoked device got an ordinary session")
		}
	case <-time.After(20 * time.Second):
		// Not dialed at all: as good.
	}
}

// TestUnreachableCreator: "nobody answers" is not "the code is wrong".
func TestUnreachableCreator(t *testing.T) {
	b := newTestNode(t, "beta")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	id, err := identity.Generate()
	if err != nil {
		t.Fatal(err)
	}
	payload, err := pairing.Payload{Kind: pairing.KindPair, ID: id.ID, Token: make([]byte, pairing.TokenSize), Addresses: []string{addr}}.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := b.UsePairing(ctx, payload, pairing.Grant{}); err == nil || errors.Is(err, ErrPairingRefused) || !strings.Contains(err.Error(), "cannot reach") {
		t.Fatalf("nobody at the address of the code: %v", err)
	}
}

// TestPairingNotWritten: when the creator cannot write its configuration, the
// device is refused, nothing remains of it, and the screen that shows the
// code is told why.
func TestPairingNotWritten(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes anywhere")
	}
	a, b := newTestNode(t, "alpha"), newTestNode(t, "beta")
	offer, err := a.CreatePairing(pairing.KindPair, pairing.Grant{})
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(a.paths.ConfigFile)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0o700)
	if _, err := b.UsePairing(context.Background(), offer.Payload, pairing.Grant{}); !errors.Is(err, ErrPairingRefused) {
		t.Fatalf("the creator cannot register the device: %v", err)
	}
	if a.Model().IsKnown(b.ID()) || b.Model().IsKnown(a.ID()) || !hasEvent(a, "pairing-refused", b.ID()) {
		t.Fatalf("alpha knows beta: %v, beta knows alpha: %v, reported: %v", a.Model().IsKnown(b.ID()), b.Model().IsKnown(a.ID()),
			hasEvent(a, "pairing-refused", b.ID()))
	}
	// Once it can write again, the same code works.
	os.Chmod(dir, 0o700)
	if _, err := b.UsePairing(context.Background(), offer.Payload, pairing.Grant{}); err != nil {
		t.Fatal(fmt.Errorf("the code was lost with the failure: %w", err))
	}
}
