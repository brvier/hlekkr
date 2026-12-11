package engine

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"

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
// those of prev, and what prev held if fi holds something else.
func ancestorsAfter(prev, fi *pb.FileInfo) [][]byte {
	if prev == nil {
		return nil
	}
	out := make([][]byte, 0, len(prev.Ancestors)+1)
	for _, a := range prev.Ancestors {
		out = append(out, bytes.Clone(a))
	}
	d := ContentDigest(prev)
	if d == nil || sameContent(prev, fi) || hasAncestor(prev, d) {
		return out
	}
	out = append(out, d)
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
// of that content).
func madeFrom(o, c *pb.FileInfo) bool {
	// Most entries list nothing, and a folder shared for the first time
	// compares every file it holds: no digest is computed for them.
	if len(o.Ancestors) == 0 || c.Deleted || sameContent(o, c) {
		return false
	}
	return hasAncestor(o, ContentDigest(c))
}

// notSuperseded drops from concurrent versions those another one was made
// from, directly or through others. Two versions each made from the other
// (the same change undone on one side and redone on the other) are both
// kept: nothing tells which came last.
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
			if i != j && from[i][j] && !from[j][i] {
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
