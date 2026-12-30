package node

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestConcurrentStateAndGroupSaves(t *testing.T) {
	n := newTestNode(t, "persistence")
	const writers = 8
	var wg sync.WaitGroup
	for range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 10 {
				n.saveState()
				n.saveGroup()
			}
		}()
	}
	wg.Wait()
	for _, path := range []string{n.statePath(), n.groupPath()} {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !json.Valid(b) {
			t.Fatalf("%s is not valid JSON", path)
		}
	}
	entries, err := os.ReadDir(n.paths.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.Contains(entry.Name(), ".tmp") {
			t.Fatalf("temporary save file remains: %s", entry.Name())
		}
	}
}

// TestSaveErrorIsTheSameEachTime: a list of problems goes to the other devices
// each time that it changes. A disk that refuses the same file for hours is one
// problem: its error does not give the name of the temporary file.
func TestSaveErrorIsTheSameEachTime(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	readOnlyDir(t, dir)
	path := filepath.Join(dir, "state.json")
	first, second := writeAtomicFile(path, nil), writeAtomicFile(path, nil)
	if first == nil || second == nil || first.Error() != second.Error() || !errors.Is(first, fs.ErrPermission) {
		t.Errorf("%v, then %v", first, second)
	}
}
