//go:build unix

package fsys

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// TestRenameNoReplace: whatever renames, a name that is taken stays as it is.
func TestRenameNoReplace(t *testing.T) {
	mem := NewMemFS("t", time.Now)
	disk, err := NewBasicFS(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		fs     FS
		rename func(from, to string) error
	}{
		"memory": {mem, mem.RenameNoReplace},
		"disk":   {disk, disk.RenameNoReplace},
		"disk without support": {disk, func(from, to string) error {
			return lookThenRename(filepath.Join(disk.Root(), from), filepath.Join(disk.Root(), to))
		}},
	} {
		t.Run(name, func(t *testing.T) {
			put(t, c.fs, "a", "one")
			put(t, c.fs, "b", "two")
			if err := c.rename("a", "b"); !IsExist(err) {
				t.Fatalf("over a file: %v", err)
			}
			if get(t, c.fs, "a") != "one" || get(t, c.fs, "b") != "two" {
				t.Fatal("something moved")
			}
			if err := c.rename("a", "c"); err != nil {
				t.Fatal(err)
			}
			if _, err := c.fs.Lstat("a"); !IsNotExist(err) || get(t, c.fs, "c") != "one" {
				t.Fatalf("not renamed: %v", err)
			}
			if err := c.rename("gone", "d"); !IsNotExist(err) {
				t.Fatalf("a missing file: %v", err)
			}
			c.fs.Remove("b")
			c.fs.Remove("c")
		})
	}
}

// TestExchange swaps entries of different types, or says it cannot.
func TestExchange(t *testing.T) {
	mem := NewMemFS("t", time.Now)
	disk, err := NewBasicFS(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, f := range map[string]FS{"memory": mem, "disk": disk} {
		t.Run(name, func(t *testing.T) {
			put(t, f, "file", "content")
			if err := f.Mkdir("dir", 0o755); err != nil {
				t.Fatal(err)
			}
			err := f.Exchange("file", "dir")
			if name == "disk" && errors.Is(err, errors.ErrUnsupported) {
				t.Skip("the filesystem of the tests cannot swap two entries")
			}
			if err != nil {
				t.Fatal(err)
			}
			if st, err := f.Lstat("file"); err != nil || !st.IsDir() || get(t, f, "dir") != "content" {
				t.Fatalf("not swapped: %v %v", st, err)
			}
			if err := f.Exchange("dir", "missing"); !IsNotExist(err) {
				t.Fatalf("with a missing entry: %v", err)
			}
		})
	}
	mem.NoExchange()
	if err := mem.Exchange("file", "dir"); !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("refused: %v", err)
	}
}

// TestChmodOfASharedDirectory: the permissions given to a directory say nothing
// of the group that what is made in it belongs to, nor of who may delete it.
func TestChmodOfASharedDirectory(t *testing.T) {
	root := t.TempDir()
	b, err := NewBasicFS(root)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "team")
	if err := os.Mkdir(dir, 0o775); err != nil {
		t.Fatal(err)
	}
	const shared = os.ModeSetgid | os.ModeSticky
	if err := os.Chmod(dir, 0o775|shared); err != nil {
		t.Fatal(err)
	}
	if err := b.Chmod("team", 0o750); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(dir); err != nil || st.Mode() != os.ModeDir|shared|0o750 {
		t.Fatalf("%v %v", st.Mode(), err)
	}
}

// TestRmdirLeavesFiles: a file that took the place of a directory stays.
func TestRmdirLeavesFiles(t *testing.T) {
	disk, err := NewBasicFS(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, f := range map[string]FS{"memory": NewMemFS("t", time.Now), "disk": disk} {
		put(t, f, "x", "content")
		if err := f.Rmdir("x"); err == nil || get(t, f, "x") != "content" {
			t.Fatalf("%s: a file was removed as a directory: %v", name, err)
		}
		f.Mkdir("d", 0o755)
		put(t, f, "d/x", "content")
		if err := f.Rmdir("d"); err == nil {
			t.Fatalf("%s: a directory that holds something was removed", name)
		}
	}
}

// TestOpenOnlyRegularFiles: opening a named pipe does not wait for a writer.
func TestOpenOnlyRegularFiles(t *testing.T) {
	dir := t.TempDir()
	disk, err := NewBasicFS(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	os.Mkdir(filepath.Join(dir, "dir"), 0o755)
	done := make(chan error)
	for _, name := range []string{"pipe", "dir"} {
		go func() {
			f, err := disk.Open(name)
			if err == nil {
				f.Close()
			}
			done <- err
		}()
		select {
		case err := <-done:
			if !errors.Is(err, ErrNotRegular) {
				t.Fatalf("%s: %v", name, err)
			}
		case <-time.After(30 * time.Second):
			t.Fatalf("%s: still opening it", name)
		}
	}
}

func put(t *testing.T, f FS, name, content string) {
	t.Helper()
	w, err := f.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(content)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
}

func get(t *testing.T, f FS, name string) string {
	t.Helper()
	r, err := f.Open(name)
	if errors.Is(err, fs.ErrNotExist) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	b := make([]byte, 100)
	n, _ := r.Read(b)
	return string(b[:n])
}
