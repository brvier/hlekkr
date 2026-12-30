//go:build darwin || (linux && !android)

package fsys

import "syscall"

func sysDevice(sys any) uint64 {
	if st, ok := sys.(*syscall.Stat_t); ok {
		return uint64(st.Dev)
	}
	return 0
}
