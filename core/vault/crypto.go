// Package vault implements untrusted nodes (SPEC.md §14, docs/CRYPTO.md §6):
// folder keys, sealed index entries and encrypted blocks on the trusted
// side; the store and the puller of a node that keeps only ciphertext.
package vault

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/brand"
	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

const (
	// KeySize is the size of a folder key.
	KeySize = 32
	// KeyIDSize is the size of a key identifier.
	KeyIDSize = 16
	// FileIDSize is the size of an opaque file identifier.
	FileIDSize = 32
	// Overhead is what encryption adds to a block (the GCM tag).
	Overhead = 16
	// MaxBlockSize bounds an encrypted block.
	MaxBlockSize = index.BlockSize + Overhead
)

// ErrUnknownKey means an entry is sealed with a key this device does not
// have (yet): not a tampering.
var ErrUnknownKey = errors.New("sealed with an unknown folder key")

// ErrTampered means a sealed entry or an encrypted block failed a check.
var ErrTampered = errors.New("tampering detected")

func tampered(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrTampered, fmt.Sprintf(format, args...))
}

// Key is one folder key with its derived subkeys (docs/CRYPTO.md §6.1).
type Key struct {
	Folder     string
	Generation uint32
	// ID identifies the key in envelopes.
	ID   []byte
	raw  []byte
	name []byte
	data []byte
	meta cipher.AEAD
}

func info(label, folder string, gen uint32) string {
	b := make([]byte, 0, len(label)+len(folder)+6)
	b = append(b, label...)
	b = append(b, 0)
	b = append(b, folder...)
	b = append(b, 0)
	b = binary.BigEndian.AppendUint32(b, gen)
	return string(b)
}

