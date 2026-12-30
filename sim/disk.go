package sim

import (
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"syscall"
	"time"

	"hlekkr/core/brand"
	"hlekkr/core/engine"
	"hlekkr/core/fsys"
)

// diskFS stands between the engine of a device and its disk: operations fail
// there (Faults), things happen meanwhile (MidScan, MidPull), and permissions
// are lost (NoPermissions).
type diskFS struct {
	fsys.FS
	n *Node
	// off is set once the machine is down: its process does nothing more.
	off bool
}

// Permissions of everything on a storage that keeps none.
const (
	plainFile = 0o660
	plainDir  = 0o770
)

// trial is the file with which the engine learns what the disk keeps.
const trial = brand.ReservedDir + "/trial"

// maxName is how long a name may be on the usual disks, in bytes.
const maxName = 255

// faults are the errors of a disk that fails, or is full.
var faults = []error{syscall.EIO, syscall.ENOSPC, syscall.EACCES}

// changing are the operations that change what is at a name.
var changing = []string{"mkdir", "remove", "rmdir", "rename", "exchange", "symlink", "chtimes", "chmod"}

// before is called before each operation on name.
func (d *diskFS) before(op, name string) error {
	if d.off {
		panic(fsys.ErrCrash)
	}
	c, t := d.n.c, d.n.c.running
	// The untrusted node holds a lock at each operation, which others wait
	// for: it only gives way while it waits for a block (awaitBlock).
	if t != nil && !reserved(name) && !d.n.untrusted {
		switch {
		case t.what == "scan" && c.traits.Has(MidScan):
			d.n.meanwhile(name, duringScan)
		case t.what == "pull" && c.traits.Has(MidPull) && slices.Contains(changing, op):
			d.n.meanwhile(name, duringChange)
		case t.what == "pull" && c.traits.Has(MidPull):
			d.n.meanwhile(name, duringPull)
		}
	}
	if len(path.Base(name)) > maxName {
		return &fs.PathError{Op: op, Path: name, Err: syscall.ENAMETOOLONG}
	}
	if c.traits.Has(Faults) && !c.calm && c.rng.IntN(1000) < 15 {
		err := &fs.PathError{Op: op, Path: name, Err: faults[c.rng.IntN(len(faults))]}
		if op == "chmod" && name == trial {
			err.Err = syscall.EIO // denied twice, it would keep no permissions
		}
		c.logf("%s: DISK %v", d.n.name, err)
		return err
	}
	return nil
}

func (d *diskFS) Lstat(name string) (fs.FileInfo, error) {
	if err := d.before("lstat", name); err != nil {
		return nil, err
	}
	return d.FS.Lstat(name)
}

// ReadDir may fail for one entry only, as on a damaged disk.
func (d *diskFS) ReadDir(name string) ([]fs.FileInfo, error) {
	failure := d.before("readdir", name)
	entries, err := d.FS.ReadDir(name)
	if failure == nil || err != nil {
		return entries, err
	}
	if len(entries) == 0 || d.n.c.rng.IntN(2) == 0 {
		return nil, failure
	}
	i := d.n.c.rng.IntN(len(entries))
	hidden := entries[i].Name()
	return append(entries[:i:i], entries[i+1:]...), &fsys.EntryError{Names: []string{hidden}, Err: failure}
}

func (d *diskFS) Open(name string) (fsys.File, error) {
	if err := d.before("open", name); err != nil {
		return nil, err
	}
	f, err := d.FS.Open(name)
	return d.file(f, name, err)
}

func (d *diskFS) OpenFile(name string, flag int, perm fs.FileMode) (fsys.File, error) {
	if err := d.before("open", name); err != nil {
		return nil, err
	}
	if d.n.plain && flag&os.O_CREATE != 0 {
		perm = plainFile
	}
	f, err := d.FS.OpenFile(name, flag, perm)
	return d.file(f, name, err)
}

func (d *diskFS) Mkdir(name string, perm fs.FileMode) error {
	if err := d.before("mkdir", name); err != nil {
		return err
	}
	if d.n.plain {
		perm = plainDir
	}
	return d.FS.Mkdir(name, perm)
}

func (d *diskFS) MkdirAll(name string, perm fs.FileMode) error {
	if err := d.before("mkdir", name); err != nil {
		return err
	}
	if d.n.plain {
		perm = plainDir
	}
	return d.FS.MkdirAll(name, perm)
}

