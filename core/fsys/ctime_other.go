//go:build !darwin && (!linux || android)

package fsys

// sysChangeTime tells nothing here. On Android, the shared storage is served
// by the system through FUSE: what its change times follow has not been
// measured on a phone, and a change time that moves on its own costs a
// reading of the file at each scan (docs/DECISIONS.md D63).
func sysChangeTime(any) int64 { return 0 }
