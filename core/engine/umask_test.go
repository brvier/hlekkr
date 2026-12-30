//go:build unix

package engine

import (
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// diskModes returns the permissions of everything in dir.
func diskModes(t *testing.T, dir string) map[string]fs.FileMode {
	t.Helper()
	out := map[string]fs.FileMode{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == dir {
			return err
		}
		if d.Name() == ".hlekkr" {
			return filepath.SkipDir
		}
		st, err := d.Info()
		name, _ := filepath.Rel(dir, p)
		out[name] = st.Mode().Perm()
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// TestOrdinaryPermissions: what comes to a device that leaves permissions
// alone, or without any, can be read by the other users of the computer like
// any file made by hand, even by a daemon that keeps its own files to itself.
// What nobody else could read where it comes from is still closed to them.
func TestOrdinaryPermissions(t *testing.T) {
	defer syscall.Umask(syscall.Umask(0o077))
	a, da := onDisk(t, "a", Config{SyncPermissions: true})
	server, ds := onDisk(t, "server", Config{})
	c, dc := onDisk(t, "c", Config{SyncPermissions: true})
	makeAll(t, da, map[string]string{"site/page.html": "text", "site/run.sh": "script", "ssh/id": "private"})
	for name, mode := range map[string]fs.FileMode{
		"site": 0o775, "site/page.html": 0o664, "site/run.sh": 0o755, "ssh": 0o700, "ssh/id": 0o600,
	} {
		if err := os.Chmod(filepath.Join(da, name), mode); err != nil {
			t.Fatal(err)
		}
	}
	syncAll(t, a, server, c)
	want := map[string]fs.FileMode{"site": 0o755, "site/page.html": 0o644, "site/run.sh": 0o644, "ssh": 0o700, "ssh/id": 0o600}
	if got := diskModes(t, ds); !maps.Equal(got, want) {
		t.Fatalf("received by the server: %v, want %v", got, want)
	}

	makeAll(t, ds, map[string]string{"new/page.html": "made by the server"})
	// The date of the content tells the versions apart: the server is the
	// last to have changed this one.
	makeAll(t, ds, map[string]string{"site/page.html": "changed by the server"})
	server.clock.tick()
	syncAll(t, a, server, c)
	want = map[string]fs.FileMode{
		"site": 0o775, "site/page.html": 0o664, "site/run.sh": 0o755, "ssh": 0o700, "ssh/id": 0o600,
		"new": 0o755, "new/page.html": 0o644,
	}
	for _, dir := range []string{da, dc} {
		if got := diskModes(t, dir); !maps.Equal(got, want) {
			t.Fatalf("made by the server: %v, want %v", got, want)
		}
	}
}
