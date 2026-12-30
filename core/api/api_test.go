package api

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// shortDir returns a directory for a socket. Not t.TempDir: with the test's
// name in it, a socket's path gets too long, on a Mac first.
func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "api")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func prepareSocketDir(socket string) error {
	root, err := openSocketDir(socket)
	if err != nil {
		return err
	}
	return root.Close()
}

func removeStale(socket string) error {
	root, err := openSocketDir(socket)
	if err != nil {
		return err
	}
	defer root.Close()
	return removeStaleSocket(root, filepath.Base(socket))
}

func TestPrepareSocketDir(t *testing.T) {
	root := t.TempDir()
	socket := filepath.Join(root, "private", "hlekkr.sock")
	if err := prepareSocketDir(socket); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(filepath.Dir(socket))
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && st.Mode().Perm()&0o077 != 0 {
		t.Fatalf("new socket directory is accessible: %o", st.Mode().Perm())
	}

	if runtime.GOOS == "windows" {
		return
	}
	// Others may list the directory, as they can a runtime directory made by
	// systemd or in a container; not write to it, where they could put their
	// own socket.
	for mode, accepted := range map[os.FileMode]bool{0o700: true, 0o750: true, 0o755: true, 0o775: false, 0o757: false, 0o720: false, 0o777 | os.ModeSticky: false} {
		dir := filepath.Join(root, "dir")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, mode); err != nil {
			t.Fatal(err)
		}
		if err := prepareSocketDir(filepath.Join(dir, "hlekkr.sock")); (err == nil) != accepted {
			t.Errorf("socket directory in mode %v: %v, want accepted: %v", mode, err, accepted)
		}
	}
}

func TestPrepareSocketDirRejectsSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix socket and symlink test")
	}
	root := t.TempDir()
	real := filepath.Join(root, "real")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if err := prepareSocketDir(filepath.Join(link, "hlekkr.sock")); err == nil {
		t.Fatal("symlink socket directory accepted")
	}
}

func TestRemoveStaleSocketRejectsSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix socket and symlink test")
	}
	root := filepath.Join(shortDir(t), "state")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(root, "real.sock")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: real, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	ln.SetUnlinkOnClose(false)
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link.sock")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if err := removeStale(link); err == nil {
		t.Fatal("symlink socket accepted")
	}
	if _, err := os.Lstat(real); err != nil {
		t.Fatalf("target socket was removed: %v", err)
	}
}

func TestRemoveStaleSocket(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix socket test")
	}
	dir := filepath.Join(shortDir(t), "state")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "hlekkr.sock")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	ln.SetUnlinkOnClose(false)
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	// A socket left by an older daemon may have umask-derived permissions.
	// The private parent makes those permissions safe to clean up.
	if err := os.Chmod(path, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := removeStale(path); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("stale socket remains: %v", err)
	}
}

func TestServeCreatesPrivateSocketAndRemovesOnlyItsOwnSocket(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix socket test")
	}
	dir := filepath.Join(shortDir(t), "state")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(dir, "hlekkr.sock")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, nil, socket) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		select {
		case err := <-done:
			t.Fatalf("Serve returned before creating the socket: %v", err)
		default:
		}
		st, err := os.Lstat(socket)
		if err == nil {
			if st.Mode()&os.ModeSocket == 0 {
				t.Fatalf("socket has mode %v", st.Mode())
			}
			if st.Mode().Perm() != 0o600 {
				t.Fatalf("socket mode is %o, want 0600", st.Mode().Perm())
			}
			break
		}
		if !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatal("socket was not created")
		}
		time.Sleep(10 * time.Millisecond)
	}
	conn, err := net.DialTimeout("unix", socket, time.Second)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	conn.Close()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not stop")
	}
	if _, err := os.Lstat(socket); !os.IsNotExist(err) {
		t.Fatalf("socket was not removed: %v", err)
	}
}
