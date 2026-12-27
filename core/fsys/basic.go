package fsys

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// BasicFS is the real filesystem below a root directory.
type BasicFS struct {
	root string
}

// NewBasicFS returns a filesystem rooted at dir (made absolute).
func NewBasicFS(dir string) (*BasicFS, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	return &BasicFS{root: abs}, nil
}

// Root returns the absolute root directory.
func (b *BasicFS) Root() string { return b.root }

func (b *BasicFS) path(name string) (string, error) {
	if !ValidName(name) {
		return "", &fs.PathError{Op: "resolve", Path: name, Err: ErrInvalidName}
	}
	if name == "." {
		return b.root, nil
	}
	return filepath.Join(b.root, filepath.FromSlash(name)), nil
}

// checkParents refuses to follow a symlink in any parent directory of name,
// so that a synced symlink can never redirect writes outside the folder.
func (b *BasicFS) checkParents(name string) error {
	if name == "." || !strings.Contains(name, "/") {
		return nil
	}
	parts := strings.Split(name, "/")
	cur := b.root
	for _, p := range parts[:len(parts)-1] {
		cur = filepath.Join(cur, p)
		st, err := os.Lstat(cur)
		if err != nil {
			return err
		}
		if st.Mode()&fs.ModeSymlink != 0 {
			return &fs.PathError{Op: "resolve", Path: name, Err: ErrInvalidName}
		}
	}
	return nil
}

func (b *BasicFS) resolve(name string) (string, error) {
	p, err := b.path(name)
	if err != nil {
		return "", err
	}
	if err := b.checkParents(name); err != nil {
		return "", err
	}
	return p, nil
}

func (b *BasicFS) Lstat(name string) (fs.FileInfo, error) {
	p, err := b.resolve(name)
	if err != nil {
		return nil, err
	}
	return os.Lstat(p)
}

func (b *BasicFS) ReadDir(name string) ([]fs.FileInfo, error) {
	p, err := b.resolve(name)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(p)
	if err != nil {
		return nil, err
	}
	out := make([]fs.FileInfo, 0, len(entries))
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			if os.IsNotExist(err) {
				continue // removed since the listing
			}
			return nil, err
		}
		out = append(out, composed(p, info))
	}
	slices.SortFunc(out, func(a, b fs.FileInfo) int { return strings.Compare(a.Name(), b.Name()) })
	return out, nil
}

func (b *BasicFS) Open(name string) (File, error) {
	p, err := b.resolve(name)
	if err != nil {
		return nil, err
	}
	f, err := os.OpenFile(p, os.O_RDONLY|noFollow, 0)
	if err != nil {
		return nil, err
	}
	return f, nil
}

func (b *BasicFS) OpenFile(name string, flag int, perm fs.FileMode) (File, error) {
	p, err := b.resolve(name)
	if err != nil {
		return nil, err
	}
	f, err := os.OpenFile(p, flag|noFollow, perm)
	if err != nil {
		return nil, err
	}
	return f, nil
}

func (b *BasicFS) Mkdir(name string, perm fs.FileMode) error {
	p, err := b.resolve(name)
	if err != nil {
		return err
	}
	return os.Mkdir(p, perm)
}

func (b *BasicFS) MkdirAll(name string, perm fs.FileMode) error {
	if !ValidName(name) {
		return &fs.PathError{Op: "mkdirall", Path: name, Err: ErrInvalidName}
	}
	if name == "." {
		return os.MkdirAll(b.root, perm)
	}
	// Create each missing component, checking every existing component with
	// Lstat. Unlike resolve, this also works when the parents do not exist
	// yet, and unlike a plain MkdirAll it never follows a final symlink.
	cur := b.root
	for _, part := range strings.Split(name, "/") {
		cur = filepath.Join(cur, part)
		st, err := os.Lstat(cur)
		if os.IsNotExist(err) {
			if err := os.Mkdir(cur, perm); err != nil && !os.IsExist(err) {
				return err
			}
			st, err = os.Lstat(cur)
		}
		if err != nil {
			return err
		}
		if st.Mode()&fs.ModeSymlink != 0 || !st.IsDir() {
			return &fs.PathError{Op: "mkdirall", Path: name, Err: ErrInvalidName}
		}
	}
	return nil
}

func (b *BasicFS) Remove(name string) error {
	p, err := b.resolve(name)
	if err != nil {
		return err
	}
	return os.Remove(p)
}

func (b *BasicFS) RemoveAll(name string) error {
	if name == "." {
		return &fs.PathError{Op: "removeall", Path: name, Err: ErrInvalidName}
	}
	p, err := b.resolve(name)
	if err != nil {
		return err
	}
	return os.RemoveAll(p)
}

func (b *BasicFS) Rename(oldname, newname string) error {
	po, err := b.resolve(oldname)
	if err != nil {
		return err
	}
	pn, err := b.resolve(newname)
	if err != nil {
		return err
	}
	return os.Rename(po, pn)
}

func (b *BasicFS) Symlink(target, name string) error {
	p, err := b.resolve(name)
	if err != nil {
		return err
	}
	return os.Symlink(target, p)
}

func (b *BasicFS) Readlink(name string) (string, error) {
	p, err := b.resolve(name)
	if err != nil {
		return "", err
	}
	return os.Readlink(p)
}

func (b *BasicFS) Chtimes(name string, mtime time.Time) error {
	p, err := b.resolve(name)
	if err != nil {
		return err
	}
	st, err := os.Lstat(p)
	if err != nil {
		return err
	}
	if st.Mode()&fs.ModeSymlink != 0 {
		return lchtimes(p, mtime)
	}
	return os.Chtimes(p, mtime, mtime)
}

func (b *BasicFS) Chmod(name string, mode fs.FileMode) error {
	p, err := b.resolve(name)
	if err != nil {
		return err
	}
	return os.Chmod(p, mode)
}

func (b *BasicFS) SyncDir(name string) error {
	p, err := b.resolve(name)
	if err != nil {
		return err
	}
	d, err := os.Open(p)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
