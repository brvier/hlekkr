//go:build !aix && !darwin && !dragonfly && !freebsd && !linux && !netbsd && !openbsd && !solaris

package securefs

import (
	"os"
	"path/filepath"
	"syscall"
)

func ChmodNoFollow(root *os.Root, name string, mode os.FileMode) error {
	return os.Chmod(filepath.Join(root.Name(), name), mode)
}

func PrivateSocket(string, string, syscall.RawConn) error { return nil }
