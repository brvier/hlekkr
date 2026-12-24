// Package fsys abstracts the filesystem a synced folder lives on, so that the
// engine runs unchanged against the real disk (BasicFS) and against the
// simulator's in-memory filesystem (MemFS) with crash injection.
//
// Names are slash-separated paths relative to the folder root; "." is the
// root itself.
package fsys

import (
	"errors"
	"io"
	"io/fs"
	"path"
	"strings"
	"time"
)

// File is an open file.
type File interface {
	io.Reader
	io.ReaderAt
	io.Writer
	io.WriterAt
	io.Closer
	Sync() error
	Truncate(size int64) error
	Stat() (fs.FileInfo, error)
}

// FS is the set of filesystem operations the engine uses.
type FS interface {
	Lstat(name string) (fs.FileInfo, error)
	// ReadDir returns the entries of a directory sorted by name, as Lstat
	// would describe them. On a Mac, whose disks take the two Unicode forms
	// of an accented name for the same one, names are given composed (NFC).
	ReadDir(name string) ([]fs.FileInfo, error)
	Open(name string) (File, error)
	OpenFile(name string, flag int, perm fs.FileMode) (File, error)
	Mkdir(name string, perm fs.FileMode) error
	MkdirAll(name string, perm fs.FileMode) error
	// Remove deletes a file, a symlink or an empty directory.
	Remove(name string) error
	// RemoveAll deletes a tree. The engine only uses it inside the reserved
	// directory (trash expiry, stale temporary files).
	RemoveAll(name string) error
	Rename(oldname, newname string) error
	Symlink(target, name string) error
	Readlink(name string) (string, error)
	Chtimes(name string, mtime time.Time) error
	Chmod(name string, mode fs.FileMode) error
	// SyncDir makes directory entry changes (create, rename) durable.
	SyncDir(name string) error
	// Root describes the filesystem location, for messages.
	Root() string
}

// ChangeTime returns when the file that fi describes last changed in any
// way, content, name or attributes (the change time of its inode), in
// nanoseconds, or 0 when the filesystem does not tell. No program can set
// it, unlike the modification time: a file put in place of another of the
// same size and the same date still differs by it.
func ChangeTime(fi fs.FileInfo) int64 {
	if c, ok := fi.(interface{ ChangeTime() int64 }); ok {
		return c.ChangeTime()
	}
	return sysChangeTime(fi.Sys())
}

// ErrInvalidName is returned for names that escape the root or are not
// clean relative paths.
var ErrInvalidName = errors.New("invalid file name")

// ValidName reports whether name is a clean, relative, slash-separated path
// that stays inside the root.
func ValidName(name string) bool {
	if name == "." {
		return true
	}
	if name == "" || strings.HasPrefix(name, "/") || strings.Contains(name, "\x00") || strings.Contains(name, "\\") {
		return false
	}
	if path.Clean(name) != name {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if part == ".." || part == "." || part == "" {
			return false
		}
	}
	return true
}

// IsNotExist reports whether err means the file does not exist.
func IsNotExist(err error) bool { return errors.Is(err, fs.ErrNotExist) }

// IsExist reports whether err means the file already exists.
func IsExist(err error) bool { return errors.Is(err, fs.ErrExist) }
