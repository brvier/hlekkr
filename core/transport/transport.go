// Package transport establishes authenticated connections between devices:
// TLS 1.3 restricted to the hybrid X25519MLKEM768 key exchange, then the
// Auth exchange that binds both device identities (Ed25519 and ML-DSA-65)
// to the channel (docs/CRYPTO.md §2 and §3).
package transport

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"time"

	"hlekkr/core/brand"
	"hlekkr/core/identity"
	"hlekkr/core/protocol"
	"hlekkr/core/protocol/pb"
)

const (
	roleClient = "client"
	roleServer = "server"

	ekmSize = 32

	// maxAuthSize bounds the first message: an Auth is about 5.4 KB.
	maxAuthSize = 16 << 10
	maxNameSize = 256

	// DefaultTimeout bounds the TLS handshake plus the Auth exchange.
	DefaultTimeout = 20 * time.Second
)

var (
	// ErrAuth is any authentication failure. Deliberately not detailed:
	// the connection is simply closed (docs/CRYPTO.md §3).
	ErrAuth = errors.New("transport: authentication failed")
	// ErrUnexpectedPeer: the server is not the device that was dialed.
	ErrUnexpectedPeer = errors.New("transport: peer is not the expected device")
	// ErrRejected: the client is authenticated but not accepted (unknown
	// or revoked device).
	ErrRejected = errors.New("transport: device not accepted")
)

// IncompatibleError reports disjoint protocol version ranges. The peer is
// authenticated, so the error can be shown with its identity.
type IncompatibleError struct {
	Peer                 Peer
	LocalMin, LocalMax   uint32
	RemoteMin, RemoteMax uint32
}

func (e *IncompatibleError) Error() string {
	return fmt.Sprintf("incompatible protocol version with %s (%s): local %d-%d, remote %d-%d",
		e.Peer.Name, e.Peer.ID.Short(), e.LocalMin, e.LocalMax, e.RemoteMin, e.RemoteMax)
}

// Peer is the authenticated remote device.
type Peer struct {
	ID              identity.DeviceID
	EdPublic        ed25519.PublicKey
	MLPublic        []byte
	Name            string
	SoftwareVersion string
	// Protocol is the negotiated protocol version.
	Protocol uint32
	// RecoveryProof is the client's proof of a recovery secret, if any
	// (docs/CRYPTO.md §6.7), and EKM the channel's exported keying material
	// it is bound to. Only set on the server side.
	RecoveryProof []byte
	EKM           []byte
}

// Options configure one side of a connection.
type Options struct {
	Identity *identity.Identity
	Name     string
	Timeout  time.Duration
	// RecoveryProof, client side, computes a proof from the channel's
	// exported keying material (phase 4). Optional.
	RecoveryProof func(ekm []byte) []byte
	// KnownKey, client side, returns the Ed25519 key already known for a
	// device, or nil. When it returns one, the client shows its certificate
	// and sends its Auth only to a server whose certificate carries that
	// key (docs/CRYPTO.md §3). Optional.
	KnownKey func(identity.DeviceID) ed25519.PublicKey
	// ProtocolMin and ProtocolMax override the advertised version range
	// (tests). Zero means the build's range.
	ProtocolMin, ProtocolMax uint32
}

func (o *Options) versions() (uint32, uint32) {
	lo, hi := o.ProtocolMin, o.ProtocolMax
	if lo == 0 {
		lo = protocol.MinVersion
	}
	if hi == 0 {
		hi = protocol.Version
	}
	return lo, hi
}

// AcceptFunc decides whether an authenticated client may go on. It runs
// before the server sends anything beyond the TLS handshake.
type AcceptFunc func(Peer) error

// Conn is an authenticated connection.
type Conn struct {
	tls    *tls.Conn
	Peer   Peer
	ekm    []byte
	client bool
	proved bool
}

