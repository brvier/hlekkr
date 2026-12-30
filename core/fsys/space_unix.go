//go:build linux || darwin

package fsys

import (
	"errors"
	"io/fs"

	"golang.org/x/sys/unix"
)

func (b *BasicFS) Space() (free, total int64, err error) {
	var st unix.Statfs_t
	if err := unix.Statfs(b.root, &st); err != nil {
		return 0, 0, &fs.PathError{Op: "statfs", Path: b.root, Err: err}
	}
	free, total = int64(st.Bavail)*spaceUnit(&st), int64(st.Blocks)*spaceUnit(&st)
	if total <= 0 || free < 0 {
		return 0, 0, errors.ErrUnsupported // some network disks count nothing
	}
	return free, total, nil
}
