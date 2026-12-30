package vault

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"testing"
	"time"

	"hlekkr/core/identity"
	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

// onFetch calls a function before it serves a block.
type onFetch struct {
	src
	fn func(id []byte)
}

func (o onFetch) FetchSealed(ctx context.Context, d []identity.DeviceID, folder string, id []byte, size uint32) ([]byte, error) {
	o.fn(id)
	return o.src.FetchSealed(ctx, d, folder, id, size)
}

// The other devices learn what a node adopted without waiting for the end of
// a pull, not even for that of the file being received, which may be the work
// of hours.
func TestLongPullAnnouncesAsItGoes(t *testing.T) {
	st := newStore(t)
	clock := testNow
	announced := 0
	f := NewFolder(st.Store, func() time.Time { return clock }, func(e Event) {
		if e.Type == "vault-updated" {
			announced += e.Count
		}
	})
	k := testKey(t, "f", 1, 1)
	dev := identity.ComputeID([]byte("a"), nil)

	// Entries are taken in the order of their file IDs: the large file is
	// the last one.
	const files = 10
	names := make([]string, files)
	last := 0
	for i := range names {
		names[i] = fmt.Sprint("file ", i)
		if bytes.Compare(k.FileID(names[i]), k.FileID(names[last])) > 0 {
			last = i
		}
	}
	all := src{}
	var large src
	var entries []*pb.SealedFile
	for i, name := range names {
		data := []byte(name)
		if i == last {
			data = bytes.Repeat([]byte("large file "), 3*index.BlockSize/11)
			large = blocksOf(t, k, data)
		}
		_, sf := sealedFile(t, k, name, data, 1)
		sf.Sequence = uint64(i + 1)
		entries = append(entries, sf)
		maps.Copy(all, blocksOf(t, k, data))
	}
	if _, err := f.ApplyRemote(dev, []byte("A"), nil, entries); err != nil {
		t.Fatal(err)
	}

	received := 0
	s, err := f.Pull(context.Background(), onFetch{all, func(id []byte) {
		if large[string(id)] == nil {
			return
		}
		if received++; received > 1 && announced != files-1 {
			t.Errorf("block %d of the large file: %d files announced of the %d adopted", received, announced, files-1)
		}
		clock = clock.Add(announceEvery)
	}})
	if err != nil || s.Applied != files || received < 3 {
		t.Fatalf("pull %+v (%v), %d blocks of the large file", s, err, received)
	}
	if announced != files {
		t.Fatalf("%d files announced in the end, want %d", announced, files)
	}
}
