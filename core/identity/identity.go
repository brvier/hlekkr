// Package identity manages a device's long-term keys (Ed25519 and ML-DSA-65),
// its DeviceID, and the dual signatures used for session authentication and
// signed statements. See docs/CRYPTO.md §1, §3 and §4.
package identity

import (
	"bytes"
	"crypto/ed25519"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base32"
	"encoding/binary"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"hlekkr/core/brand"
)

// DeviceID is SHA-256(pubEd25519 || pubMLDSA65).
type DeviceID [32]byte

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

// String renders the ID as 13 groups of 4 base32 characters.
func (id DeviceID) String() string {
	s := b32.EncodeToString(id[:])
	var sb strings.Builder
	for i := 0; i < len(s); i += 4 {
		if i > 0 {
			sb.WriteByte('-')
		}
		end := min(i+4, len(s))
		sb.WriteString(s[i:end])
	}
	return sb.String()
}

// Short is the first 7 base32 characters, for logs and conflict file names.
func (id DeviceID) Short() string {
	return b32.EncodeToString(id[:])[:7]
}

// ShortID is the first 8 bytes: the author of a version, in an index entry.
func (id DeviceID) ShortID() uint64 {
	return binary.BigEndian.Uint64(id[:8])
}

// ShortString renders a short ID the same way as DeviceID.Short.
func ShortString(short uint64) string {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], short)
	return b32.EncodeToString(b[:])[:7]
}

// IsZero reports whether the ID is unset.
func (id DeviceID) IsZero() bool { return id == DeviceID{} }

// ParseDeviceID accepts the grouped form, with or without dashes or spaces,
// case-insensitive.
func ParseDeviceID(s string) (DeviceID, error) {
	var id DeviceID
	clean := strings.Map(func(r rune) rune {
		switch r {
		case '-', ' ', '\t':
			return -1
		}
		return r
	}, strings.ToUpper(s))
	b, err := b32.DecodeString(clean)
	if err != nil {
		return id, fmt.Errorf("invalid device ID: %w", err)
	}
	if len(b) != len(id) {
		return id, fmt.Errorf("invalid device ID: %d bytes", len(b))
	}
	copy(id[:], b)
	return id, nil
}

// DeviceIDFromBytes converts a wire-format ID.
func DeviceIDFromBytes(b []byte) (DeviceID, error) {
	var id DeviceID
	if len(b) != len(id) {
		return id, fmt.Errorf("invalid device ID length %d", len(b))
	}
	copy(id[:], b)
	return id, nil
}

// MarshalText implements encoding.TextMarshaler.
func (id DeviceID) MarshalText() ([]byte, error) { return []byte(id.String()), nil }

// UnmarshalText implements encoding.TextUnmarshaler.
func (id *DeviceID) UnmarshalText(b []byte) error {
	v, err := ParseDeviceID(string(b))
	if err != nil {
		return err
	}
	*id = v
	return nil
}

// ComputeID derives the DeviceID from both public keys.
func ComputeID(edPub, mlPub []byte) DeviceID {
	h := sha256.New()
	h.Write(edPub)
	h.Write(mlPub)
	var id DeviceID
	h.Sum(id[:0])
	return id
}

// Identity holds a device's private keys.
type Identity struct {
	ID     DeviceID
	edPriv ed25519.PrivateKey
	mlPriv *mldsa.PrivateKey
	edSeed []byte
	mlSeed []byte
}

const seedSize = 32

// Generate creates a new random identity.
func Generate() (*Identity, error) {
	edSeed := make([]byte, seedSize)
	mlSeed := make([]byte, seedSize)
	if _, err := rand.Read(edSeed); err != nil {
		return nil, err
	}
	if _, err := rand.Read(mlSeed); err != nil {
		return nil, err
	}
	return fromSeeds(edSeed, mlSeed)
}

// FromSeeds builds a key pair from its two 32-byte seeds (recovery keys,
// docs/CRYPTO.md §6.7, use the same construction as device identities).
func FromSeeds(edSeed, mlSeed []byte) (*Identity, error) { return fromSeeds(edSeed, mlSeed) }

