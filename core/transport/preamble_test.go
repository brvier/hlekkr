package transport

import (
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"time"
)

func testNonce(t *testing.T) []byte {
	t.Helper()
	b, err := newNonce()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// tcpPair returns both ends of a loopback TCP connection. Which end was
// accepted does not matter to the preamble: only what each side says.
func tcpPair(t *testing.T) (net.Conn, net.Conn) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	accepted := make(chan net.Conn, 1)
	go func() {
		c, _ := ln.Accept()
		accepted <- c
	}()
	d, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	a := <-accepted
	if a == nil {
		t.Fatal("accept failed")
	}
	t.Cleanup(func() { a.Close(); d.Close() })
	return a, d
}

// both runs f and g on the two ends at once.
func both(t *testing.T, f, g func(net.Conn) (*Conn, error)) (x, y result) {
	t.Helper()
	cx, cy := tcpPair(t)
	done := make(chan result, 1)
	go func() {
		c, err := f(cx)
		done <- result{c, err}
	}()
	c, err := g(cy)
	y = result{c, err}
	x = <-done
	t.Cleanup(func() {
		for _, r := range []result{x, y} {
			if r.conn != nil {
				r.conn.Close()
			}
		}
	})
	return x, y
}

func TestPreambleAcceptAndConnect(t *testing.T) {
	a, b := newID(t), newID(t)
	ctx := context.Background()
	srv, cli := both(t,
		func(c net.Conn) (*Conn, error) { return Accept(ctx, c, Options{Identity: a}, acceptOnly(b.ID)) },
		func(c net.Conn) (*Conn, error) { return Connect(ctx, c, Options{Identity: b}, a.ID) })
	if srv.err != nil || cli.err != nil {
		t.Fatalf("server %v, client %v", srv.err, cli.err)
	}
	if srv.conn.IsClient() || !cli.conn.IsClient() || srv.conn.Peer.ID != b.ID || cli.conn.Peer.ID != a.ID {
		t.Fatal("roles or peers wrong")
	}
}

// TestPreambleSimultaneousOpen: both devices dialed; they agree on one TLS
// client, whatever the nonces.
func TestPreambleSimultaneousOpen(t *testing.T) {
	a, b := newID(t), newID(t)
	ctx := context.Background()
	clients := 0
	for range 16 {
		x, y := both(t,
			func(c net.Conn) (*Conn, error) { return Connect(ctx, c, Options{Identity: a}, b.ID) },
			func(c net.Conn) (*Conn, error) { return Connect(ctx, c, Options{Identity: b}, a.ID) })
		if x.err != nil || y.err != nil {
			t.Fatalf("a %v, b %v", x.err, y.err)
		}
		if x.conn.IsClient() == y.conn.IsClient() {
			t.Fatal("both sides chose the same role")
		}
		if x.conn.Peer.ID != b.ID || y.conn.Peer.ID != a.ID {
			t.Fatal("wrong peer")
		}
		if x.conn.IsClient() {
			clients++
		}
	}
	if clients == 0 || clients == 16 {
		t.Fatalf("a was the client %d times out of 16: the nonces do not decide", clients)
	}
}

// TestPreambleOtherDevice: a device dialed under another ID sends nothing
// back, and the dialer reports no answer.
func TestPreambleOtherDevice(t *testing.T) {
	a, b, other := newID(t), newID(t), newID(t)
	ctx := context.Background()
	srv, cli := both(t,
		func(c net.Conn) (*Conn, error) { return Accept(ctx, c, Options{Identity: a}, acceptOnly(b.ID)) },
		func(c net.Conn) (*Conn, error) { return Connect(ctx, c, Options{Identity: b}, other.ID) })
	if !errors.Is(srv.err, ErrAuth) || !errors.Is(cli.err, ErrNoAnswer) {
		t.Fatalf("server %v, client %v", srv.err, cli.err)
	}

	// Raw: a preamble for another ID, or one with a wrong tag, gets no byte.
	for _, p := range [][]byte{
		preamble(roleDial, other.ID, testNonce(t)),
		preamble(roleAccept, a.ID, testNonce(t)),
		append(testNonce(t), make([]byte, preambleSize-nonceSize)...),
	} {
		x, y := tcpPair(t)
		errc := make(chan error, 1)
		go func() {
			_, err := Accept(ctx, x, Options{Identity: a, Timeout: 2 * time.Second}, acceptOnly(b.ID))
			errc <- err
		}()
		y.Write(p)
		y.SetReadDeadline(time.Now().Add(5 * time.Second))
		got, _ := io.ReadAll(y)
		if err := <-errc; err == nil || len(got) != 0 {
			t.Fatalf("server answered %d bytes (%v)", len(got), err)
		}
	}
}

// TestPreambleUnexpectedPeerAsServer: when the preamble makes the dialer
// the TLS server, it still accepts only the device it dialed. Here a third
// device answers a's call with a forged preamble that makes a the server.
func TestPreambleUnexpectedPeerAsServer(t *testing.T) {
	a, b, c := newID(t), newID(t), newID(t)
	ctx := context.Background()
	x, y := both(t,
		func(raw net.Conn) (*Conn, error) { return Connect(ctx, raw, Options{Identity: a}, b.ID) },
		func(raw net.Conn) (*Conn, error) {
			nonce := make([]byte, nonceSize)
			for i := range nonce {
				nonce[i] = 0xff // the largest nonce: c will be the client
			}
			raw.Write(preamble(roleDial, a.ID, nonce))
			if _, err := io.ReadFull(raw, make([]byte, preambleSize)); err != nil {
				return nil, err
			}
			return Client(ctx, raw, Options{Identity: c}, a.ID)
		})
	if !errors.Is(x.err, ErrUnexpectedPeer) || y.err == nil {
		t.Fatalf("a %v, c %v", x.err, y.err)
	}
}
