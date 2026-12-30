package mobile

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

// gallery is the all-files access of a test phone.
type gallery struct {
	withdrawn atomic.Bool
	shared    string // the shared storage; the rest belongs to the app
}

func (g *gallery) Granted(path string) bool {
	return !g.withdrawn.Load() || !strings.HasPrefix(path, g.shared)
}

// TestStorageAccessWithdrawn: once Android shows only part of a folder, the
// photos it hides stay on the other device, the phone says why nothing
// arrives, and everything resumes when the app comes back with the access.
func TestStorageAccessWithdrawn(t *testing.T) {
	g, ev := &gallery{shared: "/"}, &events{}
	phone, desktop := newPair(t, g, ev)
	onPhone, onDesktop := share(t, phone, desktop, "docs")
	for i := range 12 {
		os.WriteFile(filepath.Join(onDesktop, fmt.Sprintf("doc%02d.txt", i)), []byte(fmt.Sprint("doc ", i)), 0o644)
	}
	photos := []string{"photo1.jpg", "photo2.jpg", "photo3.jpg"}
	for _, name := range photos {
		os.WriteFile(filepath.Join(onPhone, name), []byte(name), 0o644)
	}
	in := func(dir string, names ...string) bool {
		return !slices.ContainsFunc(names, func(name string) bool {
			_, err := os.Stat(filepath.Join(dir, name))
			return err != nil
		})
	}
	eventually(t, "the documents and the photos on both sides", func() bool {
		return in(onPhone, "doc00.txt", "doc11.txt") && in(onDesktop, photos...)
	})
	if res := syncNow(t, phone.Core); !res.Done {
		t.Fatalf("sync %+v", res)
	}
	if !ev.has("files-applied") {
		t.Error("the app was not told of the files received")
	}

	// What other apps wrote is no longer shown.
	g.withdrawn.Store(true)
	hidden := t.TempDir()
	for _, name := range photos {
		if err := os.Rename(filepath.Join(onPhone, name), filepath.Join(hidden, name)); err != nil {
			t.Fatal(err)
		}
	}
	os.WriteFile(filepath.Join(onDesktop, "new.txt"), []byte("written meanwhile"), 0o644)
	call(t, desktop.Core, "POST", "/folders/docs/rescan", nil, nil)
	syncNow(t, phone.Core)
	if got := problems(t, phone.Core); !slices.Contains(got, "no-file-access") {
		t.Errorf("problems %v", got)
	}
	var entry struct{ Files []struct{ Name string } }
	call(t, desktop.Core, "GET", "/folders/docs/files", nil, &entry)
	if len(entry.Files) != 16 || !in(onDesktop, photos...) {
		t.Fatalf("%d files left on the desktop", len(entry.Files))
	}
	if in(onPhone, "new.txt") {
		t.Error("a file was received without the access")
	}

	for _, name := range photos {
		os.Rename(filepath.Join(hidden, name), filepath.Join(onPhone, name))
	}
	g.withdrawn.Store(false)
	phone.CheckStorage()
	eventually(t, "the new file on the phone", func() bool { return in(onPhone, "new.txt") })
	if res := syncNow(t, phone.Core); !res.Done || !in(onDesktop, photos...) || !in(onPhone, photos...) {
		t.Fatalf("sync %+v, photos on the desktop %v, on the phone %v", res, in(onDesktop, photos...), in(onPhone, photos...))
	}
	if got := problems(t, phone.Core); slices.Contains(got, "no-file-access") {
		t.Errorf("problems %v once the access is back", got)
	}
}

// TestStorageAccessMissingAtStart: Android restarts the app when the access
// is withdrawn; the folders it hides wait, the app's own go on.
func TestStorageAccessMissingAtStart(t *testing.T) {
	g := &gallery{}
	phone, desktop := newPair(t, g, nil)
	g.shared = filepath.Join(phone.dir, "docs")
	docs, onDesktop := share(t, phone, desktop, "docs")
	notes, notesOnDesktop := share(t, phone, desktop, "notes")
	os.WriteFile(filepath.Join(docs, "photo.jpg"), []byte("a photo"), 0o644)
	os.WriteFile(filepath.Join(notes, "note.txt"), []byte("a note"), 0o644)
	if res := syncNow(t, phone.Core); !res.Done {
		t.Fatalf("sync %+v", res)
	}
	phone.Stop()

	g.withdrawn.Store(true)
	os.Rename(filepath.Join(docs, "photo.jpg"), filepath.Join(phone.dir, "photo.jpg"))
	os.WriteFile(filepath.Join(notes, "note.txt"), []byte("a longer note"), 0o644)
	again := startIn(t, phone.dir, "phone", "", g, nil)
	if res := syncNow(t, again); !res.Done || res.Connected != 1 {
		t.Fatalf("sync %+v", res)
	}
	var folders []struct{ ID, State, Error string }
	call(t, again, "GET", "/folders", nil, &folders)
	for _, f := range folders {
		if (f.ID == "docs") != (f.State == "error") {
			t.Errorf("folder %+v", f)
		}
	}
	if _, err := os.Stat(filepath.Join(onDesktop, "photo.jpg")); err != nil {
		t.Errorf("the photo is gone from the desktop: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(notesOnDesktop, "note.txt")); string(b) != "a longer note" {
		t.Errorf("the note on the desktop: %q", b)
	}
}
