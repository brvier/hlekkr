package engine

import (
	"errors"
	"fmt"
	"path"
	"strings"
	"syscall"

	"hlekkr/core/fsys"
)

// absences confirms what a scan has not met: the disk may have gone, or come
// back, while it was read, and a storage may not list all that it holds. Each
// name is looked for between two looks at the root, which take less time than
// a disk takes to go and to come back.
type absences struct {
	f *Folder
	listings
}

func (f *Folder) newAbsences() (*absences, error) {
	return &absences{f, newListings(f.fs)}, f.checkRoot()
}

// isAbsent reports whether err, of a look at a name, says that nothing has
// it: the name, or a directory above it, is not one any more.
func isAbsent(err error) bool {
	return fsys.IsNotExist(err) || errors.Is(err, syscall.ENOTDIR) || errors.Is(err, fsys.ErrInvalidName)
}

// confirm reports whether nothing is called name any more. If something is,
// the next scan, or an error the user sees, says what it is.
func (a *absences) confirm(name string) (bool, error) {
	_, err := a.f.fs.Lstat(name)
	if isAbsent(err) {
		return true, a.f.checkRoot()
	}
	there, at := true, name
	if err == nil {
		there, at, err = a.has(name)
	}
	switch {
	case err != nil:
		a.f.scanError(at, err)
	case !there:
		return true, nil
	default:
		a.f.requestRescan() // put back since its directory was read
	}
	return false, nil
}

// listings are the directories of a folder, each one read once.
type listings struct {
	fs    fsys.FS
	folds bool // it is known not to tell the cases apart
	dir   map[string]listing
}

// listing is what a directory holds: its names, and the same in lower case.
type listing struct{ names, lower map[string]bool }

func newListings(root fsys.FS) listings {
	folds, _ := foldsCase(root)
	return listings{root, folds, map[string]listing{}}
}

// errUnlisted says why files that a storage does not list are not taken for
// deleted ones: Android hides them from an application that has lost its
// permission, and gives no error.
var errUnlisted = errors.New("this directory holds files that it does not list (permission withdrawn?): " +
	"they are not taken for deleted")

// has reports whether what name leads to is called so. An error is that of
// at: nothing is known.
func (l listings) has(name string) (there bool, at string, err error) {
	for ; name != "."; name = parentOf(name) {
		dir, base := parentOf(name), path.Base(name)
		in, err := l.read(dir)
		switch {
		case err != nil:
			return false, dir, fmt.Errorf("cannot read directory: %w", err)
		case in.names[base]:
		case in.lower[strings.ToLower(base)] && l.folds:
			// The filesystem does not tell the cases apart: the name leads to
			// what it, or a directory above it, was renamed to.
			return false, "", nil
		default:
			// Not under the name of the directory, whose own entry is right.
			return false, dir + "/", errUnlisted
		}
	}
	return true, "", nil
}

func (l listings) read(dir string) (listing, error) {
	if in, ok := l.dir[dir]; ok {
		return in, nil
	}
	entries, err := l.fs.ReadDir(dir)
	var some *fsys.EntryError // the others of a damaged directory
	if err != nil && !errors.As(err, &some) {
		return listing{}, err
	}
	in := listing{names: map[string]bool{}, lower: map[string]bool{}}
	add := func(name string) { in.names[name], in.lower[strings.ToLower(name)] = true, true }
	for _, e := range entries {
		add(e.Name())
	}
	if some != nil {
		for _, name := range some.Names {
			add(name)
		}
	}
	l.dir[dir] = in
	return in, nil
}
