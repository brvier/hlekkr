package vault

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"hlekkr/core/fsys"
	"hlekkr/core/identity"
	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

// As TestWritesReachTheDisk of the index.
func TestStoreReachesTheDisk(t *testing.T) {
	st := newStore(t)
	for pragma, want := range map[string]int{"synchronous": 2, "fullfsync": 1, "checkpoint_fullfsync": 1} {
		var got int
		if err := st.db.QueryRow("PRAGMA " + pragma).Scan(&got); err != nil || got != want {
			t.Errorf("%s is %d, want %d (%v)", pragma, got, want, err)
		}
	}
}

// A node put back to an earlier state (a snapshot of its machine) gives none
// of the numbers it gave since, knows by any of them that it went back, and
// makes a new index that the trusted devices read from its start.
func TestStoreThatWentBack(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "node")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	clock := time.Unix(1_800_000_000, 0)
	var st *Store
	open := func() {
		t.Helper()
		clock = clock.Add(time.Minute)
		disk, err := fsys.NewBasicFS(dir)
		if err != nil {
			t.Fatal(err)
		}
		if st, err = OpenStore("f", filepath.Join(dir, "vault.db"), disk, index.Options{Synchronous: "OFF", Now: func() time.Time { return clock }}); err != nil {
			t.Fatal(err)
		}
	}
	defer func() { st.Close() }()
	dev, sent := identity.ComputeID([]byte("a"), nil), uint64(0)
	old, cur := testKey(t, "f", 1, 1), testKey(t, "f", 2, 2)
	give := func(k *Key, name string) uint64 {
		t.Helper()
		sent = keep(t, NewFolder(st, func() time.Time { return clock }, nil), dev, sent, k, name)
		return st.Sequence()
	}
	open()
	known := []uint64{give(old, "x"), give(cur, "x")}
	st.Close()
	copied, sentThen := filepath.Join(t.TempDir(), "copy"), sent
	if err := os.CopyFS(copied, os.DirFS(dir)); err != nil {
		t.Fatal(err)
	}
	open()
	forgotten := []uint64{give(cur, "y"), give(cur, "z")}

	st.Close()
	if err := errors.Join(os.RemoveAll(dir), os.CopyFS(dir, os.DirFS(copied))); err != nil {
		t.Fatal(err)
	}
	sent = sentThen
	open()
	for _, name := range []string{"u", "v", "w"} {
		n := give(cur, name)
		if slices.Contains(forgotten, n) {
			t.Errorf("number %d given twice", n)
		}
		known = append(known, n)
	}
	for _, n := range known {
		if lost, err := st.Lost(n); err != nil || lost {
			t.Errorf("number %d, which it gave, taken for a lost one (%v)", n, err)
		}
	}
	if ok, err := st.Renew(); err != nil || ok {
		t.Errorf("a new index without a reason (%v)", err)
	}
	for _, n := range forgotten {
		if lost, err := st.Lost(n); err != nil || !lost {
			t.Errorf("number %d, given then forgotten, goes unnoticed (%v)", n, err)
		}
	}
	id, last := st.IndexID(), st.Sequence()
	if ok, err := st.Renew(); err != nil || !ok {
		t.Fatalf("no new index: %v", err)
	}
	if bytes.Equal(st.IndexID(), id) || st.Sequence() != last {
		t.Fatalf("index %x, up to %d", st.IndexID(), st.Sequence())
	}
	// What a device asks from what it read before is refused.
	purge := &pb.VaultPurge{Generation: 2, KeepKeyId: cur.ID, ForgetKeyIds: [][]byte{old.ID}, IndexId: id, MaxSequence: last}
	if n, err := st.Purge(purge); n != 0 || !errors.As(err, new(PurgeRefused)) {
		t.Fatalf("purge from the older index: %d entries, %v", n, err)
	}
	id = st.IndexID()
	st.Close()
	open()
	if !bytes.Equal(st.IndexID(), id) {
		t.Fatal("the new index does not last")
	}
}
