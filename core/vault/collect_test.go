package vault

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"hlekkr/core/fsys"
	"hlekkr/core/index"
)

// grow runs the collections of a node that has been on for so long at testNow,
// one a day but the last, so that what nothing uses since then is to go at that
// one. It returns the number of blocks deleted.
func grow(t *testing.T, st *Store, retention time.Duration) (deleted int) {
	t.Helper()
	for at := testNow.Add(-retention); at.Before(testNow); at = at.Add(24 * time.Hour) {
		n, err := st.GC(at, retention)
		if err != nil {
			t.Fatal(err)
		}
		deleted += n
	}
	return deleted
}

// TestCollectionAndAWrongDate: a node whose date is wrong for a while keeps
// what is not used any more for the time it has to, no less and hardly more.
// So does one that was updated, for what the earlier version dated.
func TestCollectionAndAWrongDate(t *testing.T) {
	const day, retention = 24 * time.Hour, 365
	open := func(t *testing.T, path string) *Store {
		st, err := OpenStore("f", path, fsys.NewMemFS("node", testClock), index.Options{Now: testClock})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { st.Close() })
		return st
	}
	put := func(t *testing.T, st *Store, content string, at time.Time) {
		t.Helper()
		for id, data := range blocksOf(t, testKey(t, "f", 1, 1), []byte(content)) {
			if err := st.PutBlock([]byte(id), data, at); err != nil {
				t.Fatal(err)
			}
		}
	}
	// collected returns after how many collections, one a day, each block went.
	collected := func(t *testing.T, st *Store, now time.Time, blocks int) (days []int) {
		t.Helper()
		for i := 0; len(days) < blocks; i++ {
			n, err := st.GC(now.Add(time.Duration(i)*day), retention*day)
			if err != nil || i > 1000 {
				t.Fatalf("day %d: %v, gone on days %v", i, err, days)
			}
			for range n {
				days = append(days, i)
			}
		}
		return days
	}
	for name, off := range map[string]time.Duration{"a year ahead": 366 * day, "years late": -11 * 366 * day, "right": 0} {
		t.Run(name, func(t *testing.T) {
			st := open(t, filepath.Join(t.TempDir(), "vault.db"))
			put(t, st, "before", testNow)
			if n, err := st.GC(testNow, retention*day); err != nil || n != 0 {
				t.Fatalf("setup: %d, %v", n, err)
			}
			put(t, st, "meanwhile", testNow.Add(off))
			if n, err := st.GC(testNow.Add(off), retention*day); err != nil || n != 0 {
				t.Fatalf("%d blocks deleted, %v", n, err)
			}
			if days := collected(t, st, testNow, 2); days[0] < retention-1 || days[1] > retention+1 {
				t.Errorf("deleted on days %v", days)
			}
		})
	}
	t.Run("updated", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "vault.db")
		st := open(t, path)
		for content, age := range map[string]int{"a year old": 365, "old": 1000, "recent": 100, "dated ahead": -1000} {
			put(t, st, content, testNow.Add(-time.Duration(age)*day))
		}
		st.Close()
		raw, err := sql.Open("sqlite3", "file:"+path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := raw.Exec(`DELETE FROM meta WHERE key='clock'`); err != nil {
			t.Fatal(err)
		}
		raw.Close()
		st, err = OpenStore("f", path, st.fs, index.Options{Now: testClock})
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		if days := collected(t, st, testNow, 4); days[0] != 7 || days[1] != 7 || days[2] != 265 || days[3] != 365 {
			t.Errorf("deleted on days %v", days)
		}
	})
}
