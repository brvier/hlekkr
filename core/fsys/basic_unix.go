//go:build unix

package fsys

import (
	"time"

	"golang.org/x/sys/unix"
)

const noFollow = unix.O_NOFOLLOW

func lchtimes(p string, mtime time.Time) error {
	ts := unix.NsecToTimespec(mtime.UnixNano())
	return unix.UtimesNanoAt(unix.AT_FDCWD, p, []unix.Timespec{ts, ts}, unix.AT_SYMLINK_NOFOLLOW)
}
