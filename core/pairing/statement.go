package pairing

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"time"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/brand"
	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
)

const (
	// MaxStatementBody bounds a serialized StatementBody (docs/CRYPTO.md §4).
	MaxStatementBody = 8 << 10
	// MaxStatements bounds the statements carried by one message.
	MaxStatements = 1000

	// MaxSupersedes bounds each list of revocations a statement names.
	MaxSupersedes = 64
	// MaxClockSkew is how far ahead of the local clock a statement may be
	// dated (docs/CRYPTO.md §4).
	MaxClockSkew = 24 * time.Hour

	nonceSize   = 16
	maxNameSize = 256

	// lastDate is the end of the year 9999: later dates have no JSON form.
	lastDate = 253402300799
)

// Keys are a device's public keys.
type Keys struct {
	Ed25519 []byte `json:"ed25519"`
	MLDSA   []byte `json:"mldsa"`
}

// ID returns the DeviceID the keys hash to.
func (k Keys) ID() identity.DeviceID { return identity.ComputeID(k.Ed25519, k.MLDSA) }

// KeysOf returns an identity's public keys.
func KeysOf(id *identity.Identity) Keys {
	return Keys{Ed25519: id.EdPublic(), MLDSA: id.MLPublic()}
}

// Statement is a decoded, structurally valid signed statement. Its
// signatures are checked by Group.Evaluate, which knows the issuer's keys.
type Statement struct {
	Signed  *pb.SignedStatement
	Body    *pb.StatementBody
	Issuer  identity.DeviceID
	Subject identity.DeviceID
	// Hash identifies the statement: SHA-256 of its body.
	Hash [32]byte

	verified bool // the group checked its signatures
}

// IssuedAt returns the issuer's timestamp.
func (s *Statement) IssuedAt() time.Time { return time.Unix(s.Body.IssuedAt, 0) }

// IsAnnounce reports whether the statement announces a device.
func (s *Statement) IsAnnounce() bool { return s.Body.Kind == pb.StatementBody_ANNOUNCE }

// Names reports whether the statement names the revocation whose hash is h:
// an announcement overrides it, a revocation takes it over (docs/CRYPTO.md
// §4).
func (s *Statement) Names(h [32]byte) bool {
	return hasHash(s.Body.Supersedes, h[:]) || hasHash(s.Body.Restates, h[:])
}

func hasHash(list [][]byte, h []byte) bool {
	return slices.ContainsFunc(list, func(n []byte) bool { return bytes.Equal(n, h) })
}

// decisions returns the hashes of what a revocation decides: its own, or
// those of the earlier ones it only repeats. A version up to 0.14.4 does not
// list these, but its takeovers name what they repeat.
func (s *Statement) decisions() [][]byte {
	switch {
	case len(s.Body.Restates) > 0:
		return s.Body.Restates
	case len(s.Body.Supersedes) > 0:
		return s.Body.Supersedes
	}
	return [][]byte{s.Hash[:]}
}

// covers reports whether the revocation r of the same subject adds nothing
// to s: s names it, or names or is every decision that r only repeats. If s
// is an announcement, it overrides r.
func (s *Statement) covers(r *Statement) bool {
	return s.Names(r.Hash) || !slices.ContainsFunc(r.decisions(), func(h []byte) bool {
		return !s.Names([32]byte(h)) && !bytes.Equal(h, s.Hash[:])
	})
}

// namesBeyond reports whether s names a revocation that o, if any, does not.
func (s *Statement) namesBeyond(o *Statement) bool {
	missing := func(h []byte) bool { return o == nil || !o.Names([32]byte(h)) }
	return slices.ContainsFunc(s.Body.Supersedes, missing) || slices.ContainsFunc(s.Body.Restates, missing)
}

// SubjectKeys returns the announced device's keys (announcements only).
func (s *Statement) SubjectKeys() Keys {
	return Keys{Ed25519: s.Body.SubjectEd25519, MLDSA: s.Body.SubjectMldsa}
}

// ErrStatement is returned for a malformed statement.
var ErrStatement = errors.New("invalid statement")

