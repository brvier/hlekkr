//go:build aix || darwin || dragonfly || freebsd || linux || netbsd || openbsd || solaris

package securefs

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

// ChmodNoFollow changes mode on name below root without following a final
// symlink. The directory descriptor, rather than its path, selects the
// directory. Older kernels may not implement fchmodat2; there the path is
// checked immediately before and after the fallback chmod by the caller.
func ChmodNoFollow(root *os.Root, name string, mode os.FileMode) error {
	d, err := root.Open(".")
	if err != nil {
		return err
	}
	defer d.Close()
	before, err := root.Lstat(name)
	if err != nil {
		return err
	}
	if before.Mode()&os.ModeSymlink != 0 {
		return errors.New("securefs: refusing to chmod a symlink")
	}
	err = unix.Fchmodat(int(d.Fd()), name, uint32(mode.Perm()), unix.AT_SYMLINK_NOFOLLOW)
	if err == nil || (!errors.Is(err, unix.EOPNOTSUPP) && !errors.Is(err, unix.ENOSYS) && !errors.Is(err, unix.EINVAL)) {
		return err
	}
	// Linux before fchmodat2 and a few other systems do not support the
	// flag. Never follow a link in that case; retain the old behavior only
	// for a verified non-symlink, with the caller's identity recheck.
	st, lerr := root.Lstat(name)
	if lerr != nil {
		return lerr
	}
	if st.Mode()&os.ModeSymlink != 0 {
		return err
	}
	return os.Chmod(filepath.Join(root.Name(), name), mode)
}

// PrivateSocket makes a Unix socket private before it has a name (for
// net.ListenConfig.Control): bound with the mode of its descriptor, it is
// never open to others, whatever the umask. Systems other than Linux ignore
// that mode; there the socket stays open to them until ChmodNoFollow.
func PrivateSocket(_, _ string, c syscall.RawConn) error {
	return c.Control(func(fd uintptr) { unix.Fchmod(int(fd), 0o600) })
}
