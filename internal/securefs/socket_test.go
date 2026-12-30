//go:build linux

package securefs

import (
	"net"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// TestPrivateSocket: a socket is closed to others from the moment it has a
// name, even with an umask that hides nothing. In a directory they can list,
// a chmod afterwards would leave them the time to connect.
func TestPrivateSocket(t *testing.T) {
	defer syscall.Umask(syscall.Umask(0))
	socket := filepath.Join(t.TempDir(), "s")
	lc := net.ListenConfig{Control: PrivateSocket}
	ln, err := lc.Listen(t.Context(), "unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if st, err := os.Lstat(socket); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("socket created with mode %v (%v), want 0600", st.Mode(), err)
	}
}
