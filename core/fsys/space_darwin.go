package fsys

import "golang.org/x/sys/unix"

func spaceUnit(st *unix.Statfs_t) int64 { return int64(st.Bsize) }
