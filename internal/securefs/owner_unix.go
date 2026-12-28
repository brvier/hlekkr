//go:build aix || darwin || dragonfly || freebsd || linux || netbsd || openbsd || solaris

package securefs

import (
	"fmt"
	"os"
	"syscall"
)

func checkOwner(info os.FileInfo) error {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("ownership information is unavailable")
	}
	if int(st.Uid) != os.Geteuid() {
		return fmt.Errorf("file is owned by another user")
	}
	return nil
}
