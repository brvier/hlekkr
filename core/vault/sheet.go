package vault

import (
	"bytes"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/brand"
	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
)

// Recovery sheets (docs/CRYPTO.md §6.7).

// SheetPrefix starts the text of a recovery sheet.
const SheetPrefix = brand.RecoveryPrefix + ":"

// MaxRecords bounds the recovery records a device keeps.
const MaxRecords = 16

const secretSize = 32

var sheetEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// NewSecret returns a fresh restoration secret.
func NewSecret() ([]byte, error) {
	s := make([]byte, secretSize)
	_, err := rand.Read(s)
	return s, err
}

// EncodeSheet returns the text of a sheet, upper case so that a QR code can
// use its compact alphanumeric mode.
func EncodeSheet(s *pb.RecoverySheet) (string, error) {
	b, err := marshal(s)
	if err != nil {
		return "", err
	}
	return strings.ToUpper(SheetPrefix) + sheetEncoding.EncodeToString(b), nil
}

// ErrSheet reports an unreadable recovery sheet.
var ErrSheet = errors.New("invalid recovery sheet")

// SheetLayout lays a sheet's text out for printing and retyping: groups of
// six characters, eight groups per line (spaces and case do not matter when
// typed back). The command-line client and the terminal interface show it.
func SheetLayout(text string) string {
	prefix, body, _ := strings.Cut(text, ":")
	var b strings.Builder
	b.WriteString(prefix + ":\n")
	for i := 0; i < len(body); i += 6 {
		b.WriteString(body[i:min(i+6, len(body))])
		switch {
		case i+6 >= len(body):
			b.WriteString("\n")
		case (i/6)%8 == 7:
			b.WriteString("\n")
		default:
			b.WriteString(" ")
		}
	}
	return b.String()
}

// DecodeSheet reads a sheet's text. Case, spaces, line breaks and any text
// before the prefix are ignored, so that a retyped sheet, or the whole
// output of the command that printed it, still reads.
func DecodeSheet(text string) (*pb.RecoverySheet, error) {
	t := strings.Map(func(r rune) rune {
		if r == ' ' || r == '\n' || r == '\r' || r == '\t' {
			return -1
		}
		return r
	}, text)
	t = strings.ToUpper(t)
	prefix := strings.ToUpper(SheetPrefix)
	// The sheet may come with the text printed above it.
	i := strings.Index(t, prefix)
	if i < 0 {
		return nil, fmt.Errorf("%w: %s not found", ErrSheet, SheetPrefix)
	}
	// The body ends at the first character outside the base32 alphabet:
	// the QR code printed below the text, for instance.
	body := t[i+len(prefix):]
	if end := strings.IndexFunc(body, func(r rune) bool {
		return (r < 'A' || r > 'Z') && (r < '2' || r > '7')
	}); end >= 0 {
		body = body[:end]
	}
	b, err := sheetEncoding.DecodeString(body)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrSheet, err)
	}
	s := &pb.RecoverySheet{}
	if err := proto.Unmarshal(b, s); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrSheet, err)
	}
	if len(s.Secret) != secretSize {
		return nil, fmt.Errorf("%w: no restoration secret", ErrSheet)
	}
	for _, f := range s.Folders {
		for _, k := range f.Keys {
			if _, err := NewKey(f.Id, k.Generation, k.Key); err != nil {
				return nil, fmt.Errorf("%w: folder %s: %v", ErrSheet, f.Id, err)
			}
		}
	}
	for _, n := range s.Nodes {
		if _, err := identity.DeviceIDFromBytes(n.DeviceId); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrSheet, err)
		}
	}
	return s, nil
}

// RecoveryIdentity derives the key pair of a restoration secret.
func RecoveryIdentity(secret []byte) (*identity.Identity, error) {
	if len(secret) != secretSize {
		return nil, errors.New("vault: restoration secret must be 32 bytes")
	}
	salt := []byte(brand.RecoveryPrefix)
	ed, err := hkdf.Key(sha256.New, secret, salt, "ed25519", 32)
	if err != nil {
		return nil, err
	}
	ml, err := hkdf.Key(sha256.New, secret, salt, "mldsa65", 32)
	if err != nil {
		return nil, err
	}
	return identity.FromSeeds(ed, ml)
}

// Record returns the public record of a sheet: its recovery public keys
// and the folder keys it covers.
func Record(s *pb.RecoverySheet) (*pb.RecoveryRecord, error) {
	id, err := RecoveryIdentity(s.Secret)
	if err != nil {
		return nil, err
	}
	r := &pb.RecoveryRecord{Ed25519Public: EdPublic(id), MldsaPublic: id.MLPublic(), CreatedNs: s.CreatedNs}
	for _, f := range s.Folders {
		for _, k := range f.Keys {
			key, err := NewKey(f.Id, k.Generation, k.Key)
			if err != nil {
				return nil, err
			}
			r.Keys = append(r.Keys, &pb.CoveredKey{Folder: f.Id, KeyId: key.ID})
		}
	}
	return r, nil
}

