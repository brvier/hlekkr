package transport

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"io"
	"net"
	"testing"
	"time"

	"hlekkr/core/identity"
)

// What someone who is neither device can still read (docs/CRYPTO.md §2 and
// §3): the Ed25519 key of the one that ends up as the TLS server, and nothing
// else, not even once authenticated as itself. That one is the device called,
// for whoever sends again a preamble seen on the network; it is the caller,
// for an impostor that knows its ID and replies as if both had called at the
// same moment.
func TestOnlyTheKeyIsShownToAnotherDevice(t *testing.T) {
	a, b, other := newID(t), newID(t), newID(t)
	seen := preamble(roleDial, a.ID, testNonce(t))
	for name, side := range map[string]struct {
		device *identity.Identity
		opens  func(net.Conn) (*Conn, error)
		sent   []byte
	}{
		"a preamble sent again": {a, func(raw net.Conn) (*Conn, error) {
			return Accept(context.Background(), raw, Options{Identity: a, Name: "a"}, acceptOnly(b.ID))
		}, seen},
		"the roles swapped by an impostor": {b, func(raw net.Conn) (*Conn, error) {
			known := func(identity.DeviceID) ed25519.PublicKey { return a.EdPublic() }
			return Connect(context.Background(), raw, Options{Identity: b, Name: "b", KnownKey: known}, a.ID)
		}, preamble(roleDial, b.ID, bytes.Repeat([]byte{0xff}, nonceSize))},
	} {
		t.Run(name, func(t *testing.T) {
			x, y := tcpPair(t)
			opened := make(chan error, 1)
			go func() {
				_, err := side.opens(x)
				opened <- err
			}()
			y.SetDeadline(time.Now().Add(20 * time.Second))
			if _, err := y.Write(side.sent); err != nil {
				t.Fatal(err)
			}
			if _, err := io.ReadFull(y, make([]byte, preambleSize)); err != nil {
				t.Fatal(err)
			}
			opts := Options{Identity: other, Name: "other"}
			cfg, err := TLSConfig(other)
			if err != nil {
				t.Fatal(err)
			}
			c, err := handshake(context.Background(), tls.Client(y, cfg), opts)
			if err != nil {
				t.Fatal(err)
			}
			if key := peerKey(c.tls); !bytes.Equal(key, side.device.EdPublic()) {
				t.Fatalf("certificate of another key: %x", key)
			}
			auth, err := buildAuth(opts, roleClient, c.ekm, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := c.WriteMessage(auth); err != nil {
				t.Fatal(err)
			}
			if got, _ := io.ReadAll(c.tls); len(got) != 0 {
				t.Errorf("%d bytes sent to a device that is not the expected one", len(got))
			}
			if err := <-opened; err == nil {
				t.Error("another device accepted")
			}
		})
	}
}
