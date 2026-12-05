package node

import (
	"syscall"

	"golang.org/x/sys/unix"
)

// reusePortSupported: a connection can be dialed from the listening port
// (simultaneous open, docs/PROTOCOL.md).
const reusePortSupported = true

// reusePort lets the listener and the connections dialed from its port
// share it (SO_REUSEPORT on all of them, same user: docs/DECISIONS.md D37).
func reusePort(_, _ string, c syscall.RawConn) error {
	var serr error
	err := c.Control(func(fd uintptr) {
		if serr = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_REUSEADDR, 1); serr == nil {
			serr = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_REUSEPORT, 1)
		}
	})
	if err != nil {
		return err
	}
	return serr
}
