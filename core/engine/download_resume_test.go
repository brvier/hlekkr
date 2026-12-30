package engine

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"io/fs"
	"slices"
	"testing"
	"time"

	"hlekkr/core/identity"
	"hlekkr/core/index"
)

// breakingSource gives some blocks, then nothing any more.
type breakingSource struct {
	*source
	left   int
	broken func() ([]byte, error)
}

func (s *breakingSource) Fetch(ctx context.Context, devs []identity.DeviceID, folder, name string, off int64, size uint32, hash []byte) ([]byte, error) {
	if s.left == 0 {
		return s.broken()
	}
	s.left--
	return s.source.Fetch(ctx, devs, folder, name, off, size, hash)
}

// A download that stops half-way goes on from where it was, whatever stopped
// it: a file of several gigabytes would never arrive over a connection that
// does not last as long as it.
func TestStoppedDownloadAsksOnlyForTheRest(t *testing.T) {
	const blocks, received = 8, 3
	errGone := errors.New("the device left")
	leaves := func() ([]byte, error) { return nil, errGone }
	restart := func(b *tnode) { b.db.Close(); b.open() }
	for what, tc := range map[string]struct {
		broken func() ([]byte, error)
		then   func(b *tnode)
		again  int // blocks received before, asked for again
	}{
		"the connection breaks":                          {broken: leaves, then: func(*tnode) {}},
		"the connection breaks, the daemon is restarted": {broken: leaves, then: restart},
		"the daemon is killed":                           {broken: func() ([]byte, error) { panic(errGone) }, then: restart},
		"a received block is damaged meanwhile": {broken: leaves, again: 1, then: func(b *tnode) {
			restart(b)
			damage(b, index.BlockSize+7)
		}},
	} {
		t.Run(what, func(t *testing.T) {
			clock := &testClock{t: time.Unix(1700000000, 0)}
			a := newNode(t, "a", clock, Config{})
			b := newNode(t, "b", clock, Config{MaxBlockParallelism: 1})
			big := make([]byte, index.BlockSize*(blocks-1)+11)
			for i := range big {
				big[i] = byte(i*7) ^ byte(i/index.BlockSize)
			}
			a.fs.WriteFile("big.bin", big, clock.now())
			a.scan()
			send(t, a, b)
			func() {
				defer func() {
					if r := recover(); r != nil && r != errGone {
						panic(r)
					}
				}()
				b.f.Pull(context.Background(), &breakingSource{source: newSource(a), left: received, broken: tc.broken})
			}()
			if b.exists("big.bin") {
				t.Fatal("half a file was put in place")
			}
			tc.then(b)
			src := newSource(a)
			b.pull(src)
			if got, _ := b.fs.ReadFile("big.bin"); !bytes.Equal(got, big) {
				t.Fatal("the file is not the one of the other device")
			}
			if want := blocks - received + tc.again; src.calls != want {
				t.Errorf("%d blocks asked for after %d of %d were received, want %d", src.calls, received, blocks, want)
			}
		})
	}
}

// damage changes a byte of the unfinished download of n.
func damage(n *tnode, at int) {
	n.t.Helper()
	entries, err := n.fs.ReadDir(tmpDir)
	if err != nil || len(entries) == 0 {
		n.t.Fatalf("setup: %d unfinished downloads, %v", len(entries), err)
	}
	largest := slices.MaxFunc(entries, func(a, b fs.FileInfo) int { return cmp.Compare(a.Size(), b.Size()) })
	name := tmpDir + "/" + largest.Name()
	data, err := n.fs.ReadFile(name)
	if err != nil {
		n.t.Fatal(err)
	}
	data[at] ^= 1
	if err := n.fs.WriteFile(name, data, largest.ModTime()); err != nil {
		n.t.Fatal(err)
	}
}

// An unfinished download is kept for a while: its device may only be away for
// the week-end. Given up, it does not stay for ever.
func TestUnfinishedDownloadsAreKeptForAWhile(t *testing.T) {
	n := newNode(t, "n", &testClock{t: time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)}, Config{})
	const part = tmpDir + "/part.tmp"
	for _, content := range []string{"pa", "part"} { // what a second attempt adds to it
		if err := n.fs.WriteFile(part, []byte(content), n.clock.t); err != nil {
			t.Fatal(err)
		}
		for i := range 7 {
			if n.clean(); !n.exists(part) {
				t.Fatalf("%q: gone after %d days", content, i)
			}
			n.clock.t = n.clock.t.Add(day)
		}
	}
	if n.clean(); n.exists(part) {
		t.Fatal("still there after a week")
	}
}
