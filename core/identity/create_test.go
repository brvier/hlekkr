package identity

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// Two daemons started together for the first time, by the session and by
// hand, agree on one identity: the other devices would no longer recognize
// the one that lost its own at its next start.
func TestFirstStartTwiceAtOnce(t *testing.T) {
	for range 20 {
		store := FileStore{Dir: filepath.Join(t.TempDir(), "state")}
		const n = 4
		var ids [n]*Identity
		var created [n]bool
		var errs [n]error
		var ready, done sync.WaitGroup
		ready.Add(1)
		for i := range n {
			done.Go(func() {
				ready.Wait()
				ids[i], created[i], errs[i] = LoadOrCreate(store)
			})
		}
		ready.Done()
		done.Wait()
		kept, again, err := LoadOrCreate(store)
		if err != nil || again {
			t.Fatalf("after them: created=%v err=%v", again, err)
		}
		news := 0
		for i := range n {
			if errs[i] != nil {
				t.Fatal(errs[i])
			}
			if ids[i].ID != kept.ID {
				t.Fatalf("a daemon runs with %s, the disk holds %s", ids[i].ID.Short(), kept.ID.Short())
			}
			if created[i] {
				news++
			}
		}
		if news != 1 {
			t.Fatalf("%d of them say the identity is new", news)
		}
	}
}

func TestCreateKeepsWhatIsThere(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	store := FileStore{Dir: dir}
	if err := store.Create("secret", []byte("first")); err != nil {
		t.Fatal(err)
	}
	if err := store.Create("secret", []byte("second")); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("second creation: %v", err)
	}
	if b, err := store.Load("secret"); err != nil || string(b) != "first" {
		t.Fatalf("holds %q, %v", b, err)
	}
	if err := store.Save("secret", []byte("third")); err != nil {
		t.Fatal(err)
	}
	if b, err := store.Load("secret"); err != nil || string(b) != "third" {
		t.Fatalf("after Save, holds %q, %v", b, err)
	}
	if left, err := os.ReadDir(dir); err != nil || len(left) != 1 {
		t.Fatalf("%d files left, %v", len(left), err)
	}
}
