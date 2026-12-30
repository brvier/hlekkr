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

// FS is the set of filesystem operations the engine uses. Nothing exists below
// a file, nor below a symlink, which is never followed: the error is
// fs.ErrNotExist.
type FS interface {
	Lstat(name string) (fs.FileInfo, error)
	// ReadDir returns the entries of a directory sorted by name, as Lstat
	// would describe them. On a Mac, whose disks take the two Unicode forms
	// of an accented name for the same one, names are given composed (NFC).
	// An entry the system lists but cannot describe (a damaged disk) does
	// not hide the others: they are returned with an *EntryError.
	ReadDir(name string) ([]fs.FileInfo, error)
	// Open opens a regular file for reading and refuses anything else: a
	// named pipe has nothing to give and would block its reader.
	Open(name string) (File, error)
	OpenFile(name string, flag int, perm fs.FileMode) (File, error)
	Mkdir(name string, perm fs.FileMode) error
	MkdirAll(name string, perm fs.FileMode) error
	// Remove deletes a file, a symlink or an empty directory.
	Remove(name string) error
	// Rmdir removes an empty directory, and nothing else: a file that has
	// taken its place meanwhile stays.
	Rmdir(name string) error
	// RemoveAll deletes a tree. The engine only uses it inside the reserved
	// directory (trash expiry, stale temporary files).
	RemoveAll(name string) error
	Rename(oldname, newname string) error
	// RenameNoReplace renames oldname to newname unless newname exists: the
	// error is then fs.ErrExist and nothing has moved. It is how a name the
	// user may be taking at this very moment is given to a file.
	RenameNoReplace(oldname, newname string) error
	// Exchange swaps two existing entries, whatever their types, in one
	// step: neither name is ever missing, even after a power cut. Where the
	// filesystem cannot (Android's shared storage, FAT, network disks), the
	// error is errors.ErrUnsupported and nothing has moved.
	Exchange(a, b string) error
	Symlink(target, name string) error
	Readlink(name string) (string, error)
	Chtimes(name string, mtime time.Time) error
	Chmod(name string, mode fs.FileMode) error
	// SyncFile makes durable the content and the attributes of a regular
	// file, or the attributes of a directory and the names it holds. On a
	// Mac they may still wait in the disk's own memory: a SyncDir that
	// follows, of any directory, ends the work for all of them.
	SyncFile(name string) error
	// SyncDir makes directory entry changes (create, rename) durable.
	SyncDir(name string) error
	// SyncAll makes durable whatever changed on the filesystem of the root,
	// which costs about as much as a few files. Where the system does not
	// promise it (Android's shared storage, network disks, macOS), the error
	// is errors.ErrUnsupported and nothing is known. That the disk refused a
	// write is told once, to the first who asks, and not which file it was
	// for: after a SyncAll that went well, ask WriteError of each file.
	SyncAll() error
	// WriteError returns the error met by the system while it wrote the
	// content of a regular file, if nobody has been told of it. It syncs
	// nothing and costs little.
	WriteError(name string) error
	// Space returns how many bytes can still be written on the filesystem of
	// the root, and its size. The error is errors.ErrUnsupported where the
	// system does not tell.
	Space() (free, total int64, err error)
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

// EntryError says which entries of a directory could not be described by
// ReadDir, which returns the others with it.
type EntryError struct {
	Names []string
	Err   error // the first of the errors
}

func (e *EntryError) Error() string { return e.Err.Error() }
func (e *EntryError) Unwrap() error { return e.Err }

// ErrNotRegular is returned by Open for what is not a regular file.
var ErrNotRegular = errors.New("not a regular file")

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
