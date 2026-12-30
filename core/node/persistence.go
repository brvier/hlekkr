package node

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
)

// writeAtomicFile writes path through a unique temporary file in the same
// directory. Node state and group saves can be requested by several
// goroutines; their save mutexes serialize them, and the unique name also
// makes a leftover temporary file harmless to another writer. An error does
// not give that name: one that lasts is the same problem at each attempt, and
// the other devices are told of it once.
func writeAtomicFile(path string, data []byte) (err error) {
	defer func() {
		if e, ok := errors.AsType[*fs.PathError](err); ok {
			err = e.Err
		} else if e, ok := errors.AsType[*os.LinkError](err); ok {
			err = e.Err
		}
	}()
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+"-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	closed := false
	defer func() {
		if !closed {
			f.Close()
		}
		os.Remove(tmp)
	}()
	if err := f.Chmod(0o600); err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		closed = true
		return err
	}
	closed = true
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	syncDir(dir)
	return nil
}

// syncDir makes what was renamed or deleted in a directory last through a
// power cut, on the disks that can.
func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		d.Sync()
		d.Close()
	}
}

// setAside renames a file of the state that cannot be read and returns its
// new name, "state.json.bad" for "state.json". One set aside earlier stays:
// the next has a number.
func setAside(path string) (string, error) {
	for i := 0; ; i++ {
		to := path + ".bad"
		if i > 0 {
			to += "." + strconv.Itoa(i)
		}
		_, err := os.Lstat(to)
		if errors.Is(err, os.ErrNotExist) {
			return to, os.Rename(path, to)
		}
		if err != nil {
			return "", err
		}
	}
}