// TLSConfig returns the TLS configuration shared by both sides.
func TLSConfig(id *identity.Identity) (*tls.Config, error) {
	cert, err := id.TLSCertificate()
	if err != nil {
		return nil, err
	}
	return &tls.Config{
		MinVersion:       tls.VersionTLS13,
		MaxVersion:       tls.VersionTLS13,
		CurvePreferences: []tls.CurveID{tls.X25519MLKEM768},
		Certificates:     []tls.Certificate{cert},
		ClientAuth:       tls.RequireAnyClientCert,
		// The chain is not validated: identity is verified explicitly by
		// the Auth exchange, before any application message.
		InsecureSkipVerify:     true,
		SessionTicketsDisabled: true,
	}, nil
}

// Client authenticates over raw as the client and checks that the server is
// the expected device. Connect runs it after the preamble.
func Client(ctx context.Context, raw net.Conn, opts Options, expect identity.DeviceID) (*Conn, error) {
	return opening(ctx, raw, func() (*Conn, error) { return client(ctx, raw, opts, expect) })
}

// opening ends the connection when ctx does before f returns: the handshake
// follows ctx by itself, but not the messages after it, and a device that is
// being stopped does not wait for a silent peer.
func opening(ctx context.Context, raw net.Conn, f func() (*Conn, error)) (*Conn, error) {
	stop := context.AfterFunc(ctx, func() { raw.Close() })
	c, err := f()
	if !stop() {
		return nil, ctx.Err()
	}
	return c, err
}

func client(ctx context.Context, raw net.Conn, opts Options, expect identity.DeviceID) (*Conn, error) {
	cfg, err := TLSConfig(opts.Identity)
	if err != nil {
		return nil, err
	}
	if opts.KnownKey != nil {
		if known := opts.KnownKey(expect); known != nil {
			// Called when the server's certificate arrives, before this
			// side sends its own: a server that does not carry the key
			// known for the expected device learns neither this device's
			// Ed25519 key nor anything of its Auth.
			cfg.VerifyConnection = func(cs tls.ConnectionState) error {
				if len(cs.PeerCertificates) == 0 {
					return ErrUnexpectedPeer
				}
				if k, ok := cs.PeerCertificates[0].PublicKey.(ed25519.PublicKey); !ok || !bytes.Equal(k, known) {
					return ErrUnexpectedPeer
				}
				return nil
			}
		}
	}
	c, err := handshake(ctx, tls.Client(&counted{Conn: raw}, cfg), opts)
	if errors.Is(err, ErrUnexpectedPeer) {
		return nil, ErrUnexpectedPeer
	}
	if err != nil {
		return nil, err
	}
	fail := func(err error) (*Conn, error) {
		c.tls.Close()
		return nil, err
	}
	var proof []byte
	if opts.RecoveryProof != nil {
		proof = opts.RecoveryProof(c.ekm)
	}
	c.proved = len(proof) > 0
	own, err := buildAuth(opts, roleClient, c.ekm, proof)
	if err != nil {
		return fail(err)
	}
	if err := c.WriteMessage(own); err != nil {
		return fail(err)
	}
	msg, err := protocol.ReadMessage(c.tls, maxAuthSize)
	if err != nil {
		// The server closes without a word when it rejects us.
		return fail(ErrRejected)
	}
	a := msg.GetAuth()
	if a == nil {
		return fail(ErrAuth)
	}
	peer, err := VerifyAuth(a, peerKey(c.tls), c.ekm, roleServer)
	if err != nil {
		return fail(err)
	}
	if peer.ID != expect {
		return fail(ErrUnexpectedPeer)
	}
	if err := c.negotiate(&peer, opts, a); err != nil {
		return fail(err)
	}
	c.client = true
	return c.done()
}

// Server authenticates over raw as the server. accept is called with the
// verified client identity before the server reveals anything about its own.
// Accept and Connect run it after the preamble.
func Server(ctx context.Context, raw net.Conn, opts Options, accept AcceptFunc) (*Conn, error) {
	return opening(ctx, raw, func() (*Conn, error) { return server(ctx, raw, opts, accept) })
}

