package vault

import (
	"bytes"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"slices"
	"time"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/brand"
	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
)

// Recovery sheets (docs/CRYPTO.md §6.7): what they hold, and the proof they
// give to a node. Their text is in sheettext.go.

// MaxRecords bounds the recovery records a device keeps, maxHolders the nodes
// noted for one that does not say which nodes its sheet lists.
const (
	MaxRecords = 16
	maxHolders = 64
)

const secretSize = 32

// NewSecret returns a fresh restoration secret.
func NewSecret() ([]byte, error) {
	s := make([]byte, secretSize)
	_, err := rand.Read(s)
	return s, err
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

// Record returns the public record of a sheet: its recovery public keys, the
// folder keys it covers and the nodes it lists.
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
	for _, n := range s.Nodes {
		r.Nodes = append(r.Nodes, bytes.Clone(n.DeviceId))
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
	if len(r.GetEd25519Public()) != 32 || len(r.MldsaPublic) != 1952 || len(r.Keys) > 4096 || len(r.Nodes) > 4096 {
		return false
	}
	for _, k := range r.Keys {
		if len(k.KeyId) != KeyIDSize || k.Folder == "" {
			return false
		}
	}
	for _, n := range r.Nodes {
		if _, err := identity.DeviceIDFromBytes(n); err != nil {
			return false
		}
	}
	return true
}

// MergeRecords adds records to a set, keeping the most recent MaxRecords
// and one record per public key, which has the nodes that any of its copies
// says to have it. It reports whether the set changed. The records of set are
// not modified.
func MergeRecords(set []*pb.RecoveryRecord, add ...*pb.RecoveryRecord) ([]*pb.RecoveryRecord, bool) {
	out := slices.Clone(set)
	for _, r := range add {
		if !ValidRecord(r) {
			continue
		}
		i := slices.IndexFunc(out, func(o *pb.RecoveryRecord) bool { return bytes.Equal(o.Ed25519Public, r.Ed25519Public) })
		if i < 0 {
			c := proto.Clone(r).(*pb.RecoveryRecord)
			c.HeldBy = nil
			i, out = len(out), append(out, c)
		}
		out[i] = withHolders(out[i], r.HeldBy)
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
	if slices.Equal(out, set) {
		return set, false
	}
	return out, true
}

// withHolders returns a record with more nodes known to have it, or the same
// one if that tells nothing new. What does not name a node of the sheet is left
// aside, and never makes the record invalid: a sheet would open nothing.
func withHolders(r *pb.RecoveryRecord, more *pb.DeviceList) *pb.RecoveryRecord {
	if more == nil {
		return r
	}
	ids := slices.Clone(r.GetHeldBy().GetIds())
	for _, id := range more.Ids {
		if _, err := identity.DeviceIDFromBytes(id); err == nil && !holds(ids, id) && len(ids) < maxHolders && (len(r.Nodes) == 0 || holds(r.Nodes, id)) {
			ids = append(ids, bytes.Clone(id))
		}
	}
	if r.HeldBy != nil && len(ids) == len(r.HeldBy.Ids) {
		return r
	}
	r = proto.Clone(r).(*pb.RecoveryRecord)
	r.HeldBy = &pb.DeviceList{Ids: ids}
	return r
}

func holds(ids [][]byte, id []byte) bool {
	return slices.ContainsFunc(ids, func(b []byte) bool { return bytes.Equal(b, id) })
}

// HeldBy reports whether a node is known to have a record. Nothing is known of
// one without this field, which comes from version 0.14.4 or before.
func HeldBy(r *pb.RecoveryRecord, node identity.DeviceID) bool {
	return holds(r.GetHeldBy().GetIds(), node[:])
}

// Covers reports whether a record covers a folder key.
func Covers(records []*pb.RecoveryRecord, folder string, keyID []byte) bool {
	return Covering(records, folder, keyID) != nil
}

// Covering returns the first record that covers a folder key: the latest one,
// as MergeRecords sorts them.
func Covering(records []*pb.RecoveryRecord, folder string, keyID []byte) *pb.RecoveryRecord {
	for _, r := range records {
		for _, k := range r.Keys {
			if k.Folder == folder && bytes.Equal(k.KeyId, keyID) {
				return r
			}
		}
	}
	return nil
}

// Listing returns the records of the sheets that list one of these nodes. One
// of an earlier version does not say which nodes its sheet lists: it is
// returned too.
func Listing(records []*pb.RecoveryRecord, nodes []identity.DeviceID) []*pb.RecoveryRecord {
	var out []*pb.RecoveryRecord
	for _, r := range records {
		if slices.ContainsFunc(nodes, func(id identity.DeviceID) bool { return Lists(r, id) }) {
			out = append(out, r)
		}
	}
	return out
}

// Lists reports whether the sheet of a record lists a node, as far as it says.
func Lists(r *pb.RecoveryRecord, node identity.DeviceID) bool {
	return len(r.Nodes) == 0 || holds(r.Nodes, node[:])
}

// NewSheet assembles a sheet; created is its production time.
func NewSheet(secret []byte, folders []*pb.SheetFolder, nodes []*pb.SheetNode, created time.Time) *pb.RecoverySheet {
	return &pb.RecoverySheet{Secret: bytes.Clone(secret), Folders: folders, Nodes: nodes, CreatedNs: created.UnixNano()}
}
