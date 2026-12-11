//go:build linux && !android

package fsys

import "syscall"

func sysChangeTime(sys any) int64 {
	if st, ok := sys.(*syscall.Stat_t); ok {
		return st.Ctim.Nano()
	}
	return 0
}
