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
	public := filepath.Join(root, "public")
	if err := os.Mkdir(public, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(public, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := prepareSocketDir(filepath.Join(public, "hlekkr.sock")); err == nil {
		t.Fatal("permissive socket directory accepted")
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
	root := filepath.Join(t.TempDir(), "state")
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
	if err := removeStaleSocket(link); err == nil {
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
	dir := filepath.Join(t.TempDir(), "state")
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
	if err := removeStaleSocket(path); err != nil {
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
	dir := filepath.Join(t.TempDir(), "state")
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
