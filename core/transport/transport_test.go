package transport

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"math/big"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/identity"
	"hlekkr/core/protocol"
	"hlekkr/core/protocol/pb"
)

func newID(t testing.TB) *identity.Identity {
	t.Helper()
	id, err := identity.Generate()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

type result struct {
	conn *Conn
	err  error
}

// pair runs Server and Client over a loopback TCP connection.
func pair(t *testing.T, srvOpts, cliOpts Options, accept AcceptFunc, expect identity.DeviceID) (srv, cli result) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	done := make(chan result, 1)
	go func() {
		raw, err := ln.Accept()
		if err != nil {
			done <- result{err: err}
			return
		}
		c, err := Server(context.Background(), raw, srvOpts, accept)
		done <- result{c, err}
	}()
	raw, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	c, err := Client(context.Background(), raw, cliOpts, expect)
	cli = result{c, err}
	srv = <-done
	t.Cleanup(func() {
		for _, r := range []result{srv, cli} {
			if r.conn != nil {
				r.conn.Close()
			}
		}
	})
	return srv, cli
}

func acceptOnly(ids ...identity.DeviceID) AcceptFunc {
	return func(p Peer) error {
		for _, id := range ids {
			if p.ID == id {
				return nil
			}
		}
		return errors.New("unknown device")
	}
}

func TestMutualAuthentication(t *testing.T) {
	a, b := newID(t), newID(t)
	srv, cli := pair(t, Options{Identity: a, Name: "alpha"}, Options{Identity: b, Name: "beta"}, acceptOnly(b.ID), a.ID)
	if srv.err != nil || cli.err != nil {
		t.Fatalf("server: %v, client: %v", srv.err, cli.err)
	}
	if srv.conn.Peer.ID != b.ID || srv.conn.Peer.Name != "beta" {
		t.Fatalf("server sees %s %q", srv.conn.Peer.ID.Short(), srv.conn.Peer.Name)
	}
	if cli.conn.Peer.ID != a.ID || cli.conn.Peer.Name != "alpha" {
		t.Fatalf("client sees %s %q", cli.conn.Peer.ID.Short(), cli.conn.Peer.Name)
	}
	if cli.conn.Peer.Protocol != protocol.Version {
		t.Fatalf("negotiated %d", cli.conn.Peer.Protocol)
	}
	// Application messages flow both ways.
	go cli.conn.WriteMessage(&pb.Message{Body: &pb.Message_Ping{Ping: &pb.Ping{}}})
	m, err := srv.conn.ReadMessage()
	if err != nil || m.GetPing() == nil {
		t.Fatalf("read: %v %v", m, err)
	}
}

// classicalServer accepts a TLS 1.3 handshake offering only X25519.
func TestClassicalOnlyRefused(t *testing.T) {
	a, b := newID(t), newID(t)
	classical := func(id *identity.Identity) *tls.Config {
		cfg, err := TLSConfig(id)
		if err != nil {
			t.Fatal(err)
		}
		cfg.CurvePreferences = []tls.CurveID{tls.X25519}
		return cfg
	}
	t.Run("classical client", func(t *testing.T) {
		ln, _ := net.Listen("tcp", "127.0.0.1:0")
		defer ln.Close()
		errc := make(chan error, 1)
		go func() {
			raw, _ := ln.Accept()
			_, err := Server(context.Background(), raw, Options{Identity: a}, acceptOnly(b.ID))
			errc <- err
		}()
		raw, _ := net.Dial("tcp", ln.Addr().String())
		tc := tls.Client(raw, classical(b))
		herr := tc.Handshake()
		tc.Close()
		if err := <-errc; err == nil {
			t.Fatal("server accepted a client without the hybrid group")
		}
		if herr == nil {
			t.Fatal("client handshake succeeded")
		}
	})
	t.Run("classical server", func(t *testing.T) {
		ln, _ := net.Listen("tcp", "127.0.0.1:0")
		defer ln.Close()
		go func() {
			raw, _ := ln.Accept()
			tc := tls.Server(raw, classical(a))
			tc.Handshake()
			tc.Close()
		}()
		raw, _ := net.Dial("tcp", ln.Addr().String())
		if _, err := Client(context.Background(), raw, Options{Identity: b}, a.ID); err == nil {
			t.Fatal("client accepted a server without the hybrid group")
		}
	})
}

