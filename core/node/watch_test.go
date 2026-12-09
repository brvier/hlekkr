//go:build linux || darwin

package node

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"hlekkr/core/brand"
)

func TestReservedPath(t *testing.T) {
	root := filepath.FromSlash("/data/photos")
	for p, want := range map[string]bool{
		"/data/photos":                              false,
		"/data/photos/a.jpg":                        false,
		"/data/photos/" + brand.ReservedDir:         true,
		"/data/photos/" + brand.ReservedDir + "/t":  true,
		"/data/photos/" + brand.ReservedDir + "x":   false,
		"/data/photos/sub/" + brand.ReservedDir:     false,
		"/data/other/" + brand.ReservedDir + "/tmp": false,
	} {
		if got := reservedPath(root, filepath.FromSlash(p)); got != want {
			t.Errorf("reservedPath(%q) = %v, want %v", p, got, want)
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
	w, err := startWatcher(root, func() {
		select {
		case events <- struct{}{}:
		default:
		}
	}, func(err error) { t.Errorf("watcher: %v", err) })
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

	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "late"), []byte("4"), 0o644); err != nil {
		t.Fatal(err)
	}
	select {
	case <-events:
		t.Fatal("a change was reported after Close")
	case <-time.After(time.Second):
	}
}
