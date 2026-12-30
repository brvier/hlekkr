package fsys

import (
	"errors"
	"io/fs"
	"os"

	"golang.org/x/sys/unix"
)

// syncFile gives the file to the disk, which may keep it in its own memory:
// emptying that (F_FULLFSYNC, what File.Sync does here) costs as much for
// one file as for a thousand, and is left to SyncDir.
func syncFile(f *os.File) error {
	for {
		switch err := unix.Fsync(int(f.Fd())); err {
		case nil:
			return nil
		case unix.EINTR:
		default:
			return &fs.PathError{Op: "sync", Path: f.Name(), Err: err}
		}
	}
}

func syncAll(*os.File) error { return errors.ErrUnsupported }

func writeError(*os.File) error { return nil } // it completes syncAll
