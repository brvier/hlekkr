package node

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"hlekkr/core/config"
	"hlekkr/core/index"
)

// The index of a folder (dbPath) and the folder in the configuration do not
// come and go at the same instant: a removal can be interrupted, and a folder
// can be taken out of config.toml by hand. An index that stayed must not be
// opened again with the folder: everything deleted in between would be a
// deletion to announce, and would disappear from the other devices. Without
// it, the folder merges with theirs.
//
// The entries of a vault have the same place. They describe copies that may
// be the only ones left, and are never deleted.

// namesake returns the other folder that has the index a folder would have
// here, empty if there is none. An index is named after the ID of its folder,
// and a disk may ignore case, as that of a Mac does: it is of the folder whose
// ID it has to the letter and, as long as there is none, it will be of the first
// one in the configuration.
func (n *Node) namesake(id string) string {
	var others []string
	n.mu.Lock()
	for _, f := range n.cfg.Folders {
		others = append(others, f.ID)
	}
	for other := range n.keepers { // one that was removed may still be at work
		if !slices.Contains(others, other) {
			others = append(others, other)
		}
	}
	n.mu.Unlock()
	mine := slices.Index(others, id)
	alike := func(other string) bool { return other != id && strings.EqualFold(other, id) }
	first := slices.IndexFunc(others, alike)
	if first < 0 {
		return ""
	}
	path := n.dbPath(id)
	if !exists(path) {
		if mine >= 0 && mine < first || !ignoresCase(filepath.Dir(path)) {
			return ""
		}
		return others[first]
	}
	files, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		return others[first]
	}
	owner := ""
	for _, f := range files {
		switch name, _ := strings.CutSuffix(f.Name(), ".db"); {
		case name == id:
			return ""
		case alike(name) && slices.Contains(others, name):
			owner = name
		}
	}
	return owner
}

// ignoresCase tells whether the disk that has dir, which it creates, ignores
// case.
func ignoresCase(dir string) bool {
	os.MkdirAll(dir, 0o700)
	return exists(filepath.Join(filepath.Dir(dir), strings.ToUpper(filepath.Base(dir))))
}

// ownIndex refuses a folder that would have the index of another one: the files
// of each would go to the devices of the other.
func (n *Node) ownIndex(id string) error {
	if other := n.namesake(id); other != "" {
		return fmt.Errorf("the IDs %s and %s differ by case only, and the disk of this device ignores case: one of the two folders needs another ID", id, other)
	}
	return nil
}

// dropIndex deletes the index of a folder that was removed.
func (n *Node) dropIndex(id string) error {
	if n.namesake(id) != "" {
		return nil // it is that of the other folder
	}
	return removeDatabase(n.dbPath(id))
}

// prepareIndex makes room for the index of a folder about to be added, or
// brings back the entries of a vault that was here before.
func (n *Node) prepareIndex(id string, isVault bool) error {
	path, kept := n.dbPath(id), n.keptVaultPath(id)
	if exists(path) {
		folder, err := index.IsIndex(path)
		switch {
		case err != nil:
			return fmt.Errorf("%s: %w", path, err)
		case folder:
			if err := removeDatabase(path); err != nil {
				return err
			}
		case isVault:
			return nil
		default:
			return moveDatabase(path, kept)
		}
	}
	if isVault && exists(kept) {
		return moveDatabase(kept, path)
	}
	return nil
}

// dropStrayIndexes deletes the indexes of the folders that are no longer in
// the configuration.
func (n *Node) dropStrayIndexes(cfg *config.Config) {
	if configGone(n.paths.ConfigFile) {
		return // lost with its folders, and perhaps put back later
	}
	files, err := os.ReadDir(filepath.Dir(n.dbPath("")))
	if err != nil {
		return // none yet
	}
	for _, f := range files {
		id, ok := strings.CutSuffix(f.Name(), ".db")
		if !ok || f.IsDir() || slices.ContainsFunc(cfg.Folders, func(f config.Folder) bool { return strings.EqualFold(f.ID, id) }) {
			continue
		}
		folder, err := index.IsIndex(n.dbPath(id))
		if err == nil && folder {
			n.log.Info("index of a folder that was removed", "folder", id)
			err = removeDatabase(n.dbPath(id))
		}
		if err != nil {
			n.log.Warn("index of a folder that was removed", "folder", id, "err", err)
		}
	}
}

// keptVaultPath is where the entries of a removed vault wait for it, once a
// folder of the same ID was added on this device.
func (n *Node) keptVaultPath(id string) string {
	return filepath.Join(filepath.Dir(n.dbPath(id)), "vault", id+".db")
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return !errors.Is(err, os.ErrNotExist)
}

// removeDatabase deletes an SQLite database. Its journal goes first: left
// alone, it would be applied to the next database of that name.
func removeDatabase(path string) error {
	for _, suffix := range []string{"-wal", "-shm", ""} {
		if err := os.Remove(path + suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	syncDir(filepath.Dir(path))
	return nil
}

// moveDatabase renames an SQLite database, never over another one. Its
// journal goes first: when this stops halfway, doing it again completes it.
func moveDatabase(from, to string) error {
	if exists(to) {
		return fmt.Errorf("%s is in the way", to)
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
		return err
	}
	if err := os.Rename(from+"-wal", to+"-wal"); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Rename(from, to); err != nil {
		return err
	}
	syncDir(filepath.Dir(to))
	syncDir(filepath.Dir(from))
	return nil
}