func server(ctx context.Context, raw net.Conn, opts Options, accept AcceptFunc) (*Conn, error) {
	cfg, err := TLSConfig(opts.Identity)
	if err != nil {
		return nil, err
	}
	c, err := handshake(ctx, tls.Server(&counted{Conn: raw}, cfg), opts)
	if err != nil {
		return nil, err
	}
	fail := func(err error) (*Conn, error) {
		c.tls.Close()
		return nil, err
	}
	msg, err := protocol.ReadMessage(c.tls, maxAuthSize)
	if err != nil {
		return fail(ErrAuth)
	}
	a := msg.GetAuth()
	if a == nil {
		return fail(ErrAuth)
	}
	peer, err := VerifyAuth(a, peerKey(c.tls), c.ekm, roleClient)
	if err != nil {
		return fail(err)
	}
	peer.RecoveryProof, peer.EKM = a.RecoveryProof, bytes.Clone(c.ekm)
	if err := accept(peer); err != nil {
		return fail(fmt.Errorf("%w: %s: %w", ErrRejected, peer.ID.Short(), err))
	}
	own, err := buildAuth(opts, roleServer, c.ekm, nil)
	if err != nil {
		return fail(err)
	}
	if err := c.WriteMessage(own); err != nil {
		return fail(err)
	}
	if err := c.negotiate(&peer, opts, a); err != nil {
		return fail(err)
	}
	return c.done()
}

func handshake(ctx context.Context, tc *tls.Conn, opts Options) (*Conn, error) {
	timeout := opts.Timeout
	if timeout == 0 {
		timeout = DefaultTimeout
	}
	tc.SetDeadline(time.Now().Add(timeout))
	if err := tc.HandshakeContext(ctx); err != nil {
		tc.Close()
		return nil, fmt.Errorf("transport: TLS handshake: %w", err)
	}
	st := tc.ConnectionState()
	// Defense in depth: the configuration already forbids anything else.
	if st.Version != tls.VersionTLS13 || st.CurveID != tls.X25519MLKEM768 {
		tc.Close()
		return nil, ErrAuth
	}
	if peerKey(tc) == nil {
		tc.Close()
		return nil, ErrAuth
	}
	ekm, err := st.ExportKeyingMaterial(brand.AuthExporterLabel, nil, ekmSize)
	if err != nil {
		tc.Close()
		return nil, err
	}
	return &Conn{tls: tc, ekm: ekm}, nil
}

func (c *Conn) negotiate(peer *Peer, opts Options, a *pb.Auth) error {
	lo, hi := opts.versions()
	v, ok := Negotiate(lo, hi, a.ProtocolMin, a.ProtocolMax)
	if !ok {
		return &IncompatibleError{Peer: *peer, LocalMin: lo, LocalMax: hi, RemoteMin: a.ProtocolMin, RemoteMax: a.ProtocolMax}
	}
	peer.Protocol = v
	c.Peer = *peer
	return nil
}

func (c *Conn) done() (*Conn, error) {
	c.tls.SetDeadline(time.Time{})
	return c, nil
}

// Negotiate returns the highest version in both ranges.
func Negotiate(localMin, localMax, remoteMin, remoteMax uint32) (uint32, bool) {
	if remoteMin > remoteMax || remoteMax < localMin || remoteMin > localMax {
		return 0, false
	}
	return min(localMax, remoteMax), true
}

// peerKey returns the Ed25519 key of the peer's TLS certificate, or nil.
func peerKey(tc *tls.Conn) ed25519.PublicKey {
	certs := tc.ConnectionState().PeerCertificates
	if len(certs) == 0 {
		return nil
	}
	k, ok := certs[0].PublicKey.(ed25519.PublicKey)
	if !ok || len(k) != ed25519.PublicKeySize {
		return nil
	}
	return k
}

// authMessage is msg(role) of docs/CRYPTO.md §3.
func authMessage(role string, ekm []byte) []byte {
	m := make([]byte, 0, len(brand.AuthSignaturePrefix)+len(role)+2+len(ekm))
	m = append(m, brand.AuthSignaturePrefix...)
	m = append(m, 0)
	m = append(m, role...)
	m = append(m, 0)
	return append(m, ekm...)
}

func authContext(role string) string { return brand.AuthSignaturePrefix + "-" + role }

