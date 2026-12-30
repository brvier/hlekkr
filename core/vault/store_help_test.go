package vault

import (
	"math"
	"time"

	"hlekkr/core/protocol/pb"
)

// PutBlock stores a block by itself, as a batch of one, for an entry that no
// purge refuses.
func (s *Store) PutBlock(id, data []byte, now time.Time) error {
	b := newBatch(s, now)
	if err := b.putBlock(id, data, &pb.Envelope{Generation: math.MaxUint32}); err != nil {
		return err
	}
	_, err := b.record(now)
	return err
}

// Commit adopts an entry by itself, as a batch of one.
func (s *Store) Commit(sf *pb.SealedFile, env *pb.Envelope, now time.Time) (uint64, error) {
	b := newBatch(s, now)
	b.entries = []Candidate{{File: sf, Envelope: env}}
	_, err := b.record(now)
	return s.Sequence(), err
}
