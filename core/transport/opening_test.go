package transport

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// A device that is being stopped does not wait for a peer that goes silent
// after the TLS handshake: the context is followed to the end of the
// authentication.
func TestStopDuringAuth(t *testing.T) {
	me, other := newID(t), newID(t)
	// silent does the preamble and TLS as the other side of role, then
	// nothing more.
	silent := func(t *testing.T, raw net.Conn, role string, open func(net.Conn, *tls.Config) *tls.Conn) <-chan error {
		t.Helper()
		cfg, err := TLSConfig(other)
		if err != nil {
			t.Fatal(err)
		}
		ready := make(chan error, 1)
		go func() {
			var err error
			if role == roleAccept {
				_, err = io.ReadFull(raw, make([]byte, preambleSize))
			}
			if err == nil {
				id := other.ID
				if role == roleDial {
					id = me.ID
				}
				_, err = raw.Write(preamble(role, id, testNonce(t)))
			}
			if role == roleDial && err == nil {
				_, err = io.ReadFull(raw, make([]byte, preambleSize))
			}
			if err == nil {
				err = open(raw, cfg).Handshake()
			}
			ready <- err
		}()
		return ready
	}
	opts := Options{Identity: me, Timeout: 5 * time.Minute}
	for name, c := range map[string]struct {
		role string
		open func(net.Conn, *tls.Config) *tls.Conn
		run  func(ctx context.Context, raw net.Conn) (*Conn, error)
	}{
		"outgoing": {roleAccept, tls.Server, func(ctx context.Context, raw net.Conn) (*Conn, error) {
			return Connect(ctx, raw, opts, other.ID)
		}},
		"incoming": {roleDial, tls.Client, func(ctx context.Context, raw net.Conn) (*Conn, error) {
			return Accept(ctx, raw, opts, acceptOnly(other.ID))
		}},
	} {
		t.Run(name, func(t *testing.T) {
			mine, theirs := tcpPair(t)
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			ready := silent(t, theirs, c.role, c.open)
			done := make(chan error, 1)
			go func() {
				_, err := c.run(ctx, mine)
				done <- err
			}()
			if err := <-ready; err != nil {
				t.Fatalf("TLS with the silent peer: %v", err)
			}
			// This side may still be ending the handshake, which follows the
			// context by itself: a stop that comes too soon proves less.
			time.Sleep(300 * time.Millisecond)
			stop()
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("connected")
				}
			case <-time.After(30 * time.Second):
				t.Fatal("still waiting for the silent peer after the stop")
			}
		})
	}
}

// Names are free text, of any length and in any script: one too long for the
// Auth is cut between two characters, and what a peer sends is made fit to be
// shown.
func TestDeviceNames(t *testing.T) {
	a, b := newID(t), newID(t)
	for name, c := range map[string]struct{ sent, want string }{
		"accents, cut in a character": {"x" + strings.Repeat("é", 200), "x" + strings.Repeat("é", 127)},
		"exactly the limit":           {strings.Repeat("é", 128), strings.Repeat("é", 128)},
		"control characters":          {"lap\x1b[2Jtop\n", "lap [2Jtop"},
		"not UTF-8":                   {"caf\xe9", "caf"},
	} {
		t.Run(name, func(t *testing.T) {
			srv, cli := pair(t, Options{Identity: a, Name: c.sent}, Options{Identity: b, Name: c.sent},
				acceptOnly(b.ID), a.ID)
			if srv.err != nil || cli.err != nil {
				t.Fatalf("server: %v, client: %v", srv.err, cli.err)
			}
			for _, got := range []string{srv.conn.Peer.Name, cli.conn.Peer.Name} {
				if got != c.want || !utf8.ValidString(got) {
					t.Errorf("name %q, want %q", got, c.want)
				}
			}
		})
	}
	// A peer that does not clean its own.
	auth := validAuth(t, a, roleServer, make([]byte, ekmSize))
	auth.DeviceName = "evil\r\n\u202eeman"
	p, err := VerifyAuth(auth, a.EdPublic(), make([]byte, ekmSize), roleServer)
	if err != nil || p.Name != "evil   eman" {
		t.Errorf("name %q, %v", p.Name, err)
	}
}
