package index

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
)

// video is the entry of a file of n MiB: one hash per MiB. It is invalid so
// that its blocks are not indexed one by one, which is long.
func video(name string, n int) *pb.FileInfo {
	fi := &pb.FileInfo{Name: name, Size: int64(n) * BlockSize, Invalid: true}
	for i := range n {
		fi.Blocks = append(fi.Blocks, &pb.BlockInfo{Hash: fmt.Appendf(nil, "%-24s%08d", name, i), Size: BlockSize})
	}
	return fi
}

// An iteration holds a page in memory whatever the size of the files, not
// only whatever their number.
func TestPagesAreBoundedInBytes(t *testing.T) {
	d, _ := openTest(t)
	var dev identity.DeviceID
	dev[0] = 1
	var names []string
	if err := d.Update(func(tx *Tx) error {
		for i := range 60 {
			fi := video(fmt.Sprintf("v%02d", i), 1024)
			if i == 30 {
				fi = video(fi.Name, 30_000) // larger than a page by itself
			}
			names = append(names, fi.Name)
			if err := tx.PutLocal(fi); err != nil {
				return err
			}
			if i%2 == 0 {
				if _, err := tx.PutRemote(dev, NewBatch([]byte("idx"), nil, []*pb.FileInfo{proto.CloneOf(fi)})); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	check := func(what string, got []string, sizes [][]int) {
		t.Helper()
		if !slices.Equal(got, names) {
			t.Errorf("%s: met %v", what, got)
		}
		for i, page := range sizes {
			before := 0 // the last entry
			for _, n := range page[:max(len(page), 1)-1] {
				before += n
			}
			if before > pageBytes {
				t.Errorf("%s: page %d goes on after %d bytes", what, i, before)
			}
		}
	}

	var got []string
	var sizes [][]int
	for after, more := "", true; more; {
		var page []LocalEntry
		var err error
		if page, more, err = d.LocalAfter(after, 1000); err != nil {
			t.Fatal(err)
		}
		var s []int
		for _, e := range page {
			after = e.Info.Name
			got = append(got, after)
			s = append(s, proto.Size(e.Info))
		}
		sizes = append(sizes, s)
	}
	check("LocalAfter", got, sizes)

	got, sizes = nil, nil
	for seq := uint64(0); ; {
		page, err := d.LocalSince(seq, 1000)
		if err != nil {
			t.Fatal(err)
		}
		if len(page) == 0 {
			break
		}
		var s []int
		for _, fi := range page {
			seq = fi.Sequence
			got = append(got, fi.Name)
			s = append(s, proto.Size(fi))
		}
		sizes = append(sizes, s)
	}
	check("LocalSince", got, sizes)

	got, sizes = nil, nil
	for after, more := "", true; more; {
		var page []LocalRemotes
		var err error
		if page, more, err = d.LocalPage(after, 1000); err != nil {
			t.Fatal(err)
		}
		var s []int
		for _, e := range page {
			after = e.Local.Name
			got = append(got, after)
			n := proto.Size(e.Local)
			for _, r := range e.Remotes {
				n += proto.Size(r.File)
			}
			s = append(s, n)
			if want := (len(got) - 1) % 2; len(e.Remotes) != 1-want {
				t.Errorf("%s: %d remote entries", after, len(e.Remotes))
			}
		}
		sizes = append(sizes, s)
	}
	check("LocalPage", got, sizes)

	got = nil
	if err := d.LocalAll(func(fi *pb.FileInfo) error {
		got = append(got, fi.Name)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	check("LocalAll", got, nil)
}

// An entry that cannot be written is an error that names it: the daemon
// goes on with the other folders, and the person knows what to look at.
func TestEntryThatCannotBeWritten(t *testing.T) {
	d, _ := openTest(t)
	bad := func() *pb.FileInfo {
		return &pb.FileInfo{Name: "old/link", Type: pb.FileType_SYMLINK, SymlinkTarget: "caf\xe9"}
	}
	err := d.Update(func(tx *Tx) error {
		if err := tx.PutLocal(&pb.FileInfo{Name: "a", Size: 1}); err != nil {
			return err
		}
		return tx.PutLocal(bad())
	})
	if err == nil || !strings.Contains(err.Error(), "old/link") {
		t.Fatalf("local entry: %v", err)
	}
	if fi, _ := d.Local("a"); fi != nil || d.Sequence() != 0 {
		t.Fatalf("part of the transaction stayed: %v, sequence %d", fi, d.Sequence())
	}
	err = d.Update(func(tx *Tx) error {
		_, err := tx.PutRemote(identity.DeviceID{1}, NewBatch([]byte("idx"), nil, []*pb.FileInfo{bad()}))
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "old/link") {
		t.Fatalf("remote entry: %v", err)
	}
}
