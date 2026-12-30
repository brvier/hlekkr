package model

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"testing"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/index"
	"hlekkr/core/protocol"
	"hlekkr/core/protocol/pb"
)

// diskImage writes in db the entry of a file of n MiB of zeros. It is not
// said to be a file, whose blocks would be indexed one by one: that is long.
func diskImage(t *testing.T, db *index.DB, name string, n int) {
	t.Helper()
	zeros := sha256.Sum256(make([]byte, index.BlockSize))
	fi := &pb.FileInfo{Name: name, Type: pb.FileType_SYMLINK, Size: int64(n) * index.BlockSize, Permissions: 0o644, ModifiedNs: 1_700_000_000_000_000_000,
		ModifiedBy: ^uint64(0), Version: &pb.Vector{Counters: []*pb.Counter{{Id: ^uint64(0), Value: 1_700_000_000}}}}
	for range n {
		fi.Blocks = append(fi.Blocks, &pb.BlockInfo{Hash: zeros[:], Size: index.BlockSize})
	}
	if err := db.Update(func(tx *index.Tx) error { return tx.PutLocal(fi) }); err != nil {
		t.Fatal(err)
	}
}

// carried checks that every message fits in a frame, and counts the entries
// they carry and those that carry some.
func carried(t *testing.T, msgs []*pb.Message) (entries, updates int) {
	t.Helper()
	for _, m := range msgs {
		var frame bytes.Buffer
		if err := protocol.WriteMessage(&frame, m); err != nil {
			t.Errorf("a message that no session can carry: %v", err)
		}
		if n := len(m.GetIndexUpdate().GetFiles()) + len(m.GetSealedIndexUpdate().GetFiles()); n > 0 {
			entries, updates = entries+n, updates+1
		}
	}
	return entries, updates
}

// exchange connects a and b, delivers what they send and returns what a sent.
func exchange(t *testing.T, a, b *side) (sent []*pb.Message) {
	t.Helper()
	connect(a, b)
	for len(a.inbox)+len(b.inbox) > 0 {
		for _, e := range b.inbox {
			sent = append(sent, e.msg)
		}
		pump(t, b)
		pump(t, a)
	}
	return sent
}

// The entry of a file up to the documented size goes through, alone or among
// others. That of a larger one is reported and holds nothing back.
func TestEntryOfALargeFile(t *testing.T) {
	const gib = 1024 // blocks
	t.Run("between trusted devices", func(t *testing.T) {
		a, b := newSide(t, "a"), newSide(t, "b")
		a.addFolder(b.id)
		b.addFolder(a.id)
		db := a.eng.DB()
		for i := range 3 {
			diskImage(t, db, fmt.Sprintf("small-%d", i), 1)
		}
		diskImage(t, db, "large.img", 400*gib)
		diskImage(t, db, "too-large.img", 420*gib)
		diskImage(t, db, "last", 1)
		if n, _ := carried(t, exchange(t, a, b)); n != 5 {
			t.Errorf("%d entries sent, want all but one", n)
		}
		for _, name := range []string{"small-0", "large.img", "last"} {
			if fi, err := b.eng.DB().Remote(a.id, name); err != nil || fi == nil {
				t.Errorf("%s did not arrive: %v", name, err)
			}
		}
		if list := a.m.Unannounced("f"); len(list) != 1 || list[0].Name != "too-large.img" {
			t.Errorf("reported: %v", list)
		}
		if b.m.IndexPending("f") {
			t.Error("the other device waits for an entry that will not come")
		}
	})
	t.Run("with an untrusted node", func(t *testing.T) {
		k := mustKey(t, 1, 1)
		g := newGroup(t)
		a := g.add("a", k)
		zeros := sha256.Sum256(make([]byte, index.BlockSize))
		if err := a.db.PutVaultBlocks([]index.VaultBlock{{KeyID: k.ID, Hash: zeros[:], ID: zeros[:]}}); err != nil {
			t.Fatal(err)
		}
		for i := range 3 {
			diskImage(t, a.db, fmt.Sprintf("small-%d", i), 1)
		}
		diskImage(t, a.db, "large.img", 140*gib)
		diskImage(t, a.db, "too-large.img", 150*gib)
		diskImage(t, a.db, "last", 1)
		c := a.connect(-1)
		g.deliver()
		if n, _ := carried(t, c.sent); n != 5 {
			t.Errorf("%d entries sent, want all but one", n)
		}
		if ct, err := g.store().Counts(); err != nil || ct.Needed != 5 {
			t.Errorf("the node waits for %+v, %v", ct, err)
		}
		if list := a.m.Unannounced("f"); len(list) != 1 || list[0].Name != "too-large.img" {
			t.Errorf("reported: %v", list)
		}
	})
}

// Batches stay small, so that a slow link carries one in a reasonable time.
func TestBatchesAreBoundedInBytes(t *testing.T) {
	a, b := newSide(t, "a"), newSide(t, "b")
	a.addFolder(b.id)
	b.addFolder(a.id)
	for i := range 40 {
		diskImage(t, a.eng.DB(), fmt.Sprintf("video-%02d", i), 5*1024) // 200 KiB each
	}
	sent := exchange(t, a, b)
	n, updates := carried(t, sent)
	if n != 40 || updates < 8 {
		t.Errorf("%d entries in %d messages", n, updates)
	}
	for _, m := range sent {
		if n := proto.Size(m); n > indexBatchBytes+1<<10 {
			t.Errorf("a message of %d bytes", n)
		}
	}
}
