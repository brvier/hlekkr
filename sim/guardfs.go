package sim

import (
	"fmt"
	"io/fs"
	"os"
	"strings"
	"time"

	"hlekkr/core/brand"
	"hlekkr/core/fsys"
)

// GuardFS stands right above the disk of a device and records every operation
// of the engine that could destroy user data outside the reserved directory:
// the engine may only move such data to the trash.
type GuardFS struct {
	fsys.FS
	// touched is told of a name where something is about to change. It says
	// why nothing may, "" if it may.
	touched    func(name string) string
	violations []string
}

// trash is where the engine puts what it takes out of the folder.
const trash = brand.ReservedDir + "/trash/"

// reserved reports whether a name is in the reserved directory, in capitals
// too: the engine asks for one so, to learn whether the disk folds case.
func reserved(name string) bool {
	return strings.HasPrefix(strings.ToLower(name)+"/", brand.ReservedDir+"/")
}

func (g *GuardFS) violate(format string, args ...any) {
	g.violations = append(g.violations, fmt.Sprintf(format, args...))
}

// Violations returns the recorded violations.
func (g *GuardFS) Violations() []string { return g.violations }

// touch checks an operation that changes what is at these names.
func (g *GuardFS) touch(op string, names ...string) {
	for _, name := range names {
		if why := g.touched(name); why != "" {
			g.violate("%s of %s: %s", op, name, why)
		}
	}
}

func (g *GuardFS) OpenFile(name string, flag int, perm fs.FileMode) (fsys.File, error) {
	if !reserved(name) && flag&(os.O_WRONLY|os.O_RDWR|os.O_TRUNC|os.O_CREATE) != 0 {
		g.violate("write-open of user file %s", name)
	}
	return g.FS.OpenFile(name, flag, perm)
}

func (g *GuardFS) Mkdir(name string, perm fs.FileMode) error {
	g.touch("mkdir", name)
	return g.FS.Mkdir(name, perm)
}

func (g *GuardFS) MkdirAll(name string, perm fs.FileMode) error {
	if _, err := g.FS.Lstat(name); fsys.IsNotExist(err) {
		g.touch("mkdir", name)
	}
	return g.FS.MkdirAll(name, perm)
}

func (g *GuardFS) Remove(name string) error {
	g.touch("remove", name)
	if !reserved(name) {
		if st, err := g.FS.Lstat(name); err == nil && !st.IsDir() {
			g.violate("remove of user file %s", name)
		}
	}
	return g.FS.Remove(name)
}

func (g *GuardFS) Rmdir(name string) error {
	g.touch("rmdir", name)
	return g.FS.Rmdir(name)
}

func (g *GuardFS) RemoveAll(name string) error {
	if !reserved(name) {
		g.violate("removeall of %s", name)
	}
	return g.FS.RemoveAll(name)
}

func (g *GuardFS) Rename(oldname, newname string) error {
	g.touch("rename", oldname, newname)
	if !reserved(newname) {
		if st, err := g.FS.Lstat(newname); err == nil && !st.IsDir() {
			g.violate("rename %s over existing user file %s", oldname, newname)
		}
	}
	return g.FS.Rename(oldname, newname)
}

func (g *GuardFS) RenameNoReplace(oldname, newname string) error {
	g.touch("rename", oldname, newname)
	return g.FS.RenameNoReplace(oldname, newname)
}

func (g *GuardFS) Exchange(a, b string) error {
	g.touch("exchange", a, b)
	return g.FS.Exchange(a, b)
}

func (g *GuardFS) Symlink(target, name string) error {
	g.touch("symlink", name)
	return g.FS.Symlink(target, name)
}

func (g *GuardFS) Chtimes(name string, mtime time.Time) error {
	g.touch("chtimes", name)
	return g.FS.Chtimes(name, mtime)
}

func (g *GuardFS) Chmod(name string, mode fs.FileMode) error {
	g.touch("chmod", name)
	return g.FS.Chmod(name, mode)
}
