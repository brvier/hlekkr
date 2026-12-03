// Package index stores a folder's file index in SQLite (local entries,
// entries announced by each remote device, block locations) and implements
// version vectors. It holds data, not decisions: comparing indexes and
// deciding what to pull is the engine's job.
package index

import (
	"slices"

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

// Get returns the counter value of id in v (0 if absent).
func Get(v *pb.Vector, id uint64) uint64 {
	for _, c := range counters(v) {
		if c.Id == id {
			return c.Value
		}
	}
	return 0
}

// Compare compares a to b: Greater means a strictly dominates b.
func Compare(a, b *pb.Vector) Ordering {
	ca, cb := counters(a), counters(b)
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

// Normalize sorts counters by id and drops zero values, in place.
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
		out.Counters = append(out.Counters, &pb.Counter{Id: c.Id, Value: c.Value})
	}
	return out
}

// Update returns a copy of v where id's counter is incremented to
// max(current+1, now). Using wall-clock seconds as a floor keeps counters
// increasing even if a device's index is lost and rebuilt.
func Update(v *pb.Vector, id uint64, nowUnix int64) *pb.Vector {
	out := Clone(v)
	cur := Get(v, id)
	next := cur + 1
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
			m[c.Id] = max(m[c.Id], c.Value)
		}
	}
	out := &pb.Vector{}
	for id, val := range m {
		out.Counters = append(out.Counters, &pb.Counter{Id: id, Value: val})
	}
	return Normalize(out)
}