// NewKey derives the subkeys of folder key k, generation gen.
func NewKey(folder string, gen uint32, k []byte) (*Key, error) {
	if len(k) != KeySize {
		return nil, errors.New("vault: folder key must be 32 bytes")
	}
	if gen == 0 {
		return nil, errors.New("vault: generation 0")
	}
	derive := func(label string, n int) ([]byte, error) {
		return hkdf.Key(sha256.New, k, []byte(brand.FolderKDFSalt), info(label, folder, gen), n)
	}
	key := &Key{Folder: folder, Generation: gen, raw: bytes.Clone(k)}
	var err error
	if key.ID, err = derive("id", KeyIDSize); err != nil {
		return nil, err
	}
	if key.name, err = derive("names", 32); err != nil {
		return nil, err
	}
	if key.data, err = derive("data", 32); err != nil {
		return nil, err
	}
	meta, err := derive("meta", 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(meta)
	if err != nil {
		return nil, err
	}
	if key.meta, err = cipher.NewGCMWithRandomNonce(block); err != nil {
		return nil, err
	}
	return key, nil
}

// Raw returns the folder key itself.
func (k *Key) Raw() []byte { return bytes.Clone(k.raw) }

// FileID is the opaque identifier of a path (docs/CRYPTO.md §6.2).
func (k *Key) FileID(name string) []byte {
	m := hmac.New(sha256.New, k.name)
	m.Write([]byte(name))
	return m.Sum(nil)
}

func (k *Key) blockAEAD(h []byte) (cipher.AEAD, error) {
	m := hmac.New(sha256.New, k.data)
	m.Write(h)
	block, err := aes.NewCipher(m.Sum(nil))
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

var zeroNonce = make([]byte, 12)

// EncryptBlock encrypts plaintext block p of hash h (docs/CRYPTO.md §6.3)
// and returns the ciphertext and its ID.
func (k *Key) EncryptBlock(h, p []byte) (c, id []byte, err error) {
	if hp := sha256.Sum256(p); !bytes.Equal(hp[:], h) {
		return nil, nil, errors.New("vault: block does not match its hash")
	}
	aead, err := k.blockAEAD(h)
	if err != nil {
		return nil, nil, err
	}
	c = aead.Seal(nil, zeroNonce, p, []byte(brand.BlockAD))
	sum := sha256.Sum256(c)
	return c, sum[:], nil
}

// DecryptBlock checks and decrypts an encrypted block: ciphertext hash,
// GCM tag, plaintext hash.
func (k *Key) DecryptBlock(h, id, c []byte) ([]byte, error) {
	if sum := sha256.Sum256(c); !bytes.Equal(sum[:], id) {
		return nil, tampered("encrypted block does not match its ID")
	}
	aead, err := k.blockAEAD(h)
	if err != nil {
		return nil, err
	}
	p, err := aead.Open(nil, zeroNonce, c, []byte(brand.BlockAD))
	if err != nil {
		return nil, tampered("encrypted block fails authentication")
	}
	if hp := sha256.Sum256(p); !bytes.Equal(hp[:], h) {
		return nil, tampered("decrypted block does not match its hash")
	}
	return p, nil
}

func marshal(m proto.Message) ([]byte, error) {
	return proto.MarshalOptions{Deterministic: true}.Marshal(m)
}

// Seal seals an index entry (docs/CRYPTO.md §6.4). Every block of fi must
// carry its encrypted ID (EncryptedHash). The result carries fi's sequence.
func (k *Key) Seal(fi *pb.FileInfo) (*pb.SealedFile, error) {
	env := &pb.Envelope{
		Folder:     k.Folder,
		FileId:     k.FileID(fi.Name),
		Generation: k.Generation,
		KeyId:      bytes.Clone(k.ID),
		Version:    index.Normalize(index.Clone(fi.Version)),
		Deleted:    fi.Deleted,
	}
	for i, b := range fi.Blocks {
		if len(b.EncryptedHash) != sha256.Size {
			return nil, fmt.Errorf("vault: block %d of %s has no encrypted ID", i, fi.Name)
		}
		env.Blocks = append(env.Blocks, &pb.EncryptedBlock{Id: bytes.Clone(b.EncryptedHash), Size: b.Size + Overhead})
	}
	envBytes, err := marshal(env)
	if err != nil {
		return nil, err
	}
	plain := proto.Clone(fi).(*pb.FileInfo)
	plain.Sequence = 0
	plain.Invalid = false
	plain.Version = env.Version
	pt, err := marshal(plain)
	if err != nil {
		return nil, err
	}
	return &pb.SealedFile{Envelope: envBytes, Sealed: k.meta.Seal(nil, nil, pt, envBytes), Sequence: fi.Sequence}, nil
}

// Keyring holds every known key of a folder.
type Keyring struct {
	Folder string
	keys   []*Key
}

// NewKeyring builds a keyring; keys of other folders are ignored.
func NewKeyring(folder string, keys []*Key) *Keyring {
	r := &Keyring{Folder: folder}
	for _, k := range keys {
		if k != nil && k.Folder == folder {
			r.keys = append(r.keys, k)
		}
	}
	return r
}

// Keys lists the keys.
func (r *Keyring) Keys() []*Key {
	if r == nil {
		return nil
	}
	return slices.Clone(r.keys)
}

// Outranks is the order that designates the current key: highest generation,
// then smallest key (docs/CRYPTO.md §6.1). It does not depend on the other
// keys a device knows.
func (k *Key) Outranks(o *Key) bool {
	return k.Generation > o.Generation || (k.Generation == o.Generation && bytes.Compare(k.raw, o.raw) < 0)
}

// Current is the key that seals, the first in the order of Outranks. Nil if
// the ring is empty.
func (r *Keyring) Current() *Key {
	if r == nil {
		return nil
	}
	var cur *Key
	for _, k := range r.keys {
		if cur == nil || k.Outranks(cur) {
			cur = k
		}
	}
	return cur
}

// Find returns the key with this generation and ID, or nil.
func (r *Keyring) Find(gen uint32, id []byte) *Key {
	if r == nil {
		return nil
	}
	for _, k := range r.keys {
		if k.Generation == gen && bytes.Equal(k.ID, id) {
			return k
		}
	}
	return nil
}

// ByID returns the key with this ID, or nil.
func (r *Keyring) ByID(id []byte) *Key {
	if r == nil {
		return nil
	}
	for _, k := range r.keys {
		if bytes.Equal(k.ID, id) {
			return k
		}
	}
	return nil
}

// Opened is a verified, decrypted sealed entry; only its envelope when it
// could not be opened.
type Opened struct {
	File     *pb.FileInfo
	Envelope *pb.Envelope
	Key      *Key
}

// ParseEnvelope decodes and checks the envelope of a sealed entry for
// folder, as an untrusted node can (no key needed).
func ParseEnvelope(folder string, sf *pb.SealedFile) (*pb.Envelope, error) {
	env := &pb.Envelope{}
	if err := proto.Unmarshal(sf.GetEnvelope(), env); err != nil {
		return nil, fmt.Errorf("envelope: %w", err)
	}
	switch {
	case env.Folder != folder:
		return nil, errors.New("envelope of another folder")
	case len(env.FileId) != FileIDSize:
		return nil, errors.New("invalid file ID")
	case len(env.KeyId) != KeyIDSize:
		return nil, errors.New("invalid key ID")
	case env.Generation == 0:
		return nil, errors.New("generation 0")
	case len(env.GetVersion().GetCounters()) == 0:
		return nil, errors.New("empty version")
	case env.Deleted && len(env.Blocks) > 0:
		return nil, errors.New("blocks on a deleted entry")
	case len(sf.GetSealed()) < 28:
		return nil, errors.New("sealed entry too short")
	}
	if err := index.ValidateVector(env.Version); err != nil {
		return nil, err
	}
	for i, b := range env.Blocks {
		if len(b.Id) != sha256.Size || b.Size <= Overhead || b.Size > MaxBlockSize {
			return nil, fmt.Errorf("invalid encrypted block %d", i)
		}
	}
	return env, nil
}

// Unseal verifies and decrypts a sealed entry (docs/CRYPTO.md §6.4, checks 1
// to 5; the regression check needs the caller's history). The entry's
// sequence is copied into the result. With an error, the result still gives
// the envelope, or is nil if that is not valid either.
func (r *Keyring) Unseal(sf *pb.SealedFile) (*Opened, error) {
	env, err := ParseEnvelope(r.Folder, sf)
	if err != nil {
		return nil, tampered("%v", err)
	}
	closed := &Opened{Envelope: env}
	k := r.Find(env.Generation, env.KeyId)
	if k == nil {
		return closed, ErrUnknownKey
	}
	fi, err := k.open(sf, env)
	if err != nil {
		return closed, err
	}
	fi.Sequence = sf.Sequence
	fi.Invalid = false
	return &Opened{File: fi, Envelope: env, Key: k}, nil
}

// open decrypts a sealed entry and checks it against its envelope.
func (k *Key) open(sf *pb.SealedFile, env *pb.Envelope) (*pb.FileInfo, error) {
	pt, err := k.meta.Open(nil, nil, sf.Sealed, sf.Envelope)
	if err != nil {
		return nil, tampered("sealed entry fails authentication")
	}
	fi := &pb.FileInfo{}
	if err := proto.Unmarshal(pt, fi); err != nil {
		return nil, tampered("sealed entry does not decode")
	}
	if !hmac.Equal(k.FileID(fi.Name), env.FileId) {
		return nil, tampered("entry moved to another file")
	}
	if index.Compare(fi.Version, env.Version) != index.Equal || fi.Deleted != env.Deleted {
		return nil, tampered("envelope and entry disagree")
	}
	if len(fi.Blocks) != len(env.Blocks) {
		return nil, tampered("envelope and entry disagree on blocks")
	}
	for i, b := range fi.Blocks {
		e := env.Blocks[i]
		if !bytes.Equal(b.EncryptedHash, e.Id) || b.Size+Overhead != e.Size {
			return nil, tampered("envelope and entry disagree on block %d", i)
		}
	}
	return fi, nil
}
