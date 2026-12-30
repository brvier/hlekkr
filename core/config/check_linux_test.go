package config

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
)

// TestDirectoryWithTwoNames: a disk that ignores case, or mounted at two
// places, gives a directory two names that no link relates. A mount at a
// second place stands for both; it takes a mount namespace of its own.
func TestDirectoryWithTwoNames(t *testing.T) {
	const inside = "TEST_IN_MOUNT_NAMESPACE"
	if os.Getenv(inside) == "" {
		if out, err := exec.Command("unshare", "-rm", "true").CombinedOutput(); err != nil {
			t.Skipf("no mount namespace: %v %s", err, out)
		}
		cmd := exec.Command("unshare", "-rm", os.Args[0], "-test.run=^"+t.Name()+"$", "-test.count=1")
		cmd.Env = append(os.Environ(), inside+"=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		return
	}
	dir, own := home(t)
	again := filepath.Join(dir, "again")
	if err := os.Mkdir(again, 0o700); err != nil {
		t.Fatal(err)
	}
	mount := func(what string) {
		t.Helper()
		if err := syscall.Mount(filepath.Join(dir, what), again, "", syscall.MS_BIND, ""); err != nil {
			t.Fatal(err)
		}
	}
	unmount := func() { syscall.Unmount(again, syscall.MNT_DETACH) }
	t.Cleanup(unmount)

	mount("data")
	for _, paths := range [][2]string{{"data", "again"}, {"data", "again/docs"}, {"again/docs", "data"}, {"data", "again/new"}} {
		if !overlap(t, own, dir, paths[0], paths[1]) {
			t.Errorf("%v: accepted", paths)
		}
	}
	unmount()
	mount(".local")
	for _, path := range []string{"again", "again/state/app", "again/state/app/index"} {
		if err := checkPath(own, filepath.Join(dir, path)); err == nil {
			t.Errorf("%s: accepted, although it leads to the state", path)
		}
	}
}
