//go:build !aix && !darwin && !dragonfly && !freebsd && !linux && !netbsd && !openbsd && !solaris

package securefs

import "os"

func checkOwner(os.FileInfo) error { return nil }
