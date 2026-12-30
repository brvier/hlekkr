package index

import (
	"fmt"
	"slices"
	"testing"
	"time"
)

// TestExpired: things are kept from the first time they are seen, or seen
// again after they changed or went away, across a restart, and whatever date
// they say they have. What is to go is known even when the disk is full.
func TestExpired(t *testing.T) {
	const day = 24 * time.Hour
	d, path := openTest(t)
	start := time.Unix(1700000000, 0)
	old := start.Add(-1000 * day)
	all := []Kept{{Name: "a", Date: old, For: 3 * day}, {Name: "b", Date: old, For: 3 * day}, {Name: "c", Date: old, For: 5 * day}}
	expect := func(on int, want ...string) {
		t.Helper()
		names, err := d.Expired(start.Add(time.Duration(on)*day), all)
		slices.Sort(names)
		if err != nil || !slices.Equal(names, want) {
			t.Fatalf("on day %d: %v, %v, want %v", on, names, err, want)
		}
	}
	expect(0)
	expect(1)
	all[1].Changed = 1
	expect(2)
	d.Close()
	d, err := Open(path, Options{Synchronous: "OFF"})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	expect(3, "a")
	if err := d.Update(func(tx *Tx) error { return tx.ForgetKept("a") }); err != nil {
		t.Fatal(err)
	}
	expect(4)                    // another one came under this name
	all, away := all[1:], all[0] // and is taken away
	expect(5, "b", "c")
	all = append(all, away) // and put back
	expect(6, "b", "c")
	expect(8, "b", "c") // two days are worth one
	expect(9, "b", "c")
	expect(10, "a", "b", "c")

	if _, err := d.db.Exec(`PRAGMA max_page_count=1`); err != nil { // no more than it has
		t.Fatal(err)
	}
	for i := range 5000 {
		all = append(all, Kept{Name: fmt.Sprint("new ", i), For: day})
	}
	names, err := d.Expired(start.Add(11*day), all)
	slices.Sort(names)
	if err == nil || !slices.Equal(names, []string{"a", "b", "c"}) {
		t.Fatalf("on a full disk: %v, %v", names, err)
	}
}
