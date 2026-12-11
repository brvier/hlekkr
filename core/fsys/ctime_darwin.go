//go:build darwin

package fsys

import "syscall"

func sysChangeTime(sys any) int64 {
	if st, ok := sys.(*syscall.Stat_t); ok {
		return st.Ctimespec.Nano()
	}
	return 0
}
