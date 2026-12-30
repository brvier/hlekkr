package fsys

import (
	"os"
	"testing"
	"time"
)

// TestNothingBelowFilesAndLinks: below a file, and below a link whatever it
// leads to, nothing exists, on the disk as in memory. The engine looks there
// each time a directory has been replaced: it is no failure of the disk.
func TestNothingBelowFilesAndLinks(t *testing.T) {
	disk, err := NewBasicFS(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for where, f := range map[string]FS{"disk": disk, "memory": NewMemFS("t", time.Now)} {
		if err := f.MkdirAll("dir/sub/deep", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := f.Symlink("dir", "link"); err != nil {
			t.Fatal(err)
		}
		w, err := f.OpenFile("file", os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		w.Close()
		ops := map[string]func(name string) error{
			"lstat":    func(name string) error { _, err := f.Lstat(name); return err },
			"readdir":  func(name string) error { _, err := f.ReadDir(name); return err },
			"readlink": func(name string) error { _, err := f.Readlink(name); return err },
			"open":     func(name string) error { _, err := f.Open(name); return err },
			"create": func(name string) error {
				_, err := f.OpenFile(name+"-new", os.O_CREATE|os.O_WRONLY, 0o644)
				return err
			},
			"mkdir":   func(name string) error { return f.Mkdir(name+"-new", 0o755) },
			"symlink": func(name string) error { return f.Symlink("file", name+"-new") },
			"chmod":   func(name string) error { return f.Chmod(name, 0o700) },
			"chtimes": func(name string) error { return f.Chtimes(name, time.Unix(1, 0)) },
			"syncdir": func(name string) error { return f.SyncDir(name) },
			"take":    func(name string) error { return f.RenameNoReplace(name, "taken") },
			"put":     func(name string) error { return f.RenameNoReplace("file", name+"-new") },
			"remove":  func(name string) error { return f.Remove(name) },
			"rmdir":   func(name string) error { return f.Rmdir(name) },
		}
		for op, do := range ops {
			for _, name := range []string{"file/sub", "file/sub/deep", "link/sub", "link/sub/deep"} {
				if err := do(name); !IsNotExist(err) {
					t.Errorf("%s: %s %s: %v", where, op, name, err)
				}
			}
		}
		if entries, err := f.ReadDir("dir/sub"); err != nil || len(entries) != 1 {
			t.Errorf("%s: the directory the link leads to holds %v, %v", where, entries, err)
		}
	}
}
