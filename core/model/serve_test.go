package model

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"time"

	"hlekkr/core/engine"
	"hlekkr/core/protocol/pb"
)

// TestServingAnOutdatedFile: a device asks for a block of a file that has
// changed here without anything noticing it. It is not found, and a scan
// follows, so that the device hears of the file as it is now.
func TestServingAnOutdatedFile(t *testing.T) {
	a, b := newSide(t, "a"), newSide(t, "b")
	a.addFolder(b.id)
	b.addFolder(a.id)
	connect(a, b)
	pump(t, a, b)
	a.fs.WriteFile("f.txt", []byte("one"), a.now)
	syncFolder(t, a, b)
	fi, err := a.eng.DB().Local("f.txt")
	if err != nil || fi == nil {
		t.Fatalf("%v, %v", fi, err)
	}
	woken := 0
	a.m.hooks.FolderNeedsPull = func(folder string) {
		if folder == "f" {
			woken++
		}
	}
	ask := func() pb.BlockError {
		return a.m.HandleBlockRequest(b.id, &pb.BlockRequest{Folder: "f", Name: "f.txt", Size: fi.Blocks[0].Size, Hash: fi.Blocks[0].Hash}).Error
	}
	if got := ask(); got != pb.BlockError_BLOCK_OK || woken != 0 {
		t.Fatalf("%v, woken %d times", got, woken)
	}
	a.now = a.now.Add(time.Minute)
	a.fs.WriteFile("f.txt", []byte("two"), a.now)
	a.now = a.now.Add(time.Hour)
	if got := ask(); got != pb.BlockError_BLOCK_NOT_FOUND || woken != 1 || !a.eng.RescanNeeded() {
		t.Fatalf("%v, woken %d times", got, woken)
	}
}

// TestFileErrorsAreLogged: whoever looks for the reason of a problem in the
// journal finds the files concerned.
func TestFileErrorsAreLogged(t *testing.T) {
	var journal bytes.Buffer
	s := newSide(t, "a")
	s.m.log = slog.New(slog.NewTextHandler(&journal, nil))
	s.m.EngineEvent(engine.Event{Type: engine.EventFileError, Folder: "f", Name: "photo.raw", Message: "cannot be read"})
	if got := journal.String(); strings.Count(got, "\n") != 1 || !strings.Contains(got, "photo.raw") || !strings.Contains(got, "cannot be read") {
		t.Errorf("journal: %q", got)
	}
}
