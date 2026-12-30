package vault

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"hlekkr/core/identity"
	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

// What a node reads of its entries at once is bounded in bytes too: that of
// a large file grows with its size.
func TestPagesOfEntriesAreBoundedInBytes(t *testing.T) {
	st := newStore(t)
	f := NewFolder(st.Store, time.Now, nil)
	k := testKey(t, "f", 1, 1)
	const n = 20
	var files []*pb.SealedFile
	for i := range n {
		sf, err := k.Seal(&pb.FileInfo{Name: fmt.Sprintf("f%02d", i), Type: pb.FileType_SYMLINK, SymlinkTarget: strings.Repeat("x", 300<<10),
			Sequence: uint64(i + 1), Version: index.Update(nil, 1, int64(i))})
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, sf)
	}
	if _, err := f.ApplyRemote(identity.ComputeID([]byte("a"), nil), []byte("A"), nil, files); err != nil {
		t.Fatal(err)
	}
	if s, err := f.Pull(context.Background(), src{}); err != nil || s.Applied != n {
		t.Fatalf("pull: %+v, %v", s, err)
	}
	met, seq := 0, uint64(0)
	for {
		page, err := st.LocalSince(seq, 1000)
		if err != nil {
			t.Fatal(err)
		}
		if len(page) == 0 {
			break
		}
		if len(page) > 4 {
			t.Errorf("a page of %d entries of 300 KiB", len(page))
		}
		for _, sf := range page {
			if sf.Sequence <= seq {
				t.Fatalf("entry %d after %d", sf.Sequence, seq)
			}
			seq = sf.Sequence
			met++
		}
	}
	if met != n {
		t.Errorf("%d entries met, want %d", met, n)
	}
}
