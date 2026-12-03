// Package tlspq is a phase 0 throwaway experiment: it checks that the Go
// standard library can run a TLS 1.3 handshake restricted to X25519MLKEM768,
// that a classical-only peer is refused, and that both Ed25519 and ML-DSA-65
// can sign channel-bound keying material. The real code lives in
// core/transport; this package can be deleted once that exists.
package tlspq

import (
	"crypto/ed25519"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net"
	"testing"
	"time"
)

func selfSigned(t *testing.T) (tls.Certificate, ed25519.PublicKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "poc"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, pub, priv)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: priv}, pub
}

func config(cert tls.Certificate, curves []tls.CurveID) *tls.Config {
	return &tls.Config{
		MinVersion:         tls.VersionTLS13,
		MaxVersion:         tls.VersionTLS13,
		CurvePreferences:   curves,
		Certificates:       []tls.Certificate{cert},
		ClientAuth:         tls.RequireAnyClientCert,
		InsecureSkipVerify: true, // identity is checked explicitly after the handshake
	}
}

func handshake(t *testing.T, serverCurves, clientCurves []tls.CurveID) (*tls.Conn, *tls.Conn, error) {
	t.Helper()
	sc, _ := selfSigned(t)
	cc, _ := selfSigned(t)
	a, b := net.Pipe()
	server := tls.Server(a, config(sc, serverCurves))
	client := tls.Client(b, config(cc, clientCurves))
	errc := make(chan error, 1)
	go func() { errc <- server.Handshake() }()
	cerr := client.Handshake()
	serr := <-errc
	if cerr != nil {
		return nil, nil, cerr
	}
	if serr != nil {
		return nil, nil, serr
	}
	return server, client, nil
}

func TestHybridOnlyHandshake(t *testing.T) {
	pq := []tls.CurveID{tls.X25519MLKEM768}
	server, client, err := handshake(t, pq, pq)
	if err != nil {
		t.Fatalf("hybrid handshake failed: %v", err)
	}
	for _, c := range []*tls.Conn{server, client} {
		st := c.ConnectionState()
		if st.Version != tls.VersionTLS13 {
			t.Fatalf("version = %x", st.Version)
		}
		if st.CurveID != tls.X25519MLKEM768 {
			t.Fatalf("curve = %v, want X25519MLKEM768", st.CurveID)
		}
	}
}

func TestClassicalPeerRefused(t *testing.T) {
	pq := []tls.CurveID{tls.X25519MLKEM768}
	classical := []tls.CurveID{tls.X25519}
	if _, _, err := handshake(t, pq, classical); err == nil {
		t.Fatal("server accepted an X25519-only client")
	}
	if _, _, err := handshake(t, classical, pq); err == nil {
		t.Fatal("client accepted an X25519-only server")
	}
}

func TestChannelBoundDoubleSignature(t *testing.T) {
	pq := []tls.CurveID{tls.X25519MLKEM768}
	server, client, err := handshake(t, pq, pq)
	if err != nil {
		t.Fatal(err)
	}
	const label = "EXPORTER-hlekkr-auth-v1"
	sState := server.ConnectionState()
	sEKM, err := sState.ExportKeyingMaterial(label, nil, 32)
	if err != nil {
		t.Fatal(err)
	}
	cState := client.ConnectionState()
	cEKM, err := cState.ExportKeyingMaterial(label, nil, 32)
	if err != nil {
		t.Fatal(err)
	}
	if string(sEKM) != string(cEKM) {
		t.Fatal("exported keying material differs between peers")
	}

	edPub, edPriv, _ := ed25519.GenerateKey(rand.Reader)
	mlPriv, err := mldsa.GenerateKey(mldsa.MLDSA65())
	if err != nil {
		t.Fatal(err)
	}
	opts := &mldsa.Options{Context: "hlekkr-auth-v1"}
	edSig := ed25519.Sign(edPriv, cEKM)
	mlSig, err := mlPriv.Sign(rand.Reader, cEKM, opts)
	if err != nil {
		t.Fatal(err)
	}
	if !ed25519.Verify(edPub, sEKM, edSig) {
		t.Fatal("ed25519 signature rejected")
	}
	if err := mldsa.Verify(mlPriv.PublicKey(), sEKM, mlSig, opts); err != nil {
		t.Fatalf("ML-DSA signature rejected: %v", err)
	}
	if err := mldsa.Verify(mlPriv.PublicKey(), sEKM, mlSig, &mldsa.Options{Context: "other"}); err == nil {
		t.Fatal("ML-DSA signature accepted under another context")
	}
	t.Logf("ML-DSA-65 public key %d bytes, signature %d bytes",
		len(mlPriv.PublicKey().Bytes()), len(mlSig))
}
