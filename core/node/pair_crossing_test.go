package node

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hlekkr/core/identity"
	"hlekkr/core/pairing"
	"hlekkr/core/protocol/pb"
	"hlekkr/core/transport"
)

// payloadOf is the "pair" payload of a device played by the test.
func payloadOf(t *testing.T, id *identity.Identity, addr string) string {
	t.Helper()
	s, err := pairing.Payload{Kind: pairing.KindPair, ID: id.ID, Token: make([]byte, pairing.TokenSize), Addresses: []string{addr}}.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// acceptRequest answers a request as a member does.
func acceptRequest(c *transport.Conn) {
	c.WriteMessage(&pb.Message{Body: &pb.Message_PairResponse{PairResponse: &pb.PairResponse{Accepted: true, DeviceName: "creator", Trust: pb.TrustLevel_TRUSTED}}})
}

// TestCodeWhenConnectionsCross: the creator of a code still knows the device
// that uses it, calls it while it is called, and keeps its own call. The device
// then asks over that one, in whatever way the other connection ends.
func TestCodeWhenConnectionsCross(t *testing.T) {
	for name, drop := range map[string]func(c *transport.Conn){
		"without a word": func(*transport.Conn) {},
		"with a reason": func(c *transport.Conn) {
			c.WriteMessage(&pb.Message{Body: &pb.Message_Close{Close: &pb.Close{Reason: "duplicate connection"}}})
		},
		"after its first messages": func(c *transport.Conn) {
			c.WriteMessage(&pb.Message{Body: &pb.Message_ClusterConfig{ClusterConfig: &pb.ClusterConfig{DeviceName: "creator"}}})
			c.WriteMessage(&pb.Message{Body: &pb.Message_ProblemReport{ProblemReport: &pb.ProblemReport{}}})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			user := newTestNode(t, "user")
			self := make(chan *identity.Identity, 1)
			var received atomic.Int32
			id, addr := byHand(t, "creator", func(c *transport.Conn) {
				if received.Add(1) > 1 {
					return // it keeps its own call
				}
				raw, err := net.Dial("tcp", user.ListenAddrs()[0])
				if err != nil {
					t.Error(err)
					return
				}
				kept, err := transport.Connect(context.Background(), raw, transport.Options{Identity: <-self, Name: "creator"}, user.ID())
				if err != nil {
					t.Errorf("the call of the creator: %v", err)
					return
				}
				drop(c)
				c.Close()
				defer kept.Close()
				if m, err := kept.ReadMessage(); err != nil || m.GetPairRequest() == nil {
					t.Errorf("over the connection that the creator kept: %v, %v", m, err)
					return
				}
				acceptRequest(kept)
				kept.ReadMessage() // until the other side closes
			})
			self <- id
			res, err := user.UsePairing(context.Background(), payloadOf(t, id, addr), pairing.Grant{})
			if err != nil || !user.member(id.ID) {
				t.Fatalf("%+v, %v", res, err)
			}
		})
	}
}

// TestCodeWhenTheConnectionIsLost: the network drops the first connection
// before the answer. The request is made again over another one.
func TestCodeWhenTheConnectionIsLost(t *testing.T) {
	user := newTestNode(t, "user")
	var received atomic.Int32
	id, addr := byHand(t, "creator", func(c *transport.Conn) {
		if m, err := c.ReadMessage(); err != nil || m.GetPairRequest() == nil || received.Add(1) == 1 {
			return
		}
		acceptRequest(c)
	})
	if res, err := user.UsePairing(context.Background(), payloadOf(t, id, addr), pairing.Grant{}); err != nil || !user.member(id.ID) {
		t.Fatalf("%+v, %v", res, err)
	}
}

