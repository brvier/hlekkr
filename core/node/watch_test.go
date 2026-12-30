//go:build linux || darwin

package node

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"hlekkr/core/brand"
	"hlekkr/core/engine"
	"hlekkr/core/fsys"
	"hlekkr/core/identity"
	"hlekkr/core/index"
)

// excluding returns the names that a folder with these exclusion patterns does
// not synchronize.
func excluding(t *testing.T, list ...string) func(name string) bool {
	t.Helper()
	db, err := index.Open(filepath.Join(t.TempDir(), "index.db"), index.Options{})
	must(t, err)
	t.Cleanup(func() { db.Close() })
	disk, err := fsys.NewBasicFS(t.TempDir())
	must(t, err)
	return engine.New(engine.Config{ID: "f", Ignores: list}, disk, db, identity.DeviceID{}, time.Now, nil).Excluded
}

func TestPassedOver(t *testing.T) {
	root := filepath.FromSlash("/data/photos")
	for _, tc := range []struct {
		patterns []string
		path     string
		want     bool
	}{
		{nil, "/data/photos", false},
		{nil, "/data/photos/a.jpg", false},
		{nil, "/data/photos/" + brand.ReservedDir, true},
		{nil, "/data/photos/" + brand.ReservedDir + "/t", true},
		{nil, "/data/photos/" + brand.ReservedDir + "x", false},
		{nil, "/data/photos/sub/" + brand.ReservedDir, false},
		{nil, "/data/other/" + brand.ReservedDir + "/tmp", false},
		{[]string{"*.log"}, "/data/photos/sub/debug.log", true},
		{[]string{"cache"}, "/data/photos/sub/cache/deep/a.jpg", true},
		{[]string{"/cache"}, "/data/photos/sub/cache/a.jpg", false},
		// The names above the root are not in the folder.
		{[]string{"photos", "data"}, "/data/photos/a.jpg", false},
		{[]string{"other"}, "/data/other/a.jpg", false},
		// Nor is the root itself something that a pattern excludes.
		{[]string{"*"}, "/data/photos", false},
		{[]string{"*"}, "/data/photos/a.jpg", true},
		// As a Mac writes it: "é" in two characters.
		{[]string{"caf\u00e9"}, "/data/photos/cafe\u0301/a.jpg", true},
	} {
		if got := passedOver(root, filepath.FromSlash(tc.path), excluding(t, tc.patterns...)); got != tc.want {
			t.Errorf("%q excluded by %q: %v, want %v", tc.path, tc.patterns, got, tc.want)
		}
	}
}

// quiet waits until the watcher has said nothing for a while: one change
// can be reported in several times.
func quiet(events chan struct{}) {
	for {
		select {
		case <-events:
		case <-time.After(time.Second):
			return
		}
	}
}

