package engine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io/fs"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/brand"
	"hlekkr/core/fsys"
	"hlekkr/core/identity"
	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

// What another device sends is checked here, whatever it checked itself: a
// name decides where something is written, a hash whether a content is what
// it says.

// contentSource is a block source that has one content, whatever is asked for.
type contentSource string

func (c contentSource) Fetch(context.Context, []identity.DeviceID, string, string, int64, uint32, []byte) ([]byte, error) {
	return []byte(c), nil
}

func (c contentSource) SharingPeers(string) []identity.DeviceID { return nil }

func digestOf(content string) []byte {
	h := sha256.Sum256([]byte(content))
	return h[:]
}

func fileEntry(name, content string) *pb.FileInfo {
	return &pb.FileInfo{Name: name, Type: pb.FileType_FILE, Size: int64(len(content)), ModifiedNs: 1, Permissions: 0o644,
		Version: &pb.Vector{Counters: []*pb.Counter{{Id: 42, Value: 1}}}, ModifiedBy: 42,
		Blocks: []*pb.BlockInfo{{Hash: digestOf(content), Size: uint32(len(content))}}}
}

// No name received leads out of the folder, nor to what Hlekkr keeps in it:
// the marker that says the disk is there, the trash, the unfinished files.
func TestNoReceivedNameLeavesTheFolder(t *testing.T) {
	names := []string{
		"../outside", "a/../../outside", "/etc/passwd", "a/../b", "./a", "a//b", "a/", "..", ".", "", "a\x00b",
		brand.ReservedDir, brand.MountMarker, trashDir + "/20260101-000000/old.txt", tmpDir + "/x.tmp",
		"cafe\u0301",
	}
	b := newNode(t, "b", &testClock{t: time.Unix(1700000000, 0)}, Config{})
	before := b.fs.Snapshot("")
	sender := identity.ComputeID([]byte("sender"), nil)
	var files []*pb.FileInfo
	for i, name := range append(names, "good.txt") {
		fi := fileEntry(name, "planted")
		fi.Sequence = uint64(i + 1)
		if err := ValidateRemote(proto.CloneOf(fi)); (err == nil) != (name == "good.txt") {
			t.Errorf("name %q: %v", name, err)
		}
		files = append(files, fi)
	}
	start := uint64(0)
	if _, err := b.f.ApplyRemote(sender, index.NewBatch([]byte("index"), &start, files)); err != nil {
		t.Fatal(err)
	}
	b.pull(contentSource("planted"))
	if !b.exists("good.txt") || b.read("good.txt") != "planted" {
		t.Error("the valid entry sent with the others was not applied")
	}
	after := b.fs.Snapshot("")
	for name, e := range after {
		old, was := before[name]
		if name != "good.txt" && !e.Dir && (!was || !bytes.Equal(old.Data, e.Data)) {
			t.Errorf("%q was written", name)
		}
	}
	for name := range before {
		if _, still := after[name]; !still {
			t.Errorf("%q was removed", name)
		}
	}
	refused := slices.DeleteFunc(slices.Clone(b.events), func(e Event) bool { return e.Type != EventRemoteRejected })
	if len(refused) != len(names) {
		t.Errorf("%d refused entries reported, want %d", len(refused), len(names))
	}
}

// The blocks of an entry are those of its size, no more, no fewer: the size is
// what is shown, reserved and compared, the blocks what is written.
func TestReceivedBlocksMatchTheSize(t *testing.T) {
	three := func() *pb.FileInfo {
		fi := fileEntry("big", "x")
		fi.Size, fi.Blocks = index.BlockSize*2+5, nil
		for _, size := range []uint32{index.BlockSize, index.BlockSize, 5} {
			fi.Blocks = append(fi.Blocks, &pb.BlockInfo{Hash: make([]byte, 32), Size: size})
		}
		return fi
	}
	linkTo := func(fi *pb.FileInfo, target string) {
		fi.Type, fi.SymlinkTarget, fi.Blocks, fi.Size = pb.FileType_SYMLINK, target, nil, 0
	}
	good := three()
	linkTo(good, "caf\u00e9")
	if err := errors.Join(ValidateRemote(three()), ValidateRemote(good)); err != nil {
		t.Fatalf("setup: %v", err)
	}
	for what, change := range map[string]func(fi *pb.FileInfo){
		"a block missing":              func(fi *pb.FileInfo) { fi.Blocks = fi.Blocks[:2] },
		"no block":                     func(fi *pb.FileInfo) { fi.Blocks = nil },
		"one block more":               func(fi *pb.FileInfo) { fi.Blocks = append(fi.Blocks, fi.Blocks[2]) },
		"a last block too long":        func(fi *pb.FileInfo) { fi.Blocks[2].Size++ },
		"a short block in the middle":  func(fi *pb.FileInfo) { fi.Blocks[1].Size-- },
		"a block of size zero":         func(fi *pb.FileInfo) { fi.Blocks[2].Size = 0 },
		"a hash cut short":             func(fi *pb.FileInfo) { fi.Blocks[0].Hash = fi.Blocks[0].Hash[:31] },
		"a negative size":              func(fi *pb.FileInfo) { fi.Size, fi.Blocks = -1, nil },
		"blocks on a deletion":         func(fi *pb.FileInfo) { fi.Deleted = true },
		"blocks on a directory":        func(fi *pb.FileInfo) { fi.Type = pb.FileType_DIRECTORY },
		"a link that leads nowhere":    func(fi *pb.FileInfo) { fi.Type, fi.Blocks, fi.Size = pb.FileType_SYMLINK, nil, 0 },
		"a link to what is no text":    func(fi *pb.FileInfo) { linkTo(fi, "caf\xe9") },
		"a link to a zero byte":        func(fi *pb.FileInfo) { linkTo(fi, "a\x00b") },
		"a name that is no text":       func(fi *pb.FileInfo) { fi.Name = "caf\xe9" },
		"a type that does not exist":   func(fi *pb.FileInfo) { fi.Type = 7 },
		"an empty file with a content": func(fi *pb.FileInfo) { fi.Size = 0 },
	} {
		fi := three()
		change(fi)
		if err := ValidateRemote(fi); err == nil {
			t.Errorf("%s: accepted", what)
		}
	}
}

