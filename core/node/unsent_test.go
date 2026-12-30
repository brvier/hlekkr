package node

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hlekkr/core/config"
)

// TestUnreadableFileOfAFolderSharedAgain: a folder is taken back from an
// untrusted node, then shared with it again, while one of its files cannot be
// read. The node goes on from what it kept, past that file: it is still said not
// to be sent, and goes once it can be read.
func TestUnreadableFileOfAFolderSharedAgain(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("nothing is unreadable for root")
	}
	var ahead atomic.Int64
	a, node := newTestNodeWith(t, "alpha", aheadBy(&ahead)), newTestNode(t, "node")
	must(t, a.AddFolder(config.Folder{ID: "docs", Path: a.folder}))
	for _, name := range []string{"1-before", "2-locked", "3-after"} {
		must(t, os.WriteFile(filepath.Join(a.folder, name), []byte("content of "+name), 0o644))
	}
	must(t, a.Rescan("docs"))
	waitFor(t, "the files in the index", 20*time.Second, func() bool {
		st, err := a.Folder("docs")
		return err == nil && st.LocalFiles == 3
	})
	locked := filepath.Join(a.folder, "2-locked")
	must(t, os.Chmod(locked, 0))
	t.Cleanup(func() { os.Chmod(locked, 0o644) })
	adoptNode(t, a, node, "docs")
	said := func() bool {
		return slices.ContainsFunc(problemsOf(a, "file-error"), func(p Problem) bool {
			return p.Name == "2-locked" && strings.Contains(p.Message, "not sent to the untrusted node") // a scan has its own message
		})
	}
	held := func() int {
		st, err := node.Folder("docs")
		if err != nil || st.Vault == nil {
			return -1
		}
		return st.Vault.Entries
	}
	waitFor(t, "the two other files on the node", 30*time.Second, func() bool { return held() == 2 && said() })

	must(t, a.UnshareFolder("docs", node.ID()))
	waitFor(t, "nothing said of a node the folder is not shared with", 20*time.Second, func() bool { return !said() })
	must(t, a.ShareFolder("docs", node.ID()))
	waitFor(t, "the file said not to be sent, as before", 30*time.Second, said)

	must(t, os.Chmod(locked, 0o644))
	ahead.Store(int64(15 * time.Minute)) // it is not tried at each scan
	must(t, a.Rescan("docs"))
	waitFor(t, "every file on the node", 30*time.Second, func() bool { return held() == 3 && !said() })
}
