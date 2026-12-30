package model

import (
	"bytes"
	"context"
	"testing"

	"hlekkr/core/engine"
	"hlekkr/core/index"
)

// TestActivityCountsTheWorkOfTheFolders: a file put together out of what the
// folder already holds takes its time without a word to anyone. A background
// synchronization must not take it for the end of the work.
func TestActivityCountsTheWorkOfTheFolders(t *testing.T) {
	a, b := newSide(t, "a"), newSide(t, "b")
	a.addFolder(b.id)
	b.addFolder(a.id)
	content := bytes.Repeat([]byte("0123456789abcdef"), 3*index.BlockSize/16)
	a.fs.WriteFile("before.bin", content, a.now)
	b.fs.WriteFile("after.bin", content, b.now)
	for _, s := range []*side{a, b} {
		if _, err := s.eng.Scan(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	files, err := b.eng.DB().LocalSince(0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.eng.ApplyRemote(b.id, index.NewBatch(b.eng.DB().IndexID(), nil, files)); err != nil {
		t.Fatal(err)
	}
	before := a.m.Activity()
	st, err := a.eng.Pull(context.Background(), a.m) // b is not connected
	if err != nil || st != (engine.PullStats{Applied: 1}) {
		t.Fatalf("pull: %+v, %v", st, err)
	}
	if got := a.m.Activity(); got < before+3 {
		t.Fatalf("activity %d, then %d: three blocks were copied", before, got)
	}
}