// A device reads blocks here by naming a file: only what is shared, only as it
// was announced, and one block at a time.
func TestOnlySharedContentIsServed(t *testing.T) {
	n := newNode(t, "n", &testClock{t: time.Unix(1700000000, 0)}, Config{Ignores: []string{"*.key"}})
	content := strings.Repeat("content that must not leave ", index.BlockSize/16)
	for _, name := range []string{"shared.txt", "id.key", trashDir + "/20260101-000000/old.txt", tmpDir + "/part.tmp"} {
		n.write(name, content)
	}
	n.scan()
	// The hash is always the one of what is asked for: it refuses nothing.
	ask := func(name string, offset int64, size uint32) error {
		at := max(offset, 0)
		_, err := n.f.ReadBlock(name, offset, size, digestOf(content[at:at+int64(size)]))
		return err
	}
	const block = index.BlockSize
	for _, offset := range []int64{0, block} {
		if err := ask("shared.txt", offset, uint32(min(block, int64(len(content))-offset))); err != nil {
			t.Fatalf("setup: at %d: %v", offset, err)
		}
	}
	for _, name := range []string{"id.key", trashDir + "/20260101-000000/old.txt", tmpDir + "/part.tmp", brand.MountMarker, "../shared.txt", "./shared.txt", ".", ""} {
		if ask(name, 0, block) == nil {
			t.Errorf("%q served", name)
		}
	}
	for _, where := range []struct {
		offset int64
		size   uint32
	}{{-1, 10}, {1, 10}, {0, 0}, {0, block + 1}} {
		if ask("shared.txt", where.offset, where.size) == nil {
			t.Errorf("served at %d, %d bytes", where.offset, where.size)
		}
	}
	// Changed since: what is there now is not what the hash says.
	n.write("shared.txt", strings.ToUpper(content))
	if ask("shared.txt", 0, block) == nil {
		t.Error("a content that changed since it was announced was served")
	}
}

// A content altered on its way is not written under the name of the file; the
// next pull asks for it again.
func TestAlteredContentIsNotPutInPlace(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
	a.write("report.txt", "the first version")
	syncAll(t, a, b)
	const good = "what the user wrote next"
	a.write("report.txt", good)
	a.scan()
	send(t, a, b)
	for _, bad := range []string{strings.Replace(good, "user", "xser", 1), good[1:], good + "x", ""} {
		if st := b.pull(contentSource(bad)); st.Applied != 0 || b.read("report.txt") != "the first version" {
			t.Fatalf("received %q: %+v, the file holds %q", bad, st, b.read("report.txt"))
		}
	}
	syncAll(t, a, b)
	if b.read("report.txt") != good {
		t.Fatalf("the file holds %q once the good content came", b.read("report.txt"))
	}
}

// rottenDisk alters the first byte of what is written to it.
type rottenDisk struct{ fsys.FS }

type rottenFile struct{ fsys.File }

func (d rottenDisk) OpenFile(name string, flag int, perm fs.FileMode) (fsys.File, error) {
	f, err := d.FS.OpenFile(name, flag, perm)
	if err != nil || flag&os.O_CREATE == 0 {
		return f, err
	}
	return rottenFile{f}, nil
}

func (f rottenFile) WriteAt(b []byte, off int64) (int, error) {
	b = bytes.Clone(b)
	b[0] ^= 1
	return f.File.WriteAt(b, off)
}

// The file is read again from the disk before it takes its name: a disk, or a
// memory, that alters what goes through it must not give a wrong content to
// the user, nor announce it to the others.
func TestContentAlteredByTheDiskIsNotPutInPlace(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
	a.write("report.txt", "the first version")
	syncAll(t, a, b)
	a.write("report.txt", "what the user wrote next")
	a.scan()
	send(t, a, b)
	good := b.fs
	b.useFS(rottenDisk{good})
	if st := b.pull(newSource(a)); st.Applied != 0 || st.Failed != 1 || b.read("report.txt") != "the first version" {
		t.Fatalf("%+v, the file holds %q", st, b.read("report.txt"))
	}
	if errs := b.fileErrors(); len(errs) != 1 || errs[0].Name != "report.txt" {
		t.Fatalf("errors shown: %+v", errs)
	}
	b.useFS(good)
	syncAll(t, a, b)
	assertSame(t, a, b)
}