// countingConn counts bytes the server writes after the TLS handshake.
type countingConn struct {
	net.Conn
	written atomic.Int64
}

func (c *countingConn) Write(p []byte) (int, error) {
	c.written.Add(int64(len(p)))
	return c.Conn.Write(p)
}

func TestUnknownDeviceRejectedBeforeAnyMessage(t *testing.T) {
	a, b, stranger := newID(t), newID(t), newID(t)
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	defer ln.Close()
	var afterHandshake int64
	var seen identity.DeviceID
	errc := make(chan error, 1)
	var cc *countingConn
	go func() {
		raw, _ := ln.Accept()
		cc = &countingConn{Conn: raw}
		_, err := Server(context.Background(), cc, Options{Identity: a}, func(p Peer) error {
			seen = p.ID
			afterHandshake = cc.written.Load()
			return acceptOnly(b.ID)(p)
		})
		errc <- err
	}()
	raw, _ := net.Dial("tcp", ln.Addr().String())
	_, err := Client(context.Background(), raw, Options{Identity: stranger}, a.ID)
	serr := <-errc
	if !errors.Is(serr, ErrRejected) {
		t.Fatalf("server error = %v, want ErrRejected", serr)
	}
	if !errors.Is(err, ErrRejected) {
		t.Fatalf("client error = %v, want ErrRejected", err)
	}
	if seen != stranger.ID {
		t.Fatal("accept was not given the verified identity")
	}
	// After rejection the server only sent the TLS close alert (a few dozen
	// bytes), never its Auth (more than 5 KB).
	if extra := cc.written.Load() - afterHandshake; extra > 100 {
		t.Fatalf("server wrote %d bytes after rejecting", extra)
	}
}

func TestWrongServerIdentity(t *testing.T) {
	a, b, other := newID(t), newID(t), newID(t)
	_, cli := pair(t, Options{Identity: a}, Options{Identity: b}, acceptOnly(b.ID), other.ID)
	if !errors.Is(cli.err, ErrUnexpectedPeer) {
		t.Fatalf("client error = %v, want ErrUnexpectedPeer", cli.err)
	}
}

// A device that answers in place of a known one reads nothing about the
// caller: the client sends its Auth only to the key it knows
// (docs/CRYPTO.md §3).
func TestClientAuthOnlyToKnownKey(t *testing.T) {
	real, fake, me := newID(t), newID(t), newID(t)
	var seen atomic.Int32
	spy := func(Peer) error {
		seen.Add(1)
		return nil
	}
	known := func(id identity.DeviceID) ed25519.PublicKey {
		if id == real.ID {
			return ed25519.PublicKey(real.EdPublic())
		}
		return nil
	}
	srv, cli := pair(t, Options{Identity: fake}, Options{Identity: me, Name: "my laptop", KnownKey: known}, spy, real.ID)
	if !errors.Is(cli.err, ErrUnexpectedPeer) || srv.err == nil {
		t.Fatalf("impostor: client %v, server %v", cli.err, srv.err)
	}
	if seen.Load() != 0 {
		t.Fatal("the impostor read the client's Auth")
	}
	// First contact: no key is known yet, the Auth is sent and the server
	// then fails the identity check (accepted leak).
	srv, cli = pair(t, Options{Identity: fake}, Options{Identity: me, Name: "my laptop"}, spy, real.ID)
	if !errors.Is(cli.err, ErrUnexpectedPeer) || seen.Load() != 1 {
		t.Fatalf("first contact: client %v, server %v, Auth read %d times", cli.err, srv.err, seen.Load())
	}
	// The known device itself is reached as before.
	srv, cli = pair(t, Options{Identity: real}, Options{Identity: me, KnownKey: known}, acceptOnly(me.ID), real.ID)
	if cli.err != nil || srv.err != nil {
		t.Fatalf("known device: client %v, server %v", cli.err, srv.err)
	}
}

func TestIncompatibleVersion(t *testing.T) {
	a, b := newID(t), newID(t)
	srv, cli := pair(t, Options{Identity: a, ProtocolMin: 2, ProtocolMax: 3}, Options{Identity: b, ProtocolMin: 1, ProtocolMax: 1}, acceptOnly(b.ID), a.ID)
	for _, r := range []result{srv, cli} {
		var ie *IncompatibleError
		if !errors.As(r.err, &ie) {
			t.Fatalf("error = %v, want IncompatibleError", r.err)
		}
	}
	var ie *IncompatibleError
	errors.As(cli.err, &ie)
	if ie.Peer.ID != a.ID {
		t.Fatal("incompatible error must name the authenticated peer")
	}
}