// Decode parses a signed statement and checks its structure (not its
// signatures).
func Decode(ss *pb.SignedStatement) (*Statement, error) {
	if ss == nil || len(ss.Body) == 0 || len(ss.Body) > MaxStatementBody {
		return nil, fmt.Errorf("%w: missing or oversized body", ErrStatement)
	}
	var b pb.StatementBody
	if err := proto.Unmarshal(ss.Body, &b); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrStatement, err)
	}
	st := &Statement{Signed: ss, Body: &b, Hash: sha256.Sum256(ss.Body)}
	var err error
	if st.Issuer, err = identity.DeviceIDFromBytes(b.Issuer); err != nil {
		return nil, fmt.Errorf("%w: issuer: %v", ErrStatement, err)
	}
	if st.Subject, err = identity.DeviceIDFromBytes(b.Subject); err != nil {
		return nil, fmt.Errorf("%w: subject: %v", ErrStatement, err)
	}
	if len(b.Nonce) != nonceSize || len(b.SubjectName) > maxNameSize || len(b.Addresses) > maxAddresses ||
		len(b.Supersedes) > MaxSupersedes || len(b.Restates) > MaxSupersedes {
		return nil, fmt.Errorf("%w: bad field sizes", ErrStatement)
	}
	badHash := func(h []byte) bool { return len(h) != sha256.Size }
	if slices.ContainsFunc(b.Supersedes, badHash) || slices.ContainsFunc(b.Restates, badHash) {
		return nil, fmt.Errorf("%w: bad revocation hash", ErrStatement)
	}
	if b.IssuedAt < 0 || b.IssuedAt > lastDate {
		return nil, fmt.Errorf("%w: impossible date", ErrStatement)
	}
	if i := slices.IndexFunc(b.Addresses, notAnnounceable); i >= 0 {
		return nil, fmt.Errorf("%w: address %q: expected host:port", ErrStatement, b.Addresses[i])
	}
	switch b.Kind {
	case pb.StatementBody_ANNOUNCE:
		if len(b.SubjectEd25519) != ed25519.PublicKeySize || len(b.SubjectMldsa) == 0 {
			return nil, fmt.Errorf("%w: announcement without subject keys", ErrStatement)
		}
		if st.SubjectKeys().ID() != st.Subject {
			return nil, fmt.Errorf("%w: subject keys do not match the subject", ErrStatement)
		}
		if b.Trust != pb.TrustLevel_TRUSTED && b.Trust != pb.TrustLevel_UNTRUSTED {
			return nil, fmt.Errorf("%w: announcement without trust level", ErrStatement)
		}
	case pb.StatementBody_REVOKE:
	default:
		return nil, fmt.Errorf("%w: unknown kind %d", ErrStatement, b.Kind)
	}
	return st, nil
}

// notAnnounceable tells an address that no announcement holds. The rule is
// the one of version 0.14.4, wider than ValidAddress (a port may have a
// name): an announcement that was accepted once is never refused later, or
// the revocations it lifted would be back in effect.
func notAnnounceable(a string) bool {
	host, port, err := net.SplitHostPort(a)
	return err != nil || host == "" || port == "" || len(a) > maxAddressLen
}

// Verify checks both signatures with the issuer's keys.
func (s *Statement) Verify(issuer Keys) error {
	sig := identity.DualSignature{Ed25519: s.Signed.SigEd25519, MLDSA: s.Signed.SigMldsa}
	return identity.VerifyDual(issuer.Ed25519, issuer.MLDSA, brand.StatementContext, s.Signed.Body, sig)
}

func sign(id *identity.Identity, b *pb.StatementBody) (*Statement, error) {
	b.Issuer = id.ID[:]
	b.Nonce = make([]byte, nonceSize)
	if _, err := rand.Read(b.Nonce); err != nil {
		return nil, err
	}
	body, err := proto.MarshalOptions{Deterministic: true}.Marshal(b)
	if err != nil {
		return nil, err
	}
	sig, err := id.SignDual(brand.StatementContext, body)
	if err != nil {
		return nil, err
	}
	return Decode(&pb.SignedStatement{Body: body, SigEd25519: sig.Ed25519, SigMldsa: sig.MLDSA})
}

// AnnounceInfo describes the announced device.
type AnnounceInfo struct {
	Keys      Keys
	Name      string
	Trust     pb.TrustLevel
	Hub       bool
	Addresses []string
	// Supersedes are the hashes of the recorded revocations of the device
	// this announcement overrides, Restates those lifted earlier.
	// Group.Announce fills both.
	Supersedes, Restates [][]byte
}

// Announce signs an announcement of a device. A member uses Group.Announce,
// which knows the revocations to override and the date to use.
func Announce(id *identity.Identity, a AnnounceInfo, now time.Time) (*Statement, error) {
	subject := a.Keys.ID()
	name := a.Name
	if len(name) > maxNameSize {
		// Without the character the cut goes through: a statement only
		// holds UTF-8.
		name = strings.ToValidUTF8(name[:maxNameSize], "")
	}
	addrs := slices.DeleteFunc(slices.Clone(a.Addresses), notAnnounceable)
	if len(addrs) > maxAddresses {
		addrs = addrs[:maxAddresses]
	}
	b := &pb.StatementBody{
		Kind:           pb.StatementBody_ANNOUNCE,
		Subject:        subject[:],
		SubjectEd25519: a.Keys.Ed25519,
		SubjectMldsa:   a.Keys.MLDSA,
		SubjectName:    name,
		Trust:          a.Trust,
		Hub:            a.Hub,
		Addresses:      addrs,
		IssuedAt:       now.Unix(),
		Supersedes:     a.Supersedes,
		Restates:       a.Restates,
	}
	// The issuer and the nonce, which sign adds, take 54 bytes.
	for len(b.Addresses) > 0 && proto.Size(b) > MaxStatementBody-54 {
		b.Addresses = b.Addresses[:len(b.Addresses)-1]
	}
	return sign(id, b)
}

// Revoke signs the revocation of a device, which takes over the revocations
// of that device whose hashes are given. A member uses Group.Revoke or
// Group.TakeOver, which know them and the date to use.
func Revoke(id *identity.Identity, subject identity.DeviceID, now time.Time, takesOver [][]byte) (*Statement, error) {
	return sign(id, &pb.StatementBody{
		Kind:       pb.StatementBody_REVOKE,
		Subject:    subject[:],
		IssuedAt:   now.Unix(),
		Supersedes: takesOver,
	})
}
