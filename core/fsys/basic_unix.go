//go:build unix

package fsys

import (
	"errors"
	"time"

	"golang.org/x/sys/unix"
)

const (
	noFollow = unix.O_NOFOLLOW
	nonBlock = unix.O_NONBLOCK
)

// unsupported reports whether err is how a system or a filesystem says that
// it does not know an operation, as opposed to an operation that failed: a
// rename with a condition (renameat2, renamex_np) for an old kernel or a
// filesystem that has only the plain one (EINVAL, ENOTSUP), Android's shared
// storage; the sync of a directory, or of a read-only image.
func unsupported(err error) bool {
	return errors.Is(err, unix.EINVAL) || errors.Is(err, errors.ErrUnsupported)
}

func lchtimes(p string, mtime time.Time) error {
	ts := unix.NsecToTimespec(mtime.UnixNano())
	return unix.UtimesNanoAt(unix.AT_FDCWD, p, []unix.Timespec{ts, ts}, unix.AT_SYMLINK_NOFOLLOW)
}