func TestNegotiate(t *testing.T) {
	for _, c := range []struct {
		lmin, lmax, rmin, rmax, want uint32
		ok                           bool
	}{
		{1, 1, 1, 1, 1, true},
		{1, 3, 2, 5, 3, true},
		{2, 5, 1, 3, 3, true},
		{1, 1, 2, 2, 0, false},
		{3, 4, 1, 2, 0, false},
		{1, 3, 3, 1, 0, false}, // malformed remote range
	} {
		got, ok := Negotiate(c.lmin, c.lmax, c.rmin, c.rmax)
		if got != c.want || ok != c.ok {
			t.Errorf("Negotiate(%d,%d,%d,%d) = %d,%v", c.lmin, c.lmax, c.rmin, c.rmax, got, ok)
		}
	}
}

func TestNonEd25519CertificateRefused(t *testing.T) {
	a := newID(t)
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "x"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, _ := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	defer ln.Close()
	errc := make(chan error, 1)
	go func() {
		raw, _ := ln.Accept()
		_, err := Server(context.Background(), raw, Options{Identity: a}, func(Peer) error { return nil })
		errc <- err
	}()
	raw, _ := net.Dial("tcp", ln.Addr().String())
	cfg, _ := TLSConfig(a)
	cfg.Certificates = []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}
	tc := tls.Client(raw, cfg)
	tc.Handshake()
	defer tc.Close()
	if err := <-errc; !errors.Is(err, ErrAuth) {
		t.Fatalf("server error = %v, want ErrAuth", err)
	}
}

func validAuth(t testing.TB, id *identity.Identity, role string, ekm []byte) *pb.Auth {
	m, err := buildAuth(Options{Identity: id, Name: "dev"}, role, ekm, nil)
	if err != nil {
		t.Fatal(err)
	}
	return m.GetAuth()
}

