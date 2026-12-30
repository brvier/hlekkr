package node

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/vault"
)

// TestExcludedFileKeepsTheFormerKeyOpen: a file that was sent to the node is
// excluded since, then the folder's key is renewed. The node keeps the file under
// the former key, which goes on opening everything that it sealed: the user is
// told, until the file is taken again.
func TestExcludedFileKeepsTheFormerKeyOpen(t *testing.T) {
	a, node := newBackup(t, config.Folder{ID: "docs"})
	writeOnNode(t, a, node, "disk.iso", 2)
	blocked := func() bool { return hasProblem(a, "vault-purge-blocked") }
	// under says how many entries the node has under each key generation.
	under := func() map[uint32]int {
		r, err := node.runner("docs")
		must(t, err)
		files, err := r.vf.Store().LocalSince(0, 100)
		must(t, err)
		by := map[uint32]int{}
		for _, sf := range files {
			env, err := vault.ParseEnvelope("docs", sf)
			must(t, err)
			by[env.Generation]++
		}
		return by
	}

	a = restarted(t, a, func(c *config.Config) { c.Folders[0].Ignore = []string{"*.iso"} })
	waitFor(t, "a session with the node", 60*time.Second, func() bool { return inSession(a, node) })
	if blocked() {
		t.Error("a key said to be open before it is renewed")
	}
	_, err := a.RotateKey("docs")
	must(t, err)
	waitFor(t, "the other file under the new key", 60*time.Second, func() bool { return under()[2] == 1 })
	waitFor(t, "the user told of the former key", 60*time.Second, blocked)
	if by := under(); by[1] == 0 {
		t.Errorf("setup: the former key was forgotten: %v", by)
	}
	if _, err := os.Stat(filepath.Join(a.Config().Folders[0].Path, "disk.iso")); err != nil {
		t.Error(err)
	}

	a = restarted(t, a, func(c *config.Config) { c.Folders[0].Ignore = nil })
	waitFor(t, "the former key forgotten", 60*time.Second, func() bool { by := under(); return by[1] == 0 && by[2] == 2 })
	waitFor(t, "nothing left to tell", 60*time.Second, func() bool { return !blocked() })
}
