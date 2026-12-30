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

func TestValidateVectorCanonicalForm(t *testing.T) {
	valid := &pb.Vector{Counters: []*pb.Counter{
		{Id: 1, Value: 1},
		{Id: 2, Value: 2},
	}}
	if err := ValidateVector(valid); err != nil {
		t.Fatalf("valid vector rejected: %v", err)
	}
	if err := ValidateVector(nil); err != nil {
		t.Fatalf("nil vector rejected: %v", err)
	}

	cases := []struct {
		name   string
		vector *pb.Vector
	}{
		{"duplicate", &pb.Vector{Counters: []*pb.Counter{{Id: 1, Value: 1}, {Id: 1, Value: 2}}}},
		{"unsorted", &pb.Vector{Counters: []*pb.Counter{{Id: 2, Value: 1}, {Id: 1, Value: 1}}}},
		{"zero", &pb.Vector{Counters: []*pb.Counter{{Id: 1, Value: 0}}}},
		{"nil counter", &pb.Vector{Counters: []*pb.Counter{nil}}},
		{"endless", manyCounters(10_001)},
	}
	if err := ValidateVector(manyCounters(10_000)); err != nil {
		t.Fatalf("vector of a file changed by many indexes rejected: %v", err)
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateVector(tc.vector); err == nil {
				t.Fatal("malformed vector accepted")
			}
		})
	}
}

func manyCounters(n int) *pb.Vector {
	v := &pb.Vector{}
	for i := range n {
		v.Counters = append(v.Counters, &pb.Counter{Id: uint64(i), Value: 1})
	}
	return v
}

func TestCompareCanonicalizesMalformedVectors(t *testing.T) {
	cases := []struct {
		name string
		got  *pb.Vector
		want *pb.Vector
	}{
		{
			name: "unsorted and duplicate",
			got: &pb.Vector{Counters: []*pb.Counter{
				{Id: 2, Value: 1},
				{Id: 1, Value: 2},
				{Id: 1, Value: 3},
			}},
			want: vec(1, 3, 2, 1),
		},
		{
			name: "zero values",
			got:  &pb.Vector{Counters: []*pb.Counter{{Id: 1, Value: 0}, {Id: 2, Value: 1}}},
			want: vec(2, 1),
		},
		{
			name: "nil counter",
			got:  &pb.Vector{Counters: []*pb.Counter{nil, {Id: 1, Value: 2}, {Id: 2, Value: 1}}},
			want: vec(1, 2, 2, 1),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Compare(tc.got, tc.want); got != Equal {
				t.Fatalf("Compare(malformed, canonical) = %v, want equal", got)
			}
			if got := Compare(tc.want, tc.got); got != Equal {
				t.Fatalf("Compare(canonical, malformed) = %v, want equal", got)
			}
		})
	}
}

func TestUpdateNormalizesAndDoesNotWrap(t *testing.T) {
	malformed := &pb.Vector{Counters: []*pb.Counter{
		{Id: 2, Value: 1},
		{Id: 1, Value: 2},
		{Id: 1, Value: 3},
	}}
	updated := Update(malformed, 1, 0)
	if err := ValidateVector(updated); err != nil {
		t.Fatalf("Update returned a non-canonical vector: %v", err)
	}
	if got := Get(updated, 1); got != 4 {
		t.Fatalf("updated counter = %d, want 4", got)
	}
	max := &pb.Vector{Counters: []*pb.Counter{{Id: 1, Value: ^uint64(0)}}}
	if got := Get(Update(max, 1, 0), 1); got != ^uint64(0) {
		t.Fatalf("counter wrapped at uint64 limit: %d", got)
	}
}
