package engine

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"slices"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/protocol/pb"
)

// Content ancestry (docs/DECISIONS.md D62). A version vector tells which
// version came after which only between devices that have exchanged that
// file. Two devices that start with the same folder, copied by another
// tool, each give their copy a version of their own: whatever one of them
// changes before they have merged looks concurrent with the untouched copy
// of the other. An entry therefore also says which earlier contents it was
// made from, and a version whose content is one of them is replaced without
// a conflict copy.
//
// A content a file has left may also be the one its user wants again: a
// change undone, a file restored after its deletion. It is then a change like
// any other, not an old copy, and only what was made from it replaces it.

// MaxAncestors bounds the digests an entry made here carries: the content
// the chain of changes began with, then the latest ones. A copy that holds
// an older state in between is a conflict again.
const MaxAncestors = 16

// maxAncestorsAccepted bounds what is accepted from a peer.
const maxAncestorsAccepted = 64

// ContentDigest identifies what an entry holds, whatever its name, dates,
// permissions and version: two entries have the same digest when
// sameContent says they hold the same data. A deleted entry holds nothing
// and has none.
func ContentDigest(fi *pb.FileInfo) []byte {
	if fi == nil || fi.Deleted {
		return nil
	}
	h := sha256.New()
	h.Write([]byte("content digest v1\x00"))
	h.Write([]byte{byte(fi.Type)})
	switch fi.Type {
	case pb.FileType_DIRECTORY:
	case pb.FileType_SYMLINK:
		h.Write([]byte(fi.SymlinkTarget))
	default:
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(fi.Size))
		h.Write(n[:])
		for _, b := range fi.Blocks {
			binary.BigEndian.PutUint32(n[:4], b.Size)
			h.Write(n[:4])
			h.Write(b.Hash)
		}
	}
	return h.Sum(nil)
}

// ancestorsAfter returns the ancestors of fi, a change made here to prev:
// those of prev, and what prev held if fi holds something else. A content
// held several times is there as many times: the list says which way the
// file went. A directory notes there the permissions that it leaves.
func ancestorsAfter(prev, fi *pb.FileInfo) [][]byte {
	if prev == nil {
		return nil
	}
	d := ContentDigest(prev)
	switch {
	case bothDirectories(prev, fi) && prev.Permissions != fi.Permissions:
		d = permissionsDigest(prev)
	case d == nil || sameContent(prev, fi):
		return slices.Clone(prev.Ancestors)
	}
	return withAncestor(prev.Ancestors, d)
}

func bothDirectories(a, b *pb.FileInfo) bool {
	return !a.Deleted && !b.Deleted && a.Type == pb.FileType_DIRECTORY && b.Type == pb.FileType_DIRECTORY
}

// permissionsDigest stands for the permissions of a directory among the
// ancestors of its entry. Of two versions the most closed one wins (wins): this
// tells the one that was opened again from the one that does not know it yet.
func permissionsDigest(dir *pb.FileInfo) []byte {
	d := sha256.Sum256(binary.BigEndian.AppendUint32([]byte("directory permissions v1\x00"), dir.Permissions))
	return d[:]
}

// withAncestor adds to a list of ancestors what the file held after them.
func withAncestor(ancestors [][]byte, digest []byte) [][]byte {
	out := append(slices.Clone(ancestors), digest)
	for len(out) > MaxAncestors {
		out = append(out[:1], out[2:]...) // the first is where the chain began
	}
	return out
}

func hasAncestor(fi *pb.FileInfo, digest []byte) bool {
	for _, a := range fi.Ancestors {
		if bytes.Equal(a, digest) {
			return true
		}
	}
	return false
}

// madeFrom reports whether o was made from what c holds: c's content is
// among o's ancestors, and o holds something else (or nothing: a deletion
// of that content). When c came back to that content, o may have been made
// from it the first time: it was made from c only if it went all the way c
// did. The list of an earlier version, where a content is only once, never
// says so.
//
// Two directories hold the same thing and only have different permissions: o was
// made from c if it had them all, in the same order, before its own.
func madeFrom(o, c *pb.FileInfo) bool {
	// Most entries list nothing, and a folder shared for the first time
	// compares every file it holds: no digest is computed for them.
	if len(o.Ancestors) == 0 || c.Deleted {
		return false
	}
	if bothDirectories(o, c) {
		way := append(slices.Clone(c.Ancestors), permissionsDigest(c))
		return len(o.Ancestors) >= len(way) && slices.EqualFunc(o.Ancestors[:len(way)], way, bytes.Equal)
	}
	if sameContent(o, c) {
		return false
	}
	way := [][]byte{ContentDigest(c)}
	if hasAncestor(c, way[0]) {
		way = append(slices.Clone(c.Ancestors), way[0])
	}
	for i := 0; i+len(way) <= len(o.Ancestors); i++ {
		if slices.EqualFunc(o.Ancestors[i:i+len(way)], way, bytes.Equal) {
			return true
		}
	}
	return false
}

// putBack reports whether the file of an entry came back to a content it had
// left.
func putBack(fi *pb.FileInfo) bool {
	return len(fi.Ancestors) > 0 && !fi.Deleted && hasAncestor(fi, ContentDigest(fi))
}

// rememberReturn gives the winner of concurrent versions the list of the one
// whose user put that same content back, if there is one. The copy of a device
// that never touched the file may win by its date or its author: without the
// way the file went, an earlier deletion would take it away again. Of several
// lists, every device takes the same.
func rememberReturn(winner candidate, versions []candidate) candidate {
	var way [][]byte
	for _, c := range versions {
		if putBack(c.fi) && sameContent(c.fi, winner.fi) &&
			cmp.Or(cmp.Compare(len(c.fi.Ancestors), len(way)), slices.CompareFunc(c.fi.Ancestors, way, bytes.Compare)) > 0 {
			way = c.fi.Ancestors
		}
	}
	if way != nil && !slices.EqualFunc(way, winner.fi.Ancestors, bytes.Equal) {
		fi := proto.Clone(winner.fi).(*pb.FileInfo)
		fi.Ancestors = way
		winner.fi = fi
	}
	return winner
}

// notSuperseded drops from concurrent versions those another one was made
// from, directly or through others. Two versions that each held what the
// other holds (the same change undone on one side and redone on the other)
// are both kept: nothing tells which came last.
func notSuperseded(cands []candidate) []candidate {
	n := len(cands)
	if n < 2 {
		return cands
	}
	// from[i][j]: i was made from j.
	from := make([][]bool, n)
	found := false
	for i := range from {
		from[i] = make([]bool, n)
		for j := range cands {
			if i != j && madeFrom(cands[i].fi, cands[j].fi) {
				from[i][j], found = true, true
			}
		}
	}
	if !found {
		return cands
	}
	for k := range n {
		for i := range n {
			for j := range n {
				if from[i][k] && from[k][j] {
					from[i][j] = true
				}
			}
		}
	}
	var out []candidate
	for j, c := range cands {
		superseded := false
		for i := range cands {
			if i != j && from[i][j] && !from[j][i] && !hasAncestor(c.fi, ContentDigest(cands[i].fi)) {
				superseded = true
				break
			}
		}
		if !superseded {
			out = append(out, c)
		}
	}
	return out
}
