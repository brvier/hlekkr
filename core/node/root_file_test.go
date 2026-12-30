package node

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/engine"
)

// TestFolderOnAPlainFile: a path that is the one of a file is refused in the
// same words whether the folder is added or found in the configuration, where
// someone wrote it: no disk is missing. The file stays as it is, and the
// folder opens once a directory has its place.
func TestFolderOnAPlainFile(t *testing.T) {
	a := newTestNode(t, "alpha")
	path := filepath.Join(a.dir, "notes")
	must(t, os.WriteFile(path, []byte("mine"), 0o644))
	added := a.AddFolder(config.Folder{ID: "added", Path: path})
	if added == nil || !strings.Contains(added.Error(), path+" is not a directory") {
		t.Fatalf("added on a file: %v", added)
	}

	configured(t, a, config.Folder{ID: "f", Path: path})
	if p := folderProblem(a, "f", "folder-error"); p == nil || !strings.HasSuffix(p.Message, ": "+added.Error()) {
		t.Errorf("the folder of the configuration: %+v, instead of %q", a.Status().Problems, added)
	}
	if err := a.Rescan("f"); err == nil {
		t.Error("a file is scanned")
	}
	if readFile(path) != "mine" {
		t.Errorf("the file holds %q", readFile(path))
	}

	must(t, os.Remove(path))
	must(t, os.Mkdir(path, 0o755))
	must(t, os.WriteFile(filepath.Join(path, "a.txt"), []byte("a"), 0o644))
	must(t, a.Rescan("f"))
	waitFor(t, "the folder in the place of the file", time.Minute, func() bool {
		f, err := a.Folder("f")
		return err == nil && f.State == engine.StateIdle && f.LocalFiles == 1
	})
	if ps := a.Status().Problems; len(ps) != 0 {
		t.Errorf("problems left: %+v", ps)
	}
}