func buildAuth(opts Options, role string, ekm, proof []byte) (*pb.Message, error) {
	sig, err := opts.Identity.SignDual(authContext(role), authMessage(role, ekm))
	if err != nil {
		return nil, err
	}
	lo, hi := opts.versions()
	return &pb.Message{Body: &pb.Message_Auth{Auth: &pb.Auth{
		ProtocolMin:     lo,
		ProtocolMax:     hi,
		MldsaPublicKey:  opts.Identity.MLPublic(),
		SigEd25519:      sig.Ed25519,
		SigMldsa:        sig.MLDSA,
		DeviceName:      protocol.Printable(opts.Name, maxNameSize),
		SoftwareVersion: brand.Version,
		RecoveryProof:   proof,
	}}}, nil
}

// VerifyAuth checks a peer's Auth against the key of its TLS certificate and
// the channel's keying material (docs/CRYPTO.md §3, steps 1 to 3). Whether
// the resulting device is acceptable is decided by the caller.
func VerifyAuth(a *pb.Auth, certKey ed25519.PublicKey, ekm []byte, peerRole string) (Peer, error) {
	if len(certKey) != ed25519.PublicKeySize || len(a.DeviceName) > maxNameSize || len(a.SoftwareVersion) > maxNameSize {
		return Peer{}, ErrAuth
	}
	sig := identity.DualSignature{Ed25519: a.SigEd25519, MLDSA: a.SigMldsa}
	if err := identity.VerifyDual(certKey, a.MldsaPublicKey, authContext(peerRole), authMessage(peerRole, ekm), sig); err != nil {
		return Peer{}, ErrAuth
	}
	return Peer{
		ID:              identity.ComputeID(certKey, a.MldsaPublicKey),
		EdPublic:        certKey,
		MLPublic:        a.MldsaPublicKey,
		Name:            protocol.Printable(a.DeviceName, maxNameSize),
		SoftwareVersion: protocol.Printable(a.SoftwareVersion, maxNameSize),
	}, nil
}

// ---------------------------------------------------------------- Conn

// WriteMessage sends one message. Not safe for concurrent use.
func (c *Conn) WriteMessage(m *pb.Message) error { return protocol.WriteMessage(c.tls, m) }

// ReadMessage reads one message. Not safe for concurrent use.
func (c *Conn) ReadMessage() (*pb.Message, error) {
	return protocol.ReadMessage(c.tls, protocol.MaxMessageSize)
}

// ReadPairRequest reads the only message expected from a device that is not
// known yet, of at most max bytes.
func (c *Conn) ReadPairRequest(max int) (*pb.PairRequest, error) {
	return protocol.ReadPairRequest(c.tls, max)
}

// Read and Write give the authenticated stream to a session (protocol.Stream).
func (c *Conn) Read(b []byte) (int, error)  { return c.tls.Read(b) }
func (c *Conn) Write(b []byte) (int, error) { return c.tls.Write(b) }

// SetReadDeadline bounds the next reads.
func (c *Conn) SetReadDeadline(t time.Time) error { return c.tls.SetReadDeadline(t) }

// SetWriteDeadline bounds the next writes.
func (c *Conn) SetWriteDeadline(t time.Time) error { return c.tls.SetWriteDeadline(t) }

// IsClient tells whether this side was the TLS client: the side that sent
// its Auth first. Both sides agree on it, even when both dialed.
func (c *Conn) IsClient() bool { return c.client }

// Proved reports whether this side presented the proof of a recovery secret,
// which only the client does.
func (c *Conn) Proved() bool { return c.proved }

// EKM returns the channel's exported keying material.
func (c *Conn) EKM() []byte { return c.ekm }

// RemoteAddr returns the network address of the peer.
func (c *Conn) RemoteAddr() net.Addr { return c.tls.RemoteAddr() }

// LocalAddr returns the address of this device that the connection goes through.
func (c *Conn) LocalAddr() net.Addr { return c.tls.LocalAddr() }

// Close closes the connection.
func (c *Conn) Close() error { return c.tls.Close() }
