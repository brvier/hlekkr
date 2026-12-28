//go:build !aix && !darwin && !dragonfly && !freebsd && !linux && !netbsd && !openbsd && !solaris

package securefs

import (
	"os"
	"path/filepath"
)

func ChmodNoFollow(root *os.Root, name string, mode os.FileMode) error {
	return os.Chmod(filepath.Join(root.Name(), name), mode)
}
