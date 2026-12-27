package api

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestPrepareSocketDir(t *testing.T) {
	root := t.TempDir()
	socket := filepath.Join(root, "private", "hlekkr.sock")
	if err := prepareSocketDir(socket); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(filepath.Dir(socket))
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && st.Mode().Perm()&0o077 != 0 {
		t.Fatalf("new socket directory is accessible: %o", st.Mode().Perm())
	}

	if runtime.GOOS == "windows" {
		return
	}
	public := filepath.Join(root, "public")
	if err := os.Mkdir(public, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(public, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := prepareSocketDir(filepath.Join(public, "hlekkr.sock")); err == nil {
		t.Fatal("permissive socket directory accepted")
	}
}
