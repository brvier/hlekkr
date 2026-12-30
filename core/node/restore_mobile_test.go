package node

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hlekkr/core/config"
)

// TestRestoreOnMobileData: a restoration on a phone makes several folders at
// once, that nobody could set anything for. On mobile data the large files
// wait, as in a folder made by hand.
func TestRestoreOnMobileData(t *testing.T) {
	const limit = 1000
	a, node := newBackup(t, config.Folder{ID: "f"})
	must(t, os.WriteFile(filepath.Join(a.dir, "folders", "f", "video.mp4"), []byte(strings.Repeat("video ", limit)), 0o644))
	must(t, a.Rescan("f"))
	waitFor(t, "the video on the node", time.Minute, func() bool { return vaultEntries(node) == 2 })
	text := printSheet(t, a, node)
	a.Stop()

	phone := newTestNodeWith(t, "phone", func(o *Options) { o.MobileMaxFileSize = limit })
	must(t, phone.SetNetwork(NetworkMetered, nil))
	res, err := phone.Restore(text, filepath.Join(phone.dir, "restored"))
	must(t, err)
	restoredFile(t, res, "f")
	waitFor(t, "the video held back", time.Minute, func() bool {
		st, err := phone.Folder("f")
		return err == nil && st.HeldFiles == 1
	})
	video := filepath.Join(res.Folders["f"], "video.mp4")
	if _, err := os.Lstat(video); !os.IsNotExist(err) {
		t.Errorf("the video came on mobile data (%v)", err)
	}
	if f, _ := phone.Config().Folder("f"); f.MobileMaxFileSize != limit || f.Network != "" {
		t.Errorf("limit %d, network %q", f.MobileMaxFileSize, f.Network)
	}
	must(t, phone.SetNetwork(NetworkUnmetered, nil))
	waitFor(t, "the video", time.Minute, func() bool { return len(readFile(video)) > limit })

	// Nothing of this on a computer.
	pc := newTestNode(t, "pc")
	res, err = pc.Restore(text, filepath.Join(pc.dir, "restored"))
	must(t, err)
	if f, _ := pc.Config().Folder("f"); f.MobileMaxFileSize != 0 {
		t.Errorf("limit %d on a computer", f.MobileMaxFileSize)
	}
	restoredFile(t, res, "f")
}
