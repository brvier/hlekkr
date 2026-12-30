package fsys

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestNothingLeadsOutsideTheRoot: neither a name nor a symbolic link met on
// the way of one leads out of the folder. Both come from other devices: a link
// to a directory of the user, followed by files below it, would write there.
func TestNothingLeadsOutsideTheRoot(t *testing.T) {
	outside := t.TempDir()
	root, elsewhere := filepath.Join(outside, "folder"), filepath.Join(outside, "elsewhere")
	secret := filepath.Join(elsewhere, "private", "secret.txt")
	for path, data := range map[string]string{filepath.Join(root, "own.txt"): "own", secret: "secret"} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(elsewhere, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	f, err := NewBasicFS(root)
	if err != nil {
		t.Fatal(err)
	}
	// Each works on a directory that holds secret.txt.
	ops := map[string]func(dir string) error{
		"lstat":   func(dir string) error { _, err := f.Lstat(dir + "/secret.txt"); return err },
		"readdir": func(dir string) error { _, err := f.ReadDir(dir); return err },
		"open":    func(dir string) error { _, err := f.Open(dir + "/secret.txt"); return err },
		"write": func(dir string) error {
			_, err := f.OpenFile(dir+"/secret.txt", os.O_WRONLY|os.O_TRUNC, 0)
			return err
		},
		"create": func(dir string) error {
			_, err := f.OpenFile(dir+"/new", os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o644)
			return err
		},
		"mkdir":        func(dir string) error { return f.Mkdir(dir+"/new", 0o755) },
		"mkdirall":     func(dir string) error { return f.MkdirAll(dir+"/new/deep", 0o755) },
		"symlink":      func(dir string) error { return f.Symlink("own.txt", dir+"/new") },
		"chtimes":      func(dir string) error { return f.Chtimes(dir+"/secret.txt", time.Unix(1, 0)) },
		"chmod":        func(dir string) error { return f.Chmod(dir+"/secret.txt", 0o777) },
		"rename":       func(dir string) error { return f.Rename("own.txt", dir+"/secret.txt") },
		"rename out":   func(dir string) error { return f.Rename(dir+"/secret.txt", "taken.txt") },
		"move":         func(dir string) error { return f.RenameNoReplace("own.txt", dir+"/new") },
		"move out":     func(dir string) error { return f.RenameNoReplace(dir+"/secret.txt", "taken.txt") },
		"exchange":     func(dir string) error { return f.Exchange("own.txt", dir+"/secret.txt") },
		"exchange out": func(dir string) error { return f.Exchange(dir+"/secret.txt", "own.txt") },
		"remove":       func(dir string) error { return f.Remove(dir + "/secret.txt") },
		"remove all":   func(dir string) error { return f.RemoveAll(dir) },
	}
	before := treeBelow(t, outside)
	for op, do := range ops {
		for _, dir := range []string{"link/private", "../elsewhere/private", filepath.Dir(secret)} {
			if err := do(dir); err == nil {
				t.Errorf("%s in %q: no error", op, dir)
			}
		}
	}
	after := treeBelow(t, outside)
	for path, was := range before {
		if after[path] != was {
			t.Errorf("%s changed: %q, was %q", path, after[path], was)
		}
	}
	for path := range after {
		if _, ok := before[path]; !ok {
			t.Errorf("%s was made", path)
		}
	}
	// The link itself is an entry of the folder like another.
	if st, err := f.Lstat("link"); err != nil || st.Mode()&fs.ModeSymlink == 0 {
		t.Errorf("the link: %v, %v", st, err)
	}
	if err := f.Remove("link"); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(secret); err != nil {
		t.Errorf("removing the link removed what it leads to: %v", err)
	}
}

// treeBelow describes everything below dir: type, permissions, date and
// content.
func treeBelow(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		st, err := d.Info()
		if err != nil {
			return err
		}
		out[path] = st.Mode().String()
		if st.Mode().IsRegular() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			out[path] += " " + st.ModTime().String() + " " + string(data)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}
