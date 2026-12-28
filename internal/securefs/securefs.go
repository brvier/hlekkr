// Package securefs provides descriptor-based filesystem operations for files
// whose names are security-sensitive. In particular, it keeps the directory
// descriptor open while a file is inspected, so renaming the directory does
// not redirect subsequent operations to another directory.
package securefs

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
)

// ErrInsecurePermissions identifies a regular file whose mode does not meet
// the private-file policy. It is typed so a migration path can repair an
// owned legacy file without weakening the strict Load operation.
var ErrInsecurePermissions = errors.New("securefs: insecure permissions")

// OpenDir opens path as a private directory and verifies that the directory
// at path is the directory referenced by the returned descriptor. If create
// is true, missing directories are created with mode 0700.
func OpenDir(path string, create bool) (*os.Root, error) {
	return openDir(path, create, false)
}

// OpenDirRepair is OpenDir with a migration path for an existing directory
// owned by the current user but accessible by group or others. It removes
// those permission bits through an opened directory descriptor, verifies the
// directory identity again, and then applies OpenDir's strict checks.
func OpenDirRepair(path string, create bool) (*os.Root, error) {
	return openDir(path, create, true)
}

func openDir(path string, create, repair bool) (*os.Root, error) {
	if create {
		if err := os.MkdirAll(path, 0o700); err != nil {
			return nil, err
		}
	}
	before, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !before.IsDir() || before.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("securefs: %s is not a real directory", path)
	}
	original := before
	if repair && runtime.GOOS != "windows" && before.Mode().Perm()&0o077 != 0 {
		if err := CheckOwner(before); err != nil {
			return nil, fmt.Errorf("securefs: %s: %w", path, err)
		}
		// Open the directory before chmodding it. If the path was replaced,
		// SameFile fails and no other directory is chmodded.
		d, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		opened, err := d.Stat()
		if err != nil {
			d.Close()
			return nil, err
		}
		if !opened.IsDir() || !os.SameFile(before, opened) {
			d.Close()
			return nil, fmt.Errorf("securefs: %s changed during permission repair", path)
		}
		if err := CheckOwner(opened); err != nil {
			d.Close()
			return nil, fmt.Errorf("securefs: %s: %w", path, err)
		}
		err = d.Chmod(before.Mode().Perm() &^ 0o077)
		closeErr := d.Close()
		if err != nil {
			return nil, err
		}
		if closeErr != nil {
			return nil, closeErr
		}
		before, err = os.Lstat(path)
		if err != nil {
			return nil, err
		}
		if !before.IsDir() || before.Mode()&os.ModeSymlink != 0 || !os.SameFile(original, before) {
			return nil, fmt.Errorf("securefs: %s changed during permission repair", path)
		}
	}
	if err := CheckDir(before); err != nil {
		return nil, fmt.Errorf("securefs: %s: %w", path, err)
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			root.Close()
		}
	}()
	opened, err := root.Stat(".")
	if err != nil {
		return nil, err
	}
	if !opened.IsDir() || !os.SameFile(before, opened) {
		return nil, fmt.Errorf("securefs: %s changed while it was opened", path)
	}
	after, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !after.IsDir() || after.Mode()&os.ModeSymlink != 0 || !os.SameFile(opened, after) {
		return nil, fmt.Errorf("securefs: %s changed while it was opened", path)
	}
	if err := CheckDir(opened); err != nil {
		return nil, fmt.Errorf("securefs: %s: %w", path, err)
	}
	ok = true
	return root, nil
}

// CheckDir verifies the local ownership and permission policy for a private
// directory. Windows does not expose the Unix ownership/mode model used here.
func CheckDir(info os.FileInfo) error {
	if !info.IsDir() {
		return errors.New("not a directory")
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return errors.New("directory is accessible by group or other users")
	}
	return CheckOwner(info)
}

// CheckOwner verifies that info belongs to the current user on platforms
// with Unix ownership. It is intentionally a no-op on Windows.
func CheckOwner(info os.FileInfo) error {
	return checkOwner(info)
}

// OpenRegular opens name below root without following a final symlink. The
// opened descriptor is checked against the lstat result, closing the window
// in which the name could have been replaced between the two operations.
// When private is true, non-Windows files must have exactly mode 0600.
func OpenRegular(root *os.Root, name string, private bool) (*os.File, error) {
	if name == "" || filepath.Base(name) != name || name[0] == '.' {
		return nil, errors.New("securefs: invalid file name")
	}
	before, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if before.Mode()&os.ModeSymlink != 0 || !before.Mode().IsRegular() {
		return nil, fmt.Errorf("securefs: %s is not a regular file", name)
	}
	if private && runtime.GOOS != "windows" && before.Mode().Perm() != 0o600 {
		return nil, fmt.Errorf("%w: %s", ErrInsecurePermissions, name)
	}
	if err := CheckOwner(before); err != nil {
		return nil, fmt.Errorf("securefs: %s: %w", name, err)
	}
	f, err := root.OpenFile(name, os.O_RDONLY, 0)
	if err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			f.Close()
		}
	}()
	after, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if after.Mode()&os.ModeSymlink != 0 || !after.Mode().IsRegular() {
		return nil, fmt.Errorf("securefs: %s changed to a non-regular file", name)
	}
	if private && runtime.GOOS != "windows" && after.Mode().Perm() != 0o600 {
		return nil, fmt.Errorf("%w: %s changed while it was opened", ErrInsecurePermissions, name)
	}
	if err := CheckOwner(after); err != nil {
		return nil, fmt.Errorf("securefs: %s: %w", name, err)
	}
	if !os.SameFile(before, after) {
		return nil, fmt.Errorf("securefs: %s changed while it was opened", name)
	}
	// Check the directory entry once more as well as the descriptor. This
	// catches a symlink substituted for the original name even when its
	// target happens to be the same inode as the original file.
	current, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if current.Mode()&os.ModeSymlink != 0 || !current.Mode().IsRegular() ||
		!os.SameFile(before, current) || !os.SameFile(after, current) {
		return nil, fmt.Errorf("securefs: %s changed while it was opened", name)
	}
	ok = true
	return f, nil
}

// WriteFileAtomic writes data to name below root using an exclusive temporary
// file and a rename within the same directory descriptor.
func WriteFileAtomic(root *os.Root, name string, data []byte) error {
	if name == "" || filepath.Base(name) != name || name[0] == '.' {
		return errors.New("securefs: invalid file name")
	}
	var tmp string
	var f *os.File
	for range 10 {
		var random [12]byte
		if _, err := rand.Read(random[:]); err != nil {
			return err
		}
		tmp = ".tmp-" + name + "-" + hex.EncodeToString(random[:])
		var err error
		f, err = root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			break
		}
		if !errors.Is(err, fs.ErrExist) {
			return err
		}
	}
	if f == nil {
		return errors.New("securefs: could not allocate temporary file")
	}
	closed := false
	defer func() {
		if !closed {
			f.Close()
		}
		root.Remove(tmp)
	}()
	if err := f.Chmod(0o600); err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		closed = true
		return err
	}
	closed = true
	if err := root.Rename(tmp, name); err != nil {
		return err
	}
	// Syncing the directory makes the rename durable where the platform
	// supports it. As before, a directory sync error does not undo the write.
	if d, err := root.Open("."); err == nil {
		d.Sync()
		d.Close()
	}
	return nil
}
