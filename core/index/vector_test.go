package index

import (
	"testing"

	"hlekkr/core/protocol/pb"
)

func vec(pairs ...uint64) *pb.Vector {
	v := &pb.Vector{}
	for i := 0; i+1 < len(pairs); i += 2 {
		v.Counters = append(v.Counters, &pb.Counter{Id: pairs[i], Value: pairs[i+1]})
	}
	return Normalize(v)
}

func TestCompare(t *testing.T) {
	cases := []struct {
		a, b *pb.Vector
		want Ordering
	}{
		{vec(), vec(), Equal},
		{nil, vec(), Equal},
		{vec(1, 1), vec(), Greater},
		{vec(), vec(1, 1), Lesser},
		{vec(1, 2, 2, 1), vec(1, 1, 2, 1), Greater},
		{vec(1, 2), vec(2, 1), Concurrent},
		{vec(1, 2, 3, 1), vec(1, 2, 2, 1), Concurrent},
		{vec(5, 1), vec(5, 1), Equal},
		{vec(1, 1, 9, 3), vec(9, 3), Greater},
	}
	for i, c := range cases {
		if got := Compare(c.a, c.b); got != c.want {
			t.Errorf("case %d: Compare = %v, want %v", i, got, c.want)
		}
		inverse := map[Ordering]Ordering{Equal: Equal, Greater: Lesser, Lesser: Greater, Concurrent: Concurrent}
		if got := Compare(c.b, c.a); got != inverse[c.want] {
			t.Errorf("case %d reversed: Compare = %v, want %v", i, got, inverse[c.want])
		}
	}
}

func TestUpdateAndMerge(t *testing.T) {
	v := Update(nil, 7, 0)
	if Get(v, 7) != 1 {
		t.Fatalf("Update from empty = %v", v)
	}
	v2 := Update(v, 7, 100)
	if Get(v2, 7) != 100 || Get(v, 7) != 1 {
		t.Fatalf("Update must use the clock floor and not mutate its input: %v %v", v, v2)
	}
	if Compare(v2, v) != Greater {
		t.Fatal("updated vector must dominate")
	}
	a := vec(1, 3, 2, 1)
	b := vec(2, 4, 3, 1)
	m := Merge(a, b)
	if Compare(m, a) != Greater || Compare(m, b) != Greater {
		t.Fatalf("merge must dominate both: %v", m)
	}
	if !VectorEqual(Merge(a, b), Merge(b, a)) || !VectorEqual(Merge(m, a), m) {
		t.Fatal("merge must be commutative and idempotent")
	}
}
