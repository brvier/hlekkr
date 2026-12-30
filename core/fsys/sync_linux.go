//go:build linux && !android

package fsys

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sync"

	"golang.org/x/sys/unix"
)

func syncFile(f *os.File) error { return f.Sync() }

// writeError waits for what is being written of f, and returns the error that
// a sync would return. Unlike a sync, it asks nothing of the disk, which
// would otherwise empty its own memory for each file.
func writeError(f *os.File) error {
	if err := unix.SyncFileRange(int(f.Fd()), 0, 0, unix.SYNC_FILE_RANGE_WAIT_BEFORE); err != nil {
		return &fs.PathError{Op: "sync", Path: f.Name(), Err: err}
	}
	return nil
}

// syncAll syncs the filesystem that holds d, if it is one that is known to
// do so: others, FUSE first, answer that it is done and do nothing.
func syncAll(d *os.File) error {
	var st unix.Statfs_t
	if err := unix.Fstatfs(int(d.Fd()), &st); err != nil {
		return err
	}
	switch uint32(st.Type) {
	case unix.EXT4_SUPER_MAGIC, // ext2 and ext3 too
		unix.BTRFS_SUPER_MAGIC, unix.XFS_SUPER_MAGIC, unix.F2FS_SUPER_MAGIC, unix.BCACHEFS_SUPER_MAGIC,
		unix.EXFAT_SUPER_MAGIC, unix.MSDOS_SUPER_MAGIC, unix.TMPFS_MAGIC:
	default:
		return errors.ErrUnsupported
	}
	if !syncfsTells() {
		return errors.ErrUnsupported
	}
	if err := unix.Syncfs(int(d.Fd())); err != nil {
		return os.NewSyscallError("syncfs", err)
	}
	// FAT and ext2 leave what they wrote in the disk's own memory.
	return d.Sync()
}

// syncfsTells reports whether syncfs says that a disk refused a write: it
// has since Linux 5.8.
var syncfsTells = sync.OnceValue(func() bool {
	var u unix.Utsname
	var major, minor int
	if unix.Uname(&u) != nil {
		return false
	}
	fmt.Sscanf(unix.ByteSliceToString(u.Release[:]), "%d.%d", &major, &minor)
	return major > 5 || major == 5 && minor >= 8
})