// EdPublic returns the Ed25519 public key of an identity as bytes.
func EdPublic(id *identity.Identity) []byte { return bytes.Clone(id.EdPublic()) }

func proofMessage(ekm []byte) []byte {
	m := make([]byte, 0, len(brand.RecoveryPrefix)+1+len(ekm))
	m = append(m, brand.RecoveryPrefix...)
	m = append(m, 0)
	return append(m, ekm...)
}

// Proof proves knowledge of a restoration secret on the channel whose
// exported keying material is ekm.
func Proof(secret, ekm []byte) ([]byte, error) {
	id, err := RecoveryIdentity(secret)
	if err != nil {
		return nil, err
	}
	sig, err := id.SignDual(brand.RecoveryPrefix, proofMessage(ekm))
	if err != nil {
		return nil, err
	}
	return marshal(&pb.RecoveryProof{Ed25519Public: EdPublic(id), SigEd25519: sig.Ed25519, SigMldsa: sig.MLDSA})
}

// ErrBadProof means a recovery proof is absent, unknown or invalid.
var ErrBadProof = errors.New("invalid recovery proof")

// VerifyProof checks a recovery proof against the known records and returns
// the record it matches.
func VerifyProof(records []*pb.RecoveryRecord, proof, ekm []byte) (*pb.RecoveryRecord, error) {
	if len(proof) == 0 {
		return nil, ErrBadProof
	}
	p := &pb.RecoveryProof{}
	if err := proto.Unmarshal(proof, p); err != nil {
		return nil, ErrBadProof
	}
	for _, r := range records {
		if !bytes.Equal(r.Ed25519Public, p.Ed25519Public) {
			continue
		}
		err := identity.VerifyDual(r.Ed25519Public, r.MldsaPublic, brand.RecoveryPrefix, proofMessage(ekm),
			identity.DualSignature{Ed25519: p.SigEd25519, MLDSA: p.SigMldsa})
		if err != nil {
			return nil, ErrBadProof
		}
		return r, nil
	}
	return nil, ErrBadProof
}

// ValidRecord checks the shape of a record received from a peer.
func ValidRecord(r *pb.RecoveryRecord) bool {
	if len(r.GetEd25519Public()) != 32 || len(r.MldsaPublic) != 1952 || len(r.Keys) > 4096 {
		return false
	}
	for _, k := range r.Keys {
		if len(k.KeyId) != KeyIDSize || k.Folder == "" {
			return false
		}
	}
	return true
}

// MergeRecords adds records to a set, keeping the most recent MaxRecords
// and one record per public key. It reports whether the set changed.
func MergeRecords(set []*pb.RecoveryRecord, add ...*pb.RecoveryRecord) ([]*pb.RecoveryRecord, bool) {
	out := slices.Clone(set)
	for _, r := range add {
		if !ValidRecord(r) {
			continue
		}
		i := slices.IndexFunc(out, func(o *pb.RecoveryRecord) bool { return bytes.Equal(o.Ed25519Public, r.Ed25519Public) })
		if i >= 0 {
			continue
		}
		out = append(out, proto.Clone(r).(*pb.RecoveryRecord))
	}
	slices.SortStableFunc(out, func(a, b *pb.RecoveryRecord) int {
		switch {
		case a.CreatedNs > b.CreatedNs:
			return -1
		case a.CreatedNs < b.CreatedNs:
			return 1
		}
		return bytes.Compare(a.Ed25519Public, b.Ed25519Public)
	})
	if len(out) > MaxRecords {
		out = out[:MaxRecords]
	}
	// Changed only if the kept set differs: a record added then dropped as
	// the oldest changes nothing (and must not be sent around again).
	changed := !slices.EqualFunc(out, set, func(a, b *pb.RecoveryRecord) bool { return bytes.Equal(a.Ed25519Public, b.Ed25519Public) })
	if !changed {
		return set, false
	}
	return out, true
}

// Covers reports whether a record covers a folder key.
func Covers(records []*pb.RecoveryRecord, folder string, keyID []byte) bool {
	for _, r := range records {
		for _, k := range r.Keys {
			if k.Folder == folder && bytes.Equal(k.KeyId, keyID) {
				return true
			}
		}
	}
	return false
}

// NewSheet assembles a sheet; created is its production time.
func NewSheet(secret []byte, folders []*pb.SheetFolder, nodes []*pb.SheetNode, created time.Time) *pb.RecoverySheet {
	return &pb.RecoverySheet{Secret: bytes.Clone(secret), Folders: folders, Nodes: nodes, CreatedNs: created.UnixNano()}
}
