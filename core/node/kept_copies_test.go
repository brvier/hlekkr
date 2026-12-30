package node

import (
	"slices"
	"testing"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/identity"
	"hlekkr/core/index"
	"hlekkr/core/model"
	"hlekkr/core/protocol/pb"
)

// TestOnlyTheSameContentIsACopy: a file is said to be kept elsewhere only when
// what is there would give it back. On this word a photo is erased from the
// phone.
func TestOnlyTheSameContentIsACopy(t *testing.T) {
	const mine, other = 7, 9
	vec := func(counters ...*pb.Counter) *pb.Vector { return &pb.Vector{Counters: counters} }
	at := func(id, value uint64) *pb.Counter { return &pb.Counter{Id: id, Value: value} }
	block := func(content string) *pb.BlockInfo {
		return &pb.BlockInfo{Size: uint32(len(content)), Hash: []byte(content)}
	}
	photo := &pb.FileInfo{Name: "IMG_0001.jpg", Type: pb.FileType_FILE, Size: 10,
		Version: vec(at(mine, 5)), Blocks: []*pb.BlockInfo{block("begin"), block("right")}}
	link := &pb.FileInfo{Name: "last.jpg", Type: pb.FileType_SYMLINK, SymlinkTarget: "IMG_0001.jpg", Version: vec(at(mine, 5))}
	empty := &pb.FileInfo{Name: ".nomedia", Type: pb.FileType_FILE, Version: vec(at(mine, 5))}

	for what, tc := range map[string]struct {
		local  *pb.FileInfo
		change func(there *pb.FileInfo)
		kept   bool
	}{
		"the same file":       {photo, func(*pb.FileInfo) {}, true},
		"the same empty file": {empty, func(*pb.FileInfo) {}, true},
		"the same link":       {link, func(*pb.FileInfo) {}, true},
		"other attributes, in a later version": {photo, func(there *pb.FileInfo) {
			there.Version, there.Permissions = vec(at(mine, 5), at(other, 1)), 0o600
		}, true},
		"an earlier version": {photo, func(there *pb.FileInfo) {
			there.Version, there.Blocks = vec(at(mine, 4)), []*pb.BlockInfo{block("begin"), block("wrong")}
		}, false},
		"the content of an earlier version, equal by chance": {photo, func(there *pb.FileInfo) { there.Version = vec(at(mine, 4)) }, false},
		"a version made apart":                               {photo, func(there *pb.FileInfo) { there.Version = vec(at(mine, 4), at(other, 1)) }, false},
		"a later version with another content": {photo, func(there *pb.FileInfo) {
			there.Version, there.Blocks = vec(at(mine, 5), at(other, 1)), []*pb.BlockInfo{block("begin"), block("later")}
		}, false},
		"another content under the same version": {photo, func(there *pb.FileInfo) { there.Blocks[1] = block("wrong") }, false},
		"only the beginning":                     {photo, func(there *pb.FileInfo) { there.Blocks, there.Size = there.Blocks[:1], 5 }, false},
		"a file deleted there": {photo, func(there *pb.FileInfo) {
			there.Deleted, there.Blocks, there.Size, there.Version = true, nil, 0, vec(at(mine, 5), at(other, 1))
		}, false},
		"an empty file deleted there":            {empty, func(there *pb.FileInfo) { there.Deleted = true }, false},
		"a file that is not followed there":      {photo, func(there *pb.FileInfo) { there.Invalid = true }, false},
		"a link that leads elsewhere":            {link, func(there *pb.FileInfo) { there.SymlinkTarget = "IMG_0002.jpg" }, false},
		"a directory instead of an empty file":   {empty, func(there *pb.FileInfo) { there.Type = pb.FileType_DIRECTORY }, false},
		"a link instead of an empty file, there": {empty, func(there *pb.FileInfo) { there.Type = pb.FileType_SYMLINK }, false},
	} {
		there := proto.CloneOf(tc.local)
		tc.change(there)
		if holds(tc.local, there) != tc.kept {
			t.Errorf("%s: kept there %v, want %v", what, !tc.kept, tc.kept)
		}
	}
}

// TestCopiesAreCountedByTrust: a copy on an untrusted node is one to be
// restored with the key, not a file another device shows; a device that no
// longer shares the folder keeps nothing for it.
func TestCopiesAreCountedByTrust(t *testing.T) {
	pc, node, removed := identity.DeviceID{1}, identity.DeviceID{2}, identity.DeviceID{3}
	photo := &pb.FileInfo{Name: "IMG_0001.jpg", Type: pb.FileType_FILE, Size: 5, ModifiedNs: 1,
		Version: &pb.Vector{Counters: []*pb.Counter{{Id: 7, Value: 5}}}, Blocks: []*pb.BlockInfo{{Size: 5, Hash: []byte("photo")}}}
	entry := index.LocalRemotes{Local: photo}
	for _, d := range []identity.DeviceID{pc, node, removed} {
		entry.Remotes = append(entry.Remotes, index.RemoteEntry{Device: d, File: proto.CloneOf(photo)})
	}
	devices := map[identity.DeviceID]model.Trust{pc: model.Trusted, node: model.Untrusted}
	fc, ok := copiesOf(entry, devices)
	if !ok || !slices.Equal(fc.Trusted, []string{pc.String()}) || !slices.Equal(fc.Untrusted, []string{node.String()}) {
		t.Fatalf("copies: %v, trusted %v, untrusted %v", ok, fc.Trusted, fc.Untrusted)
	}
	for what, change := range map[string]func(*pb.FileInfo){
		"a directory":    func(fi *pb.FileInfo) { fi.Type = pb.FileType_DIRECTORY },
		"a deleted file": func(fi *pb.FileInfo) { fi.Deleted = true },
	} {
		local := proto.CloneOf(photo)
		change(local)
		if _, ok := copiesOf(index.LocalRemotes{Local: local, Remotes: entry.Remotes}, devices); ok {
			t.Errorf("%s is counted among the files", what)
		}
	}
}
