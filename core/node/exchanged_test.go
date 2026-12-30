package node

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"hlekkr/core/config"
)

// TestExchangedLeavesAsideWhatCannotMove: an item refused here, deletions
// that wait for a confirmation, and what a send-only folder does not receive
// are nothing a background synchronization has to wait for, nor a transfer;
// what can still move is.
func TestExchangedLeavesAsideWhatCannotMove(t *testing.T) {
	phone, hub := mobilePair(t)
	on := func(n *tnode, folder string) string { return filepath.Join(n.dir, folder) }
	add := func(folder, phoneType string, ignore ...string) {
		t.Helper()
		must(t, phone.AddFolder(config.Folder{ID: folder, Path: on(phone, folder), Type: phoneType, Ignore: ignore, Devices: []string{hub.ID().String()}}))
		must(t, hub.AddFolder(config.Folder{ID: folder, Path: on(hub, folder), Devices: []string{phone.ID().String()}}))
	}
	add("camera", "sendonly")
	add("docs", "sendreceive")
	add("refused", "sendreceive", "*.tmp")
	os.WriteFile(filepath.Join(on(phone, "camera"), "photo.jpg"), []byte("a photo"), 0o644)
	for i := range 20 {
		os.WriteFile(filepath.Join(on(hub, "docs"), fmt.Sprintf("doc%02d.txt", i)), []byte(fmt.Sprint("doc ", i)), 0o644)
	}
	os.Mkdir(filepath.Join(on(hub, "refused"), "notes"), 0o755)
	os.WriteFile(filepath.Join(on(hub, "refused"), "notes", "a.txt"), []byte("a"), 0o644)
	waitFor(t, "everything on both sides", 30*time.Second, func() bool {
		_, err1 := os.Stat(filepath.Join(on(hub, "camera"), "photo.jpg"))
		_, err2 := os.Stat(filepath.Join(on(phone, "docs"), "doc19.txt"))
		_, err3 := os.Stat(filepath.Join(on(phone, "refused"), "notes", "a.txt"))
		return err1 == nil && err2 == nil && err3 == nil && phone.Exchanged().Done
	})

	// The hub edits the photo of a send-only folder.
	os.WriteFile(filepath.Join(on(hub, "camera"), "photo.jpg"), []byte("an edited photo"), 0o644)
	// It deletes most of the documents: more than one goes without asking.
	for i := range 15 {
		os.Remove(filepath.Join(on(hub, "docs"), fmt.Sprintf("doc%02d.txt", i)))
	}
	// It makes a file of a directory that keeps an ignored file here.
	os.WriteFile(filepath.Join(on(phone, "refused"), "notes", "mine.tmp"), []byte("ignored"), 0o644)
	os.RemoveAll(filepath.Join(on(hub, "refused"), "notes"))
	os.WriteFile(filepath.Join(on(hub, "refused"), "notes"), []byte("a file now"), 0o644)
	camera, err := phone.runner("camera")
	must(t, err)
	var errs, pending int
	var edited bool
	waitFor(t, "the three on the phone", 30*time.Second, func() bool {
		photo, err := camera.db.Remotes("photo.jpg")
		must(t, err)
		edited = len(photo) == 1 && photo[0].File.Size == int64(len("an edited photo"))
		docs, _ := phone.Folder("docs")
		refused, _ := phone.Folder("refused")
		pending, errs = docs.PendingDeletions, len(refused.Errors)
		return edited && pending == 15 && errs == 1
	})
	defer func() {
		if t.Failed() {
			t.Logf("exchanged %+v", phone.Exchanged())
			for _, id := range []string{"camera", "docs", "refused"} {
				st, _ := phone.Folder(id)
				t.Logf("%s: %+v", id, st.Status)
			}
			t.Logf("edited %v, pending %d, errors %d", edited, pending, errs)
		}
	}()
	waitFor(t, "nothing left to exchange", 5*time.Second, func() bool { return phone.Exchanged().Done })

	// A file the hub cannot take now is still due to it.
	must(t, hub.SetPaused("docs", true))
	os.WriteFile(filepath.Join(on(phone, "docs"), "new.txt"), []byte("new"), 0o644)
	must(t, phone.Rescan("docs"))
	waitFor(t, "a transfer", 20*time.Second, func() bool { return phone.Exchanged().Transfer })
}