// TestWatcherReportsChanges runs against the system's own notification
// (inotify, FSEvents): every kind of change below the root asks for a scan,
// and what the daemon writes in its reserved directory does not.
func TestWatcherReportsChanges(t *testing.T) {
	root := t.TempDir()
	old := filepath.Join(root, "sub", "old")
	if err := os.Mkdir(filepath.Dir(old), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(old, []byte("before"), 0o644); err != nil {
		t.Fatal(err)
	}
	events := make(chan struct{}, 1)
	w, err := startWatcher(root, excluding(t), func() { signal(events) })
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	steps := []struct {
		name string
		do   func() error
	}{
		{"a new file", func() error { return os.WriteFile(filepath.Join(root, "new"), []byte("1"), 0o644) }},
		{"a file written in place", func() error {
			f, err := os.OpenFile(old, os.O_WRONLY|os.O_APPEND, 0)
			if err != nil {
				return err
			}
			if _, err := f.WriteString(" and after"); err != nil {
				f.Close()
				return err
			}
			return f.Close()
		}},
		{"a change of mode", func() error { return os.Chmod(old, 0o600) }},
		{"a new directory", func() error { return os.Mkdir(filepath.Join(root, "dir"), 0o755) }},
		{"a file in the new directory", func() error {
			return os.WriteFile(filepath.Join(root, "dir", "inner"), []byte("2"), 0o644)
		}},
		{"a rename", func() error { return os.Rename(filepath.Join(root, "new"), filepath.Join(root, "renamed")) }},
		{"a removal", func() error { return os.Remove(filepath.Join(root, "renamed")) }},
	}
	for _, s := range steps {
		quiet(events)
		if err := s.do(); err != nil {
			t.Fatalf("%s: %v", s.name, err)
		}
		select {
		case <-events:
		case <-time.After(10 * time.Second):
			t.Fatalf("%s: not reported", s.name)
		}
	}

	quiet(events)
	reserved := filepath.Join(root, brand.ReservedDir)
	if err := os.MkdirAll(filepath.Join(reserved, "tmp"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(reserved, "tmp", "part"), []byte("3"), 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case <-events:
		t.Fatal("a write in the reserved directory was reported")
	case <-time.After(2 * time.Second):
	}

	if added, err := w.complete(); added || err != nil || w.lost() {
		t.Fatalf("the watcher missed something: added %v, %v, lost %v", added, err, w.lost())
	}
	w.Close()
	if err := os.WriteFile(filepath.Join(root, "late"), []byte("4"), 0o644); err != nil {
		t.Fatal(err)
	}
	select {
	case <-events:
		t.Fatal("a change was reported after Close")
	case <-time.After(time.Second):
	}
}

// TestWatcherPassesOverWhatIsExcluded: what is written in a file or a directory
// that is not synchronized is not reported. A directory that is renamed goes by
// its new name from then on.
func TestWatcherPassesOverWhatIsExcluded(t *testing.T) {
	root := t.TempDir()
	in := func(name string) string { return filepath.Join(root, filepath.FromSlash(name)) }
	write := func(name string) func() error {
		return func() error { return os.WriteFile(in(name), []byte(name), 0o644) }
	}
	must(t, os.MkdirAll(in("build/there/before"), 0o755))
	must(t, os.MkdirAll(in("src/lib"), 0o755))
	events := make(chan struct{}, 1)
	w, err := startWatcher(root, excluding(t, "*.log", "build"), func() { signal(events) })
	must(t, err)
	defer w.Close()
	for _, s := range []struct {
		name     string
		do       func() error
		reported bool
	}{
		{"a log", write("src/debug.log"), false},
		{"a line more in it", write("src/debug.log"), false},
		{"a file in an excluded directory", write("build/there/before/out.o"), false},
		{"a new directory in it", func() error { return os.MkdirAll(in("build/new/one"), 0o755) }, false},
		{"a new excluded directory", func() error { return os.MkdirAll(in("src/build/x"), 0o755) }, false},
		{"a file beside it", write("src/main.go"), true},
		{"a log renamed to a name that is synchronized", func() error { return os.Rename(in("src/debug.log"), in("src/notes.txt")) }, true},
		{"an excluded directory renamed so", func() error { return os.Rename(in("build"), in("kept")) }, true},
		{"a file deep in it", write("kept/there/before/kept.txt"), true},
		{"a file in a directory made while it was excluded", write("kept/new/one/kept.txt"), true},
		{"a directory given an excluded name", func() error { return os.Rename(in("src"), in("build")) }, true},
		{"a file in it", write("build/main.go"), false},
		{"a file deep in it", write("build/lib/lib.go"), false},
		{"a file elsewhere", write("other.txt"), true},
	} {
		quiet(events)
		must(t, s.do())
		wait := 30 * time.Second
		if !s.reported {
			wait = 1500 * time.Millisecond
		}
		select {
		case <-events:
			if !s.reported {
				t.Errorf("%s: reported", s.name)
			}
		case <-time.After(wait):
			if s.reported {
				t.Errorf("%s: not reported", s.name)
			}
		}
	}
}
