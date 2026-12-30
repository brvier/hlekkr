package node

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestBlocksOfReplacedKeys: a clean-up forgets the encrypted IDs that the
// blocks of a folder have under a key that was renewed, once the node has
// nothing left under it, or once no node keeps the folder.
func TestBlocksOfReplacedKeys(t *testing.T) {
	a, node := newTestNode(t, "alpha"), newTestNode(t, "vps")
	const photos = 3
	content := func(i int) []byte { return []byte(fmt.Sprint("photo ", i)) }
	must(t, os.MkdirAll(a.folder, 0o755))
	for i := range photos {
		must(t, os.WriteFile(filepath.Join(a.folder, fmt.Sprintf("%d.jpg", i)), content(i), 0o644))
	}
	adoptUntrusted(t, a, node)
	onNode := func() bool {
		b, err := a.FolderBackup("f")
		return err == nil && b.OnNodesOnly == photos
	}
	waitFor(t, "the photos on the node", 60*time.Second, onNode)

	// recorded counts the blocks known under a key once a clean-up is over.
	recorded := func(key []byte) (n int) {
		t.Helper()
		r, err := a.runner("f")
		must(t, err)
		r.cleanUp()
		for i := range photos {
			h := sha256.Sum256(content(i))
			id, err := r.db.VaultBlockID(key, h[:])
			must(t, err)
			if id != nil {
				n++
			}
		}
		return n
	}
	first := a.keyring("f").Current().ID
	if n := recorded(first); n != photos {
		t.Fatalf("%d blocks known under the only key", n)
	}
	addrs := node.ListenAddrs()
	node.Stop()
	_, err := a.RotateKey("f")
	must(t, err)
	if n := recorded(first); n != photos {
		t.Fatalf("%d blocks known under the key of what the node holds", n)
	}

	node = reopened(t, node, addrs)
	waitFor(t, "nothing kept for the first key", 60*time.Second, func() bool { return recorded(first) == 0 })
	second := a.keyring("f").Current().ID
	waitFor(t, "the photos on the node with the second key", 60*time.Second, onNode)
	if n := recorded(second); n != photos {
		t.Fatalf("%d blocks known under the current key", n)
	}

	must(t, a.UnshareFolder("f", node.ID()))
	if n := recorded(second); n != photos {
		t.Fatalf("%d blocks known under the current key once no node keeps the folder", n)
	}
	_, err = a.RotateKey("f")
	must(t, err)
	if n := recorded(second); n != 0 {
		t.Fatalf("%d blocks known under a replaced key, and no node keeps the folder", n)
	}
}