// TestRequestMadeAgain: a device that lost the connection asks again while the
// creator is still registering it. It is told what comes of that, not that its
// code is used.
func TestRequestMadeAgain(t *testing.T) {
	for kind, name := range map[pairing.Kind]string{
		pairing.KindPair: "beta",
		pairing.KindJoin: strings.Repeat("b", 2*maxPlainRequest), // as long as the description of a group
	} {
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()
			a, b := newTestNode(t, "alpha"), newTestNode(t, "beta")
			offer, err := a.CreatePairing(kind, pairing.Grant{})
			must(t, err)
			p, err := pairing.Parse(offer.Payload)
			must(t, err)
			ask := func() *transport.Conn {
				raw, err := net.Dial("tcp", a.ListenAddrs()[0])
				must(t, err)
				c, err := transport.Connect(context.Background(), raw, b.transportOptions(), a.ID())
				must(t, err)
				must(t, c.WriteMessage(&pb.Message{Body: &pb.Message_PairRequest{PairRequest: &pb.PairRequest{
					Token: p.Token, DeviceName: name, Trust: pb.TrustLevel_TRUSTED}}}))
				return c
			}
			a.cfgMu.Lock() // the configuration takes long to write
			written := sync.OnceFunc(a.cfgMu.Unlock)
			defer written()
			first := ask()
			waitFor(t, "the code taken", 20*time.Second, func() bool { return !a.tokens.Active() })
			first.Close()
			again := ask()
			defer again.Close()
			time.AfterFunc(300*time.Millisecond, written)
			again.SetReadDeadline(time.Now().Add(pairTimeout))
			m, err := again.ReadMessage()
			if err != nil || !m.GetPairResponse().GetAccepted() || !a.member(b.ID()) {
				t.Fatalf("asked again: %v, %v", m, err)
			}
			if hasEvent(a, "pairing-refused", b.ID()) {
				t.Fatal("the device that shows the code tells of a refusal")
			}
		})
	}
}

// TestWrongCodeRefusedOnce: a wrong code is told at once, and the device that
// shows the right one is warned once. An older version closes the connection
// without a word, which could also be an accident: it is asked again a few
// times.
func TestWrongCodeRefusedOnce(t *testing.T) {
	a, b := newTestNode(t, "alpha"), newTestNode(t, "beta")
	if _, err := a.CreatePairing(pairing.KindPair, pairing.Grant{}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.UsePairing(context.Background(), payloadOf(t, a.id, a.ListenAddrs()[0]), pairing.Grant{}); !errors.Is(err, ErrPairingRefused) {
		t.Fatalf("a wrong code: %v", err)
	}
	refused := 0
	past, _, cancel := a.Events().Subscribe(0)
	cancel()
	for _, e := range past {
		if e.Type == "pairing-refused" {
			refused++
		}
	}
	if refused != 1 || !a.tokens.Active() {
		t.Fatalf("%d refusals told on the device that shows the code, which still counts: %v", refused, a.tokens.Active())
	}

	var asked atomic.Int32
	id, addr := byHand(t, "old", func(c *transport.Conn) {
		if m, _ := c.ReadMessage(); m.GetPairRequest() != nil {
			asked.Add(1)
		}
	})
	if _, err := b.UsePairing(context.Background(), payloadOf(t, id, addr), pairing.Grant{}); !errors.Is(err, ErrPairingRefused) || b.Model().IsKnown(id.ID) {
		t.Fatalf("a wrong code for an older version: %v", err)
	}
	if n := asked.Load(); n > pairTries {
		t.Fatalf("asked %d times", n)
	}
}

// TestCreatorThatDoesNotAnswer: silence is not a refusal. The other device may
// have done its part.
func TestCreatorThatDoesNotAnswer(t *testing.T) {
	user := newTestNode(t, "user")
	id, addr := byHand(t, "creator", func(c *transport.Conn) {
		c.ReadMessage()
		c.ReadMessage() // until the other side closes
	})
	raw, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	c, err := transport.Connect(context.Background(), raw, user.transportOptions(), id.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, _, err := askOnConn(context.Background(), c, &pb.PairRequest{}, 200*time.Millisecond); !errors.Is(err, errNoAnswer) {
		t.Fatalf("no answer: %v", err)
	}
}

// TestPairingLeavesNothingBehind: once a code was used, whatever came of it, the
// device keeps no connection with its creator but the ordinary one, and calls
// it again.
func TestPairingLeavesNothingBehind(t *testing.T) {
	a, b := newTestNode(t, "alpha"), newTestNode(t, "beta")
	if _, err := usePair(t, a, b, pairing.Grant{}); err != nil {
		t.Fatal(err)
	}
	awaitLink(t, a, b)
	if b.redeeming(a.ID()) {
		t.Fatal("the calls of the creator are still kept for the pairing")
	}
	// A known creator that refuses is called again as before.
	b.session(a.ID()).Close("test")
	if _, err := b.UsePairing(context.Background(), payloadOf(t, a.id, a.ListenAddrs()[0]), pairing.Grant{}); !errors.Is(err, ErrPairingRefused) {
		t.Fatalf("a wrong code: %v", err)
	}
	awaitLink(t, a, b)
}
