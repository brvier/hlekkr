package index

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"hlekkr/core/protocol/pb"
)

// TestDeletionsSince: the deletions applied lately are counted, until the file
// is back or they are forgotten, and without reading the whole index.
func TestDeletionsSince(t *testing.T) {
	d, _ := openTest(t)
	now := time.Unix(1700000000, 0)
	put := func(name string, deleted bool, ctime int64) {
		t.Helper()
		err := d.Update(func(tx *Tx) error {
			return tx.PutLocalCtime(&pb.FileInfo{Name: name, Deleted: deleted, Version: ver(1)}, ctime)
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	count := func(since time.Time, want int) {
		t.Helper()
		if n, err := d.DeletionsSince(since); err != nil || n != want {
			t.Fatalf("since %v: %d, %v, want %d", since.Sub(now), n, err, want)
		}
	}
	put("live", false, now.UnixNano())
	put("deleted by the user", true, 0)
	put("excluded", false, -1)
	for i := range 3 {
		put(fmt.Sprint("deleted ", i), true, DeletedAt(now.Add(time.Duration(i)*time.Minute)))
	}
	count(now, 3)
	count(now.Add(-time.Hour), 3)
	count(now.Add(time.Second), 2)
	count(now.Add(2*time.Minute), 1)
	count(now.Add(time.Hour), 0)
	put("deleted 1", false, now.UnixNano())
	count(now, 2)

	var plan string
	var ignored any
	row := d.db.QueryRow(`EXPLAIN QUERY PLAN SELECT COUNT(*) FROM local WHERE ctime < -1 AND ctime <= ?`, DeletedAt(now))
	if err := row.Scan(&ignored, &ignored, &ignored, &plan); err != nil || !strings.Contains(plan, "local_deletions") {
		t.Fatalf("%q, %v", plan, err)
	}

	if err := d.Update((*Tx).ForgetDeletions); err != nil {
		t.Fatal(err)
	}
	count(now.Add(-time.Hour), 0)
	for name, want := range map[string]int64{"live": now.UnixNano(), "excluded": -1, "deleted 2": 0} {
		if _, ctime, err := d.LocalCtime(name); err != nil || ctime != want {
			t.Fatalf("%s: %d, %v, want %d", name, ctime, err, want)
		}
	}
}
