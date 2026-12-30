package securefs

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestOpenDirRejectsSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation may require additional privileges")
	}
	parent := t.TempDir()
	real := filepath.Join(parent, "real")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(parent, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if root, err := OpenDir(link, false); err == nil {
		root.Close()
		t.Fatal("symlink directory accepted")
	}
}

func TestOpenRegularRejectsSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation may require additional privileges")
	}
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	root, err := OpenDir(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := os.WriteFile(filepath.Join(dir, "target"), []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir, "target"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("target", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if f, err := OpenRegular(root, "link", true); err == nil {
		f.Close()
		t.Fatal("symlink secret accepted")
	}
}

func TestChmodNoFollowDoesNotChangeSymlinkTarget(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix chmod test")
	}
	parent := t.TempDir()
	dir := filepath.Join(parent, "state")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(parent, "outside")
	if err := os.WriteFile(outside, []byte("outside"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(outside, 0o644); err != nil {
		t.Fatal(err)
	}
	root, err := OpenDir(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := os.WriteFile(filepath.Join(dir, "regular"), []byte("regular"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ChmodNoFollow(root, "regular", 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(filepath.Join(dir, "regular"))
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("regular mode = %v", st.Mode())
	}
	if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	_ = ChmodNoFollow(root, "link", 0o600) // an error is required on kernels without fchmodat2
	st, err = os.Stat(outside)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o644 {
		t.Fatalf("symlink target mode = %v", st.Mode())
	}
}

func TestWriteFileAtomicReplacesSymlinkWithoutFollowingIt(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation may require additional privileges")
	}
	parent := t.TempDir()
	dir := filepath.Join(parent, "state")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(parent, "outside")
	if err := os.WriteFile(outside, []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := OpenDir(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := os.Symlink(outside, filepath.Join(dir, "secret")); err != nil {
		t.Fatal(err)
	}
	if err := WriteFileAtomic(root, "secret", []byte("new secret")); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(outside)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "outside" {
		t.Fatalf("symlink target was overwritten: %q", got)
	}
	got, err = os.ReadFile(filepath.Join(dir, "secret"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "new secret" {
		t.Fatalf("secret = %q", got)
	}
}

// TestOpenListedDir: others may see what the directory holds, not change it.
// The strict rule stays the one of the directories that hold secrets.
func TestOpenListedDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permissions")
	}
	dir := filepath.Join(t.TempDir(), "run")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		mode           os.FileMode
		listed, strict bool
	}{{0o700, true, true}, {0o755, true, false}, {0o711, true, false}, {0o775, false, false}, {0o702, false, false}} {
		if err := os.Chmod(dir, tc.mode); err != nil {
			t.Fatal(err)
		}
		for _, open := range []struct {
			name string
			do   func(string, bool) (*os.Root, error)
			want bool
		}{{"OpenListedDir", OpenListedDir, tc.listed}, {"OpenDir", OpenDir, tc.strict}} {
			root, err := open.do(dir, false)
			if err == nil {
				root.Close()
			}
			if (err == nil) != open.want {
				t.Errorf("%s, mode %04o: %v, want accepted: %v", open.name, tc.mode, err, open.want)
			}
		}
	}
	link := filepath.Join(filepath.Dir(dir), "link")
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	if root, err := OpenListedDir(link, false); err == nil {
		root.Close()
		t.Error("symlink directory accepted")
	}
}
