package node

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/engine"
)

// appliedLog keeps what Options.Applied is given.
type appliedLog struct {
	mu    sync.Mutex
	roots map[string]bool
	names map[string]int
	calls int
}

func (l *appliedLog) add(root string, names []string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls++
	l.roots[root] = true
	for _, name := range names {
		l.names[name]++
	}
}

func (l *appliedLog) has(names ...string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return !slices.ContainsFunc(names, func(name string) bool { return l.names[name] == 0 })
}

func (l *appliedLog) reset() (calls int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	calls = l.calls
	l.calls, l.names = 0, map[string]int{}
	return calls
}

// TestAppliedNamesTheFiles: the host of a phone is told of every file that
// changed on the disk without the user, many at a time: received, replaced,
// deleted, kept as a conflict copy, or chosen among two versions.
func TestAppliedNamesTheFiles(t *testing.T) {
	log := &appliedLog{roots: map[string]bool{}, names: map[string]int{}}
	phone := newTestNodeWith(t, "phone", func(o *Options) { o.Applied = log.add })
	hub := newTestNode(t, "hub")
	link(t, phone, hub)
	on := func(n *tnode, name string) string { return filepath.Join(n.folder, name) }
	received := func(what string, names ...string) {
		t.Helper()
		waitFor(t, what, 3*time.Minute, func() bool { return log.has(names...) })
	}

	os.Mkdir(on(hub, "album"), 0o755)
	var photos []string
	for i := range 250 {
		photos = append(photos, fmt.Sprintf("album/photo%03d.jpg", i))
		os.WriteFile(on(hub, photos[i]), []byte(fmt.Sprint("photo ", i)), 0o644)
	}
	received("the photos", photos...)
	if calls := log.reset(); calls > 20 {
		t.Errorf("%d calls for %d files", calls, len(photos))
	}
	if !log.roots[phone.folder] {
		t.Errorf("folders: %v", log.roots)
	}
	for _, name := range photos[:2] {
		if readFile(on(phone, name)) != readFile(on(hub, name)) {
			t.Errorf("%s was named before it was there", name)
		}
	}

	os.WriteFile(on(hub, photos[0]), []byte("edited on the hub"), 0o644)
	os.Remove(on(hub, photos[1]))
	received("an edited photo and a deleted one", photos[0], photos[1])

	// Both edit a photo, the hub last, in a folder that it only sends: the
	// copy that keeps the other version is made here, and no one sends it.
	mine, theirs := filepath.Join(phone.dir, "received"), filepath.Join(hub.dir, "sent")
	must(t, phone.AddFolder(config.Folder{ID: "r", Path: mine, Devices: []string{hub.ID().String()}}))
	must(t, hub.AddFolder(config.Folder{ID: "r", Path: theirs, Type: "sendonly", Devices: []string{phone.ID().String()}}))
	os.WriteFile(filepath.Join(theirs, "photo.jpg"), []byte("a photo"), 0o644)
	received("a photo in the other folder", "photo.jpg")
	must(t, phone.SetPaused("r", true))
	os.WriteFile(filepath.Join(mine, "photo.jpg"), []byte("edited on the phone"), 0o644)
	os.WriteFile(filepath.Join(theirs, "photo.jpg"), []byte("edited on the hub"), 0o644)
	later := time.Now().Add(10 * time.Second)
	os.Chtimes(filepath.Join(theirs, "photo.jpg"), later, later)
	log.reset()
	must(t, phone.SetPaused("r", false))
	var conflicts []string
	waitFor(t, "the copy of the phone's version", time.Minute, func() bool {
		st, _ := phone.Folder("r")
		conflicts = st.Conflicts
		return len(conflicts) == 1
	})
	if !log.has("photo.jpg", conflicts[0]) {
		t.Errorf("the conflict copy %s was not named: %v", conflicts[0], log.names)
	}
	log.reset()
	kept, err := phone.ResolveConflict("r", conflicts[0], engine.KeepConflict)
	must(t, err)
	if kept != "photo.jpg" || !log.has(conflicts[0], kept) {
		t.Errorf("after the choice, kept %s: named %v", kept, log.names)
	}
}
