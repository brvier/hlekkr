package engine

import (
	"io/fs"
	"testing"
	"time"

	"hlekkr/core/fsys"
)

// trickyFS renames a file right after the directory listing that shows it,
// as the camera does with a photo it finishes, and fails to open some files.
type trickyFS struct {
	*fsys.MemFS
	renameFrom, renameTo string
	failOpen             map[string]error
}

func (t *trickyFS) ReadDir(name string) ([]fs.FileInfo, error) {
	list, err := t.MemFS.ReadDir(name)
	if err == nil && t.renameFrom != "" {
		if err := t.MemFS.Rename(t.renameFrom, t.renameTo); err != nil {
			return nil, err
		}
		t.renameFrom = ""
	}
	return list, err
}

func (t *trickyFS) Open(name string) (fsys.File, error) {
	if err := t.failOpen[name]; err != nil {
		return nil, &fs.PathError{Op: "open", Path: name, Err: err}
	}
	return t.MemFS.Open(name)
}

// useTricky puts n's folder on a trickyFS over its own files.
func (n *tnode) useTricky() *trickyFS {
	n.t.Helper()
	tf := &trickyFS{MemFS: n.fs, failOpen: map[string]error{}}
	cfg := n.cfg
	cfg.ID = "f"
	cfg.MaxBlockParallelism = 1
	n.f = New(cfg, tf, n.db, n.id, n.clock.now, func(e Event) { n.events = append(n.events, e) })
	if err := n.f.Init(); err != nil {
		n.t.Fatal(err)
	}
	return tf
}

func (n *tnode) fileErrors() []FileError {
	n.t.Helper()
	st, err := n.f.Status()
	if err != nil {
		n.t.Fatal(err)
	}
	return st.Errors
}

func newPhone(t *testing.T) *tnode {
	clock := &testClock{t: time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)}
	return newNode(t, "phone", clock, Config{Type: SendOnly})
}

// A photo the camera renames between the listing and the hashing is not an
// error: the next scan finds it under its final name.
func TestScanFileRenamedWhileScanning(t *testing.T) {
	n := newPhone(t)
	n.write("PXL_1.jpg.part", "photo")
	tf := n.useTricky()
	tf.renameFrom, tf.renameTo = "PXL_1.jpg.part", "PXL_1.jpg"

	st := n.scan()
	if errs := n.fileErrors(); len(errs) != 0 {
		t.Fatalf("vanished file reported as an error: %+v", errs)
	}
	if st.Busy != 1 || !n.f.RescanNeeded() {
		t.Fatalf("vanished file must ask for a new scan: %+v", st)
	}
	n.scan()
	if fi, _ := n.db.Local("PXL_1.jpg"); fi == nil || fi.Deleted {
		t.Fatal("renamed photo not indexed by the next scan")
	}
	if fi, _ := n.db.Local("PXL_1.jpg.part"); fi != nil {
		t.Fatalf("vanished name indexed: %+v", fi)
	}
}

// A file the scan could not read and that is gone since leaves no error behind.
func TestScanErrorForgottenOnceFileGone(t *testing.T) {
	n := newPhone(t)
	n.write("locked.txt", "x")
	tf := n.useTricky()
	tf.failOpen["locked.txt"] = fs.ErrPermission

	n.scan()
	if errs := n.fileErrors(); len(errs) != 1 || errs[0].Name != "locked.txt" {
		t.Fatalf("unreadable file not reported: %+v", errs)
	}
	n.scan()
	if errs := n.fileErrors(); len(errs) != 1 {
		t.Fatalf("error not kept while the file is still unreadable: %+v", errs)
	}
	if err := n.fs.Remove("locked.txt"); err != nil {
		t.Fatal(err)
	}
	n.scan()
	if errs := n.fileErrors(); len(errs) != 0 {
		t.Fatalf("error of a removed file kept: %+v", errs)
	}
}

// Android's media store hides photos being written and trashed ones behind
// ".pending-" and ".trashed-" names: they are not synchronized.
func TestScanIgnoresMediaStoreTemporaries(t *testing.T) {
	n := newPhone(t)
	n.write(".pending-1797198798-PXL_2.jpg", "half a photo")
	n.write(".trashed-1797198798-PXL_0.jpg", "deleted photo")
	n.write(".pending-notes.txt", "a user file")
	n.write("PXL_1.jpg", "photo")
	n.scan()
	for name, want := range map[string]bool{
		".pending-1797198798-PXL_2.jpg": false,
		".trashed-1797198798-PXL_0.jpg": false,
		".pending-notes.txt":            true,
		"PXL_1.jpg":                     true,
	} {
		fi, _ := n.db.Local(name)
		if (fi != nil) != want {
			t.Errorf("%s indexed = %v, want %v", name, fi != nil, want)
		}
	}
}
