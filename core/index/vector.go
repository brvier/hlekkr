// Package index stores a folder's file index in SQLite (local entries,
// entries announced by each remote device, block locations) and implements
// version vectors. It holds data, not decisions: comparing indexes and
// deciding what to pull is the engine's job.
package index

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"slices"

	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
)

// Ordering is the result of comparing two version vectors.
type Ordering int

const (
	Equal Ordering = iota
	Greater
	Lesser
	Concurrent
)

func (o Ordering) String() string {
	switch o {
	case Equal:
		return "equal"
	case Greater:
		return "greater"
	case Lesser:
		return "lesser"
	default:
		return "concurrent"
	}
}

func counters(v *pb.Vector) []*pb.Counter {
	if v == nil {
		return nil
	}
	return v.Counters
}

// maxCounters bounds a version vector, which has one counter for each index
// that changed the file. A device passes on what it received with a counter
// of its own added: an entry must not grow past what the others take.
const maxCounters = 10_000

// ValidateVector checks the canonical wire representation of a version
// vector. Empty vectors are structurally valid; callers decide whether a
// version is required for the entry being validated.
func ValidateVector(v *pb.Vector) error {
	if v == nil {
		return nil
	}
	if n := len(v.Counters); n > maxCounters {
		return fmt.Errorf("version with %d counters", n)
	}
	var previous uint64
	for i, c := range v.Counters {
		if c == nil {
			return fmt.Errorf("nil counter %d", i)
		}
		if c.Value == 0 {
			return fmt.Errorf("zero counter %d", i)
		}
		if i > 0 && c.Id <= previous {
			if c.Id == previous {
				return fmt.Errorf("duplicate counter id %d", c.Id)
			}
			return fmt.Errorf("unsorted counter id %d", c.Id)
		}
		previous = c.Id
	}
	return nil
}

// canonicalCounters returns the wire counters when they are already
// canonical, and otherwise returns a normalized copy. In particular, Compare
// remains safe for data written by an older or a malformed implementation.
func canonicalCounters(v *pb.Vector) []*pb.Counter {
	if ValidateVector(v) == nil {
		return counters(v)
	}
	return counters(Normalize(Clone(v)))
}

// Get returns the counter value of id in v (0 if absent). If a malformed
// vector contains the same id more than once, the highest value wins.
func Get(v *pb.Vector, id uint64) uint64 {
	var value uint64
	for _, c := range counters(v) {
		if c != nil && c.Id == id {
			value = max(value, c.Value)
		}
	}
	return value
}

// Compare compares a to b: Greater means a strictly dominates b.
func Compare(a, b *pb.Vector) Ordering {
	ca, cb := canonicalCounters(a), canonicalCounters(b)
	aGreater, bGreater := false, false
	i, j := 0, 0
	for i < len(ca) || j < len(cb) {
		var ida, idb uint64 = ^uint64(0), ^uint64(0)
		var va, vb uint64
		if i < len(ca) {
			ida = ca[i].Id
		}
		if j < len(cb) {
			idb = cb[j].Id
		}
		switch {
		case i < len(ca) && (j >= len(cb) || ida < idb):
			va = ca[i].Value
			i++
		case j < len(cb) && (i >= len(ca) || idb < ida):
			vb = cb[j].Value
			j++
		default:
			va, vb = ca[i].Value, cb[j].Value
			i++
			j++
		}
		if va > vb {
			aGreater = true
		} else if vb > va {
			bGreater = true
		}
	}
	switch {
	case aGreater && bGreater:
		return Concurrent
	case aGreater:
		return Greater
	case bGreater:
		return Lesser
	default:
		return Equal
	}
}

// VectorEqual reports whether a and b are the same version.
func VectorEqual(a, b *pb.Vector) bool { return Compare(a, b) == Equal }

// Normalize sorts counters by id, drops nil and zero values, and merges
// duplicate ids by keeping the highest value, in place.
func Normalize(v *pb.Vector) *pb.Vector {
	if v == nil {
		return &pb.Vector{}
	}
	v.Counters = slices.DeleteFunc(v.Counters, func(c *pb.Counter) bool { return c == nil || c.Value == 0 })
	slices.SortFunc(v.Counters, func(x, y *pb.Counter) int {
		switch {
		case x.Id < y.Id:
			return -1
		case x.Id > y.Id:
			return 1
		}
		return 0
	})
	// Merge duplicate ids defensively, keeping the highest value.
	out := v.Counters[:0]
	for _, c := range v.Counters {
		if n := len(out); n > 0 && out[n-1].Id == c.Id {
			out[n-1].Value = max(out[n-1].Value, c.Value)
			continue
		}
		out = append(out, c)
	}
	v.Counters = out
	return v
}

// Clone returns a deep copy of v.
func Clone(v *pb.Vector) *pb.Vector {
	out := &pb.Vector{Counters: make([]*pb.Counter, 0, len(counters(v)))}
	for _, c := range counters(v) {
		if c == nil {
			continue
		}
		out.Counters = append(out.Counters, &pb.Counter{Id: c.Id, Value: c.Value})
	}
	return out
}

// CounterID names the counter that a device's local index increments: the
// first 8 bytes of SHA-256(label, device ID, index ID), docs/CRYPTO.md §1.
//
// The device alone would not do. One that starts again from a new index
// (folder removed and added again, state lost) does not know which versions
// of its own the others hold: with a single counter, whatever it finds on
// its disk, an old backup included, would count as newer than all of them,
// or as older if its clock is late, and nobody would see a conflict.
func CounterID(device identity.DeviceID, indexID []byte) uint64 {
	h := sha256.New()
	h.Write([]byte("version counter v1\x00"))
	h.Write(device[:])
	h.Write(indexID)
	return binary.BigEndian.Uint64(h.Sum(nil))
}

// Update returns a copy of v where id's counter is incremented to
// max(current+1, now), saturating instead of wrapping at the uint64 limit.
// Wall-clock seconds as a floor keep the counters of version 0.14.4 and
// before increasing, which a device kept from one index to the next.
func Update(v *pb.Vector, id uint64, nowUnix int64) *pb.Vector {
	out := Normalize(Clone(v))
	cur := Get(v, id)
	next := cur + 1
	if cur == ^uint64(0) {
		// A counter cannot wrap to zero: that would erase this device's
		// history and make later updates look older.
		next = cur
	}
	if nowUnix > 0 && uint64(nowUnix) > next {
		next = uint64(nowUnix)
	}
	for _, c := range out.Counters {
		if c.Id == id {
			c.Value = next
			return out
		}
	}
	out.Counters = append(out.Counters, &pb.Counter{Id: id, Value: next})
	return Normalize(out)
}

// Merge returns the element-wise maximum of the given vectors.
func Merge(vs ...*pb.Vector) *pb.Vector {
	m := map[uint64]uint64{}
	for _, v := range vs {
		for _, c := range counters(v) {
			if c == nil {
				continue
			}
			m[c.Id] = max(m[c.Id], c.Value)
		}
	}
	out := &pb.Vector{}
	for id, val := range m {
		out.Counters = append(out.Counters, &pb.Counter{Id: id, Value: val})
	}
	return Normalize(out)
}
