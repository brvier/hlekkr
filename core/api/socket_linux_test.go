package api

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// TestSocketIsBornPrivate: before any chmod, and with an umask that hides
// nothing.
func TestSocketIsBornPrivate(t *testing.T) {
	defer syscall.Umask(syscall.Umask(0))
	socket := filepath.Join(shortDir(t), "s")
	ln, err := listen(t.Context(), socket)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	st, err := os.Lstat(socket)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Errorf("created with mode %v, want 0600", st.Mode())
	}
}
