package fsys

import "io/fs"

// Device tells the filesystem that holds the entry fi describes from the
// others mounted now: two entries with different numbers are on different
// ones, a subvolume counting as one. The number of a filesystem changes from
// one mount to the next. 0: the system does not tell.
func Device(fi fs.FileInfo) uint64 {
	if d, ok := fi.(interface{ Device() uint64 }); ok {
		return d.Device()
	}
	return sysDevice(fi.Sys())
}
