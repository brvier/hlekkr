package fsys

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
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
		if !st.IsDir() {
			return &fs.PathError{Op: "resolve", Path: name, Err: fs.ErrNotExist}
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

// Lstat describes an entry, and where the root is a symlink, the directory it
// leads to: the user chose it, unlike a link found in the folder.
func (b *BasicFS) Lstat(name string) (fs.FileInfo, error) {
	p, err := b.resolve(name)
	if err != nil {
		return nil, err
	}
	if name == "." {
		return os.Stat(p)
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
	var failed *EntryError
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			if os.IsNotExist(err) {
				continue // removed since the listing
			}
			if failed == nil {
				failed = &EntryError{Err: err}
			}
			failed.Names = append(failed.Names, e.Name())
			continue
		}
		out = append(out, composed(p, info))
	}
	slices.SortFunc(out, func(a, b fs.FileInfo) int { return strings.Compare(a.Name(), b.Name()) })
	if failed != nil {
		return out, failed
	}
	return out, nil
}

func (b *BasicFS) Open(name string) (File, error) {
	p, err := b.resolve(name)
	if err != nil {
		return nil, err
	}
	// Opening a named pipe waits for a writer unless told not to, and what
	// is there may have changed since it was looked at: the type is read on
	// the open file.
	f, err := os.OpenFile(p, os.O_RDONLY|noFollow|nonBlock, 0)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err == nil && !st.Mode().IsRegular() {
		err = &fs.PathError{Op: "open", Path: p, Err: ErrNotRegular}
	}
	if err != nil {
		f.Close()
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

func (b *BasicFS) Rmdir(name string) error {
	p, err := b.resolve(name)
	if err != nil {
		return err
	}
	if err := syscall.Rmdir(p); err != nil {
		return &fs.PathError{Op: "rmdir", Path: p, Err: err}
	}
	return nil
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

func (b *BasicFS) RenameNoReplace(oldname, newname string) error {
	po, err := b.resolve(oldname)
	if err != nil {
		return err
	}
	pn, err := b.resolve(newname)
	if err != nil {
		return err
	}
	err = renameNoReplace(po, pn)
	if unsupported(err) {
		return lookThenRename(po, pn)
	}
	if err != nil {
		return &os.LinkError{Op: "rename", Old: po, New: pn, Err: err}
	}
	return nil
}

// lookThenRename is RenameNoReplace without the system's help: a file made
// between the two calls would be replaced, as short a time as can be.
func lookThenRename(po, pn string) error {
	if _, err := os.Lstat(pn); err == nil {
		return &os.LinkError{Op: "rename", Old: po, New: pn, Err: fs.ErrExist}
	} else if !os.IsNotExist(err) {
		return err
	}
	return os.Rename(po, pn)
}

func (b *BasicFS) Exchange(one, two string) error {
	p1, err := b.resolve(one)
	if err != nil {
		return err
	}
	p2, err := b.resolve(two)
	if err != nil {
		return err
	}
	err = exchange(p1, p2)
	if unsupported(err) {
		err = errors.ErrUnsupported
	}
	if err != nil {
		return &os.LinkError{Op: "exchange", Old: p1, New: p2, Err: err}
	}
	return nil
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

// Chmod leaves alone what permissions do not say of a directory: whose group
// gets what is made in it, and who may delete it.
func (b *BasicFS) Chmod(name string, mode fs.FileMode) error {
	p, err := b.resolve(name)
	if err != nil {
		return err
	}
	if st, err := os.Lstat(p); err == nil && st.IsDir() {
		more := st.Mode() & (fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky)
		if more != 0 && os.Chmod(p, mode|more) == nil {
			return nil // a Mac refuses, for a group that is not the user's
		}
	}
	return os.Chmod(p, mode)
}

func (b *BasicFS) SyncFile(name string) error { return b.sync(name, syncFile) }

func (b *BasicFS) WriteError(name string) error { return b.sync(name, writeError) }

// sync opens a file or a directory for how, which asks the system about it.
func (b *BasicFS) sync(name string, how func(*os.File) error) error {
	p, err := b.resolve(name)
	if err != nil {
		return err
	}
	flags := os.O_RDONLY | noFollow | nonBlock
	if name == "." {
		flags = os.O_RDONLY // the root may be a link (Lstat)
	}
	f, err := os.OpenFile(p, flags, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	return canSync(how(f))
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
	return canSync(d.Sync())
}

// canSync forgets the error of a filesystem that has no such operation: a
// read-only image, or one that cannot sync its directories. There is nothing
// more to ask of it.
func canSync(err error) error {
	if unsupported(err) {
		return nil
	}
	return err
}

func (b *BasicFS) SyncAll() error {
	d, err := os.Open(b.root)
	if err != nil {
		return err
	}
	defer d.Close()
	return syncAll(d)
}
