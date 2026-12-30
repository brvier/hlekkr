package node

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"hlekkr/core/config"
)

// TestPermissionsGivenToABackup: a photo is still saved on a device that only
// receives once its user has changed its permissions there.
func TestPermissionsGivenToABackup(t *testing.T) {
	phone, hub := newTestNode(t, "phone"), newTestNode(t, "hub")
	pairAll(t, phone, hub)
	must(t, phone.AddFolder(config.Folder{ID: "f", Path: phone.folder, Devices: []string{hub.ID().String()}}))
	must(t, hub.AddFolder(config.Folder{ID: "f", Path: hub.folder, Type: "receiveonly", Devices: []string{phone.ID().String()}}))
	take := func(name string) {
		t.Helper()
		must(t, os.WriteFile(filepath.Join(phone.folder, name), []byte(name), 0o644))
		must(t, phone.Rescan("f"))
	}
	take("one.jpg")
	waitFor(t, "the photo saved on the hub", 30*time.Second, func() bool { return saved(t, phone) == 1 })

	kept := filepath.Join(hub.folder, "one.jpg")
	must(t, os.Chmod(kept, 0o600))
	changed := time.Now()
	must(t, hub.Rescan("f"))
	waitFor(t, "the change seen", 30*time.Second, func() bool {
		st, err := hub.Folder("f")
		return err == nil && st.LastScan.After(changed)
	})
	// What the hub has to say of the first photo comes before the second one.
	take("two.jpg")
	waitFor(t, "both photos saved", 30*time.Second, func() bool { return saved(t, phone) == 2 })
	if st, err := os.Stat(kept); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("the permissions given on the hub: %v, %v", st.Mode(), err)
	}
}