func TestVerifyAuthRejectsTampering(t *testing.T) {
	id, other := newID(t), newID(t)
	ekm := make([]byte, ekmSize)
	rand.Read(ekm)
	good := validAuth(t, id, roleClient, ekm)
	if p, err := VerifyAuth(good, id.EdPublic(), ekm, roleClient); err != nil || p.ID != id.ID {
		t.Fatalf("valid auth rejected: %v", err)
	}
	otherEKM := append([]byte(nil), ekm...)
	otherEKM[0] ^= 1
	cases := map[string]func() (*pb.Auth, []byte, string, []byte){
		"other channel":  func() (*pb.Auth, []byte, string, []byte) { return good, id.EdPublic(), roleClient, otherEKM },
		"reflected role": func() (*pb.Auth, []byte, string, []byte) { return good, id.EdPublic(), roleServer, ekm },
		"other tls key":  func() (*pb.Auth, []byte, string, []byte) { return good, other.EdPublic(), roleClient, ekm },
		"swapped mldsa key": func() (*pb.Auth, []byte, string, []byte) {
			a := proto.Clone(good).(*pb.Auth)
			a.MldsaPublicKey = other.MLPublic()
			return a, id.EdPublic(), roleClient, ekm
		},
		"missing mldsa sig": func() (*pb.Auth, []byte, string, []byte) {
			a := proto.Clone(good).(*pb.Auth)
			a.SigMldsa = nil
			return a, id.EdPublic(), roleClient, ekm
		},
		"missing ed25519 sig": func() (*pb.Auth, []byte, string, []byte) {
			a := proto.Clone(good).(*pb.Auth)
			a.SigEd25519 = nil
			return a, id.EdPublic(), roleClient, ekm
		},
		"oversized name": func() (*pb.Auth, []byte, string, []byte) {
			a := proto.Clone(good).(*pb.Auth)
			a.DeviceName = string(make([]byte, maxNameSize+1))
			return a, id.EdPublic(), roleClient, ekm
		},
	}
	for name, mk := range cases {
		a, key, role, e := mk()
		if _, err := VerifyAuth(a, key, e, role); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// FuzzVerifyAuth feeds arbitrary bytes to the Auth decoder and verifier:
// nothing may panic, and nothing but the genuine Auth may verify.
func FuzzVerifyAuth(f *testing.F) {
	id := newID(f)
	ekm := make([]byte, ekmSize)
	good, _ := proto.Marshal(validAuth(f, id, roleClient, ekm))
	f.Add(good)
	f.Add([]byte{})
	f.Add(good[:len(good)/2])
	f.Fuzz(func(t *testing.T, data []byte) {
		a := &pb.Auth{}
		if proto.Unmarshal(data, a) != nil {
			return
		}
		p, err := VerifyAuth(a, id.EdPublic(), ekm, roleClient)
		if err == nil && p.ID != id.ID {
			t.Fatalf("forged identity %s verified", p.ID.Short())
		}
	})
}

// FuzzServerFirstMessage sends arbitrary first messages to a server after a
// genuine TLS handshake: the server must reject them without panicking.
func FuzzServerFirstMessage(f *testing.F) {
	a, b := newID(f), newID(f)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		f.Fatal(err)
	}
	defer ln.Close()
	cfg, _ := TLSConfig(b)
	f.Add([]byte{0, 0, 0, 2, 0x5a, 0x00})
	f.Add([]byte{0xff, 0xff, 0xff, 0xff})
	f.Add([]byte{0, 0, 0, 0})
	f.Fuzz(func(t *testing.T, data []byte) {
		errc := make(chan error, 1)
		go func() {
			raw, err := ln.Accept()
			if err != nil {
				errc <- err
				return
			}
			_, err = Server(context.Background(), raw, Options{Identity: a, Timeout: 5 * time.Second}, func(Peer) error { return nil })
			errc <- err
		}()
		raw, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		tc := tls.Client(raw, cfg)
		defer tc.Close()
		if err := tc.Handshake(); err != nil {
			t.Fatal(err)
		}
		tc.Write(data)
		tc.CloseWrite()
		if err := <-errc; err == nil {
			t.Fatal("server accepted garbage")
		}
	})
}

// TestClientCertificateOnlyToKnownKey: a server that does not carry the key
// known for the dialed device gets neither the client's Auth nor its TLS
// certificate, hence not its Ed25519 key (docs/CRYPTO.md §3). On a first
// contact, with no key known, it gets both.
func TestClientCertificateOnlyToKnownKey(t *testing.T) {
	real, fake, me := newID(t), newID(t), newID(t)
	// A bare TLS server with the impostor's identity, which notes the
	// client certificate it is shown.
	impostor := func(opts Options) (shown ed25519.PublicKey, cliErr error) {
		t.Helper()
		cfg, err := TLSConfig(fake)
		if err != nil {
			t.Fatal(err)
		}
		got := make(chan ed25519.PublicKey, 1)
		cfg.VerifyPeerCertificate = func(raw [][]byte, _ [][]*x509.Certificate) error {
			if cert, err := x509.ParseCertificate(raw[0]); err == nil {
				k, _ := cert.PublicKey.(ed25519.PublicKey)
				got <- k
			}
			return nil
		}
		a, b := net.Pipe()
		defer a.Close()
		defer b.Close()
		done := make(chan struct{})
		go func() {
			defer close(done)
			srv := tls.Server(a, cfg)
			srv.SetDeadline(time.Now().Add(5 * time.Second))
			if srv.Handshake() == nil {
				protocol.ReadMessage(srv, maxAuthSize) // the client's Auth, if it sends one
			}
			a.Close()
		}()
		opts.Identity, opts.Timeout = me, 5*time.Second
		_, cliErr = Client(context.Background(), b, opts, real.ID)
		<-done
		select {
		case shown = <-got:
		default:
		}
		return shown, cliErr
	}
	known := func(id identity.DeviceID) ed25519.PublicKey {
		if id == real.ID {
			return ed25519.PublicKey(real.EdPublic())
		}
		return nil
	}
	if shown, err := impostor(Options{KnownKey: known}); !errors.Is(err, ErrUnexpectedPeer) || shown != nil {
		t.Fatalf("known key: client error %v, certificate shown: %v", err, shown != nil)
	}
	if shown, err := impostor(Options{}); err == nil || !shown.Equal(ed25519.PublicKey(me.EdPublic())) {
		t.Fatalf("first contact: client error %v, certificate shown: %v", err, shown != nil)
	}
}
