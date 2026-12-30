//go:build unix

package fsys

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// TestSyncFile: a file and a directory can be synced by their name; nothing
// that has taken this name can make the caller follow it elsewhere or wait.
func TestSyncFile(t *testing.T) {
	dir := t.TempDir()
	b, err := NewBasicFS(dir)
	if err != nil {
		t.Fatal(err)
	}
	in := func(name string) string { return filepath.Join(dir, name) }
	do(t, os.WriteFile(in("file"), []byte("content"), 0o644), os.Mkdir(in("dir"), 0o755),
		os.Symlink("file", in("link")), unix.Mkfifo(in("pipe"), 0o644), os.WriteFile(in("closed"), nil, 0o200))
	for _, name := range []string{"file", "dir", ".", "pipe"} {
		if err := b.SyncFile(name); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := b.WriteError("file"); err != nil {
		t.Errorf("file: %v", err)
	}
	for what, ask := range map[string]func(string) error{"SyncFile": b.SyncFile, "WriteError": b.WriteError} {
		if err := ask("missing"); !IsNotExist(err) {
			t.Errorf("%s, missing: %v", what, err)
		}
		if err := ask("link"); err == nil {
			t.Errorf("%s: a link was followed", what)
		}
		if err := ask("closed"); !errors.Is(err, fs.ErrPermission) && os.Geteuid() != 0 {
			t.Errorf("%s, closed: %v", what, err)
		}
	}
}

// TestSyncBehindALink: the root may be a link, which the user chose.
func TestSyncBehindALink(t *testing.T) {
	dir := t.TempDir()
	real, link := filepath.Join(dir, "real"), filepath.Join(dir, "link")
	do(t, os.Mkdir(real, 0o755), os.WriteFile(filepath.Join(real, "file"), nil, 0o644), os.Symlink(real, link))
	b, err := NewBasicFS(link)
	if err != nil {
		t.Fatal(err)
	}
	do(t, b.SyncFile("."), b.SyncDir("."), b.SyncFile("file"))
}

// TestSyncAllOnlyWhereItCounts: a filesystem that is not known to sync as a
// whole says so.
func TestSyncAllOnlyWhereItCounts(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("a list of Linux filesystems")
	}
	b, err := NewBasicFS("/proc/self")
	if err != nil {
		t.Fatal(err)
	}
	if err := b.SyncAll(); !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("/proc: %v", err)
	}
}

// TestPowerCutAfterSync: what a MemFS keeps of the changes that SyncFile and
// SyncAll were told of.
func TestPowerCutAfterSync(t *testing.T) {
	change := func(m *MemFS, clock time.Time) {
		do(t, m.WriteFile("a/old.txt", []byte("new"), clock), m.WriteFile("c/new.txt", []byte("other"), clock), m.Chmod("b", 0o700))
	}
	const before = "a/, a/old.txt=old content of a/old.txt, b/, b/other.txt=old content of b/other.txt"

	m, clock := powerFS(t)
	change(m, *clock)
	m.Crash()
	if got := describe(m); got != before {
		t.Errorf("nothing synced: %s", got)
	}

	m, clock = powerFS(t)
	change(m, *clock)
	do(t, m.SyncFile("a/old.txt"), m.SyncFile("a"))
	m.Crash()
	if got := describe(m); got != "a/, a/old.txt=new, b/, b/other.txt=old content of b/other.txt" {
		t.Errorf("a file and its directory synced: %s", got)
	}

	m, clock = powerFS(t)
	change(m, *clock)
	do(t, m.SyncAll())
	m.Crash()
	if got := describe(m); got != "a/, a/old.txt=new, b/, b/other.txt=old content of b/other.txt, c/, c/new.txt=other" {
		t.Errorf("all synced: %s", got)
	}
	if st, err := m.Lstat("b"); err != nil || st.Mode().Perm() != 0o700 {
		t.Errorf("all synced: %v %v", st, err)
	}
}

// TestSpace: the room left is counted in bytes, on the filesystem of the root.
func TestSpace(t *testing.T) {
	dir := t.TempDir()
	b, err := NewBasicFS(dir)
	if err != nil {
		t.Fatal(err)
	}
	free, total, err := b.Space()
	if errors.Is(err, errors.ErrUnsupported) {
		t.Skip(err)
	}
	if err != nil || free < 0 || free > total || total < 1<<20 {
		t.Fatalf("%d bytes free of %d: %v", free, total, err)
	}
	if _, err := os.Stat("/bin/df"); err == nil && runtime.GOOS == "linux" {
		out, err := exec.Command("/bin/df", "--output=size", "-B1", dir).Output()
		if err != nil {
			t.Skip(err)
		}
		if fields := strings.Fields(string(out)); fields[len(fields)-1] != fmt.Sprint(total) {
			t.Fatalf("%d bytes in all, df says %q", total, out)
		}
	}
}
