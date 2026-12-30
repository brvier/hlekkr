package fsys

import "golang.org/x/sys/unix"

// spaceUnit is what st counts the space in: its fragments, which are its
// blocks where it does not say.
func spaceUnit(st *unix.Statfs_t) int64 {
	if st.Frsize > 0 {
		return int64(st.Frsize)
	}
	return int64(st.Bsize)
}