func (d *diskFS) Remove(name string) error {
	if err := d.before("remove", name); err != nil {
		return err
	}
	return d.FS.Remove(name)
}

func (d *diskFS) Rmdir(name string) error {
	if err := d.before("rmdir", name); err != nil {
		return err
	}
	return d.FS.Rmdir(name)
}

func (d *diskFS) RemoveAll(name string) error {
	if err := d.before("removeall", name); err != nil {
		return err
	}
	return d.FS.RemoveAll(name)
}

func (d *diskFS) Rename(oldname, newname string) error {
	if err := d.before("rename", userName(oldname, newname)); err != nil {
		return err
	}
	return d.FS.Rename(oldname, newname)
}

func (d *diskFS) RenameNoReplace(oldname, newname string) error {
	if err := d.before("rename", userName(oldname, newname)); err != nil {
		return err
	}
	return d.FS.RenameNoReplace(oldname, newname)
}

func (d *diskFS) Exchange(a, b string) error {
	if err := d.before("exchange", userName(a, b)); err != nil {
		return err
	}
	return d.FS.Exchange(a, b)
}

func (d *diskFS) Symlink(target, name string) error {
	if err := d.before("symlink", name); err != nil {
		return err
	}
	return d.FS.Symlink(target, name)
}

func (d *diskFS) Readlink(name string) (string, error) {
	if err := d.before("readlink", name); err != nil {
		return "", err
	}
	return d.FS.Readlink(name)
}

func (d *diskFS) Chtimes(name string, mtime time.Time) error {
	if err := d.before("chtimes", name); err != nil {
		return err
	}
	return d.FS.Chtimes(name, mtime)
}

func (d *diskFS) Chmod(name string, mode fs.FileMode) error {
	if err := d.before("chmod", name); err != nil {
		return err
	}
	if d.n.plain {
		return nil // accepted, and without effect
	}
	return d.FS.Chmod(name, mode)
}

// SyncFile may fail, for a reason the system gives once only: the engine
// then shows an error until the user saves the file again (saveAgain).
func (d *diskFS) SyncFile(name string) error {
	if err := d.before("sync", name); err != nil {
		d.n.refused[name] = true
		return err
	}
	return d.FS.SyncFile(name)
}

func (d *diskFS) SyncAll() error {
	if err := d.before("syncfs", "."); err != nil {
		return err
	}
	return d.FS.SyncAll()
}

func (d *diskFS) SyncDir(name string) error {
	if err := d.before("syncdir", name); err != nil {
		return err
	}
	return d.FS.SyncDir(name)
}

// userName is the one of two names that the user may be working on, "" if
// there is none: a conflict copy is new to him while the engine makes it.
func userName(a, b string) string {
	made := func(name, from string) bool {
		return engine.IsConflictName(name) && !strings.HasPrefix(from, trash)
	}
	switch {
	case !reserved(a) && !made(a, b):
		return a
	case !reserved(b) && !made(b, a):
		return b
	}
	return ""
}

func (d *diskFS) file(f fsys.File, name string, err error) (fsys.File, error) {
	if err != nil {
		return nil, err
	}
	return &diskFile{File: f, d: d, name: name}, nil
}

type diskFile struct {
	fsys.File
	d    *diskFS
	name string
}

func (f *diskFile) Read(p []byte) (int, error) {
	if err := f.d.before("read", f.name); err != nil {
		return 0, err
	}
	return f.File.Read(p)
}

func (f *diskFile) ReadAt(p []byte, off int64) (int, error) {
	if err := f.d.before("read", f.name); err != nil {
		return 0, err
	}
	return f.File.ReadAt(p, off)
}

func (f *diskFile) Write(p []byte) (int, error) {
	if err := f.d.before("write", f.name); err != nil {
		return 0, err
	}
	return f.File.Write(p)
}

func (f *diskFile) WriteAt(p []byte, off int64) (int, error) {
	if err := f.d.before("write", f.name); err != nil {
		return 0, err
	}
	return f.File.WriteAt(p, off)
}

func (f *diskFile) Truncate(size int64) error {
	if err := f.d.before("truncate", f.name); err != nil {
		return err
	}
	return f.File.Truncate(size)
}

func (f *diskFile) Sync() error {
	if err := f.d.before("sync", f.name); err != nil {
		return err
	}
	return f.File.Sync()
}
