package vault

import (
	"context"
	"testing"
	"time"

	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
)

// The state of a vault is asked for every few seconds, and counting reads
// three tables whole: it is done again only when the store changed.
func TestStatusCountsOnlyWhatChanged(t *testing.T) {
	st := newStore(t)
	f := NewFolder(st.Store, testClock, nil)
	k := testKey(t, "f", 1, 1)
	dev := identity.ComputeID([]byte("a"), nil)
	needed := func() int {
		t.Helper()
		s, err := f.Status()
		if err != nil {
			t.Fatal(err)
		}
		return s.Needed
	}
	// While the store changes, a count may be a little late.
	eventually := func(want int) {
		t.Helper()
		for deadline := time.Now().Add(30 * time.Second); needed() != want; time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%d entries needed, want %d", needed(), want)
			}
		}
	}
	eventually(0)
	_, sf := sealedFile(t, k, "a", []byte("a"), 1)
	sf.Sequence = 1
	if _, err := f.ApplyRemote(dev, []byte("A"), nil, []*pb.SealedFile{sf}); err != nil {
		t.Fatal(err)
	}
	eventually(1)

	// Behind the store's back: only a new count would see it.
	if _, err := st.db.Exec(`INSERT INTO need(file_id, bytes) VALUES ('other', 1)`); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if n := needed(); n != 1 {
		t.Fatalf("counted again although nothing changed: %d needed", n)
	}
	if _, err := st.db.Exec(`DELETE FROM need WHERE file_id='other'`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Pull(context.Background(), blocksOf(t, k, []byte("a"))); err != nil {
		t.Fatal(err)
	}
	eventually(0)
}
