//go:build !darwin && (!linux || android)

package fsys

// sysDevice tells nothing here: on Android, disks are not mounted inside a
// folder.
func sysDevice(any) uint64 { return 0 }