func fromSeeds(edSeed, mlSeed []byte) (*Identity, error) {
	if len(edSeed) != seedSize || len(mlSeed) != seedSize {
		return nil, errors.New("identity: bad seed size")
	}
	ml, err := mldsa.NewPrivateKey(mldsa.MLDSA65(), mlSeed)
	if err != nil {
		return nil, fmt.Errorf("identity: ML-DSA key: %w", err)
	}
	ed := ed25519.NewKeyFromSeed(edSeed)
	id := &Identity{
		edPriv: ed,
		mlPriv: ml,
		edSeed: bytes.Clone(edSeed),
		mlSeed: bytes.Clone(mlSeed),
	}
	id.ID = ComputeID(id.EdPublic(), id.MLPublic())
	return id, nil
}

// EdPublic returns the Ed25519 public key.
func (i *Identity) EdPublic() ed25519.PublicKey {
	return i.edPriv.Public().(ed25519.PublicKey)
}

// MLPublic returns the encoded ML-DSA-65 public key.
func (i *Identity) MLPublic() []byte {
	return i.mlPriv.PublicKey().Bytes()
}

// Marshal serializes the identity (header + both seeds).
func (i *Identity) Marshal() []byte {
	var b bytes.Buffer
	b.WriteString(brand.IdentityFileHeader)
	b.Write(i.edSeed)
	b.Write(i.mlSeed)
	return b.Bytes()
}

// Unmarshal parses the output of Marshal.
func Unmarshal(b []byte) (*Identity, error) {
	h := []byte(brand.IdentityFileHeader)
	if !bytes.HasPrefix(b, h) || len(b) != len(h)+2*seedSize {
		return nil, errors.New("identity: unrecognized key file")
	}
	b = b[len(h):]
	return fromSeeds(b[:seedSize], b[seedSize:])
}

// TLSCertificate returns a fresh self-signed certificate carrying the
// identity's Ed25519 key. Validity does not matter: peers verify the key, not
// the chain.
func (i *Identity) TLSCertificate() (tls.Certificate, error) {
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	if err != nil {
		return tls.Certificate{}, err
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		// No name: anyone may complete a handshake and read this
		// certificate (docs/CRYPTO.md §2).
		Subject:     pkix.Name{},
		NotBefore:   now.Add(-24 * time.Hour),
		NotAfter:    now.Add(20 * 365 * 24 * time.Hour),
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, i.EdPublic(), i.edPriv)
	if err != nil {
		return tls.Certificate{}, err
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: i.edPriv}, nil
}

// DualSignature is an Ed25519 signature and an ML-DSA-65 signature of the
// same message.
type DualSignature struct {
	Ed25519 []byte
	MLDSA   []byte
}

// edMessage prefixes the message with the context so that the Ed25519
// signature is domain-separated like the ML-DSA one.
func edMessage(context string, msg []byte) []byte {
	m := make([]byte, 0, len(context)+1+len(msg))
	m = append(m, context...)
	m = append(m, 0)
	return append(m, msg...)
}

// SignDual signs msg with both keys under the given context string (at most
// 255 bytes, see crypto/mldsa.Options).
func (i *Identity) SignDual(context string, msg []byte) (DualSignature, error) {
	ml, err := i.mlPriv.Sign(rand.Reader, msg, &mldsa.Options{Context: context})
	if err != nil {
		return DualSignature{}, err
	}
	return DualSignature{
		Ed25519: ed25519.Sign(i.edPriv, edMessage(context, msg)),
		MLDSA:   ml,
	}, nil
}

// ErrBadSignature is returned when any of the two signatures is invalid.
var ErrBadSignature = errors.New("identity: invalid signature")

// VerifyDual checks both signatures. Both must be valid.
func VerifyDual(edPub, mlPub []byte, context string, msg []byte, sig DualSignature) error {
	if len(edPub) != ed25519.PublicKeySize {
		return ErrBadSignature
	}
	if !ed25519.Verify(ed25519.PublicKey(edPub), edMessage(context, msg), sig.Ed25519) {
		return ErrBadSignature
	}
	pk, err := mldsa.NewPublicKey(mldsa.MLDSA65(), mlPub)
	if err != nil {
		return ErrBadSignature
	}
	if err := mldsa.Verify(pk, msg, sig.MLDSA, &mldsa.Options{Context: context}); err != nil {
		return ErrBadSignature
	}
	return nil
}
