package config

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
)

// Place is where a folder lies on the disk, or would: links are followed, and
// directories known by what they are and not only by name, since a disk may
// ignore case or be mounted twice.
type Place struct {
	Path string      // as it was given
	real string      // links followed
	self os.FileInfo // what is there, nil if nothing is
	// within is what is there, and the directories above it.
	within []os.FileInfo
}

// Place returns the place of a folder with this path. It refuses one that holds
// the files this program keeps for this device alone, or that lies among them:
// synchronized, the identity and the configuration of a device would be
// replaced by those of another.
//
// It asks the disk, which may never answer (a network share whose server is
// off).
func (p Paths) Place(path string) (Place, error) {
	path, err := ExpandPath(path)
	if err != nil {
		return Place{}, err
	}
	at := look(path)
	if look(p.StateDir).holds(at) {
		return Place{}, fmt.Errorf("%s is in the state directory of this device (%s): choose another directory", path, p.StateDir)
	}
	for _, own := range []string{p.StateDir, p.ConfigFile, p.Socket} {
		// Each can be a link: the directory that holds the link counts as
		// much as what it leads to.
		if own != "" && (at.holds(look(own)) || at.holds(look(filepath.Dir(own)))) {
			return Place{}, fmt.Errorf("%s contains files that belong to this device alone (%s): choose another directory", path, own)
		}
	}
	return at, nil
}

// Overlaps tells whether one of two places is in the other. Two folders there
// would take each other's files.
func (p Place) Overlaps(o Place) bool { return p.holds(o) || o.holds(p) }

// holds tells whether o is p, or lies in it.
func (p Place) holds(o Place) bool {
	if rel, err := filepath.Rel(p.real, o.real); err == nil && filepath.IsLocal(rel) {
		return true
	}
	return p.self != nil && slices.ContainsFunc(o.within, func(dir os.FileInfo) bool { return os.SameFile(p.self, dir) })
}

func look(path string) Place {
	p := Place{Path: path, real: realPath(path)}
	for dir := p.real; ; dir = filepath.Dir(dir) {
		if st, err := os.Stat(dir); err == nil {
			p.within = append(p.within, st)
			if dir == p.real {
				p.self = st
			}
		}
		if dir == filepath.Dir(dir) {
			return p
		}
	}
}

// realPath follows the symbolic links in the part of path that exists: the
// directory of a new folder is created later.
func realPath(path string) string {
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	for dir, rest := path, ""; ; {
		if real, err := filepath.EvalSymlinks(dir); err == nil {
			return filepath.Join(real, rest)
		}
		up := filepath.Dir(dir)
		if up == dir {
			return path
		}
		dir, rest = up, filepath.Join(filepath.Base(dir), rest)
	}
}
