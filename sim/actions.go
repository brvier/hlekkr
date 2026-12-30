package sim

import (
	"bytes"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"slices"
	"strings"
	"time"

	"hlekkr/core/brand"
	"hlekkr/core/engine"
	"hlekkr/core/fsys"
	"hlekkr/core/index"
)

var (
	simDirs   = []string{"", "a", "b", "a/c"}
	simFiles  = []string{"f1.txt", "f2.txt", "f3.dat", "notes"}
	longNames = []string{
		strings.Repeat("é", 117) + "1.txt",
		strings.Repeat("é", 117) + "2.txt",
		strings.Repeat("a long name ", 19) + "and its end",
	}
)

// habits are what the users do besides ordinary actions, by trait.
var habits = map[Trait]func(*Node){
	Clash:    (*Node).changeNature,
	InPlace:  (*Node).writeInPlace,
	Undo:     (*Node).undo,
	Again:    (*Node).again,
	FoldCase: (*Node).shout,
}

func (c *Cluster) newContent(n *Node) []byte {
	c.counter++
	tag := fmt.Sprintf("seed %d node %s write %d\n", c.seed, n.name, c.counter)
	switch r := c.rng.IntN(100); {
	case r < 3: // multi-block file
		size := index.BlockSize + 1 + c.rng.IntN(64<<10)
		return bytes.Repeat([]byte(tag), size/len(tag)+1)[:size]
	case r < 6: // empty file
		return []byte{}
	}
	return []byte(tag)
}

// userEntries lists the user's own entries (no reserved dir, no conflict
// copy).
func (n *Node) userEntries() (files, dirs, links []string) {
	snap := n.mfs.Snapshot(brand.ReservedDir)
	for _, name := range slices.Sorted(maps.Keys(snap)) {
		switch e := snap[name]; {
		case engine.IsConflictName(name):
		case e.Dir:
			dirs = append(dirs, name)
		case e.Symlink:
			links = append(links, name)
		default:
			files = append(files, name)
		}
	}
	return
}

// isForFiles reports whether the users put files under a name. Only Clash has
// them do so where others have a directory or a link.
func (c *Cluster) isForFiles(name string) bool {
	switch {
	case name == "" || reserved(name):
		return false
	case c.traits.Has(Clash):
		return true
	}
	name = strings.ToLower(name)
	return name != "e" && path.Base(name) != "link" && !slices.Contains(simDirs, name)
}

// userWrite gives a new content to a file of n, whether it is there or not.
func (c *Cluster) userWrite(n *Node, name string) {
	if n.unplugged != nil {
		return
	}
	defer c.track(n)()
	if st, err := n.mfs.Lstat(name); err == nil && !st.Mode().IsRegular() {
		return
	}
	data := c.newContent(n)
	if n.mfs.WriteFile(name, data, n.now()) != nil {
		return // under a file, or a directory that is gone
	}
	c.logf("%s: write %s (%d bytes)", n.name, name, len(data))
}

// userOp is an action of the user of n.
func (c *Cluster) userOp(n *Node) {
	if n.unplugged != nil {
		return // nobody works on a disk that is not there
	}
	if len(c.habits) > 0 && c.rng.IntN(100) < 25 {
		defer c.track(n)()
		c.habits[c.rng.IntN(len(c.habits))](n)
		return
	}
	files, dirs, links := n.userEntries()
	m := n.mfs
	// mkparent makes the directory of a name.
	mkparent := func(name string) error {
		if d := path.Dir(name); d != "." {
			return m.MkdirAll(d, 0o755)
		}
		return nil
	}
	r := c.rng.IntN(100)
	if r < 45 { // create or overwrite a file
		c.userWrite(n, path.Join(c.pick(simDirs), c.pick(c.files)))
		return
	}
	defer c.track(n)()
	switch {
	case r < 60 && len(files) > 0: // delete a file
		name := c.pick(files)
		m.UserDo(func() error { return m.Remove(name) })
		c.logf("%s: delete %s", n.name, name)
	case r < 72 && len(files) > 0: // rename a file
		from := c.pick(files)
		to := path.Join(c.pick(simDirs), c.pick(c.files)+".r")
		if _, err := m.Lstat(to); err == nil {
			return
		}
		m.UserDo(func() error {
			if err := mkparent(to); err != nil {
				return err
			}
			return m.Rename(from, to)
		})
		c.logf("%s: rename %s -> %s", n.name, from, to)
	case r < 78: // mkdir
		d := c.pick(simDirs)
		if d == "" {
			d = "e" // which stays empty
		}
		m.UserDo(func() error { return m.MkdirAll(d, 0o755) })
		c.logf("%s: mkdir %s", n.name, d)
	case r < 84 && len(dirs) > 0: // remove a whole directory tree
		d := c.pick(dirs)
		m.UserDo(func() error {
			for _, name := range slices.Sorted(maps.Keys(m.Snapshot(brand.ReservedDir))) {
				if strings.HasPrefix(name, d+"/") && !engine.IsConflictName(name) {
					if st, err := m.Lstat(name); err == nil && !st.IsDir() {
						m.Remove(name)
					}
				}
			}
			removeEmptyDirs(m, d)
			return nil
		})
		c.logf("%s: rm -r %s", n.name, d)
	case r < 89: // symlink
		name := path.Join(c.pick(simDirs), "link")
		if _, err := m.Lstat(name); err == nil {
			return
		}
		c.counter++
		target := fmt.Sprintf("target-%d", c.counter)
		m.UserDo(func() error {
			if err := mkparent(name); err != nil {
				return err
			}
			return m.Symlink(target, name)
		})
		c.logf("%s: symlink %s -> %s", n.name, name, target)
	case r < 92 && len(links) > 0:
		name := c.pick(links)
		m.UserDo(func() error { return m.Remove(name) })
		c.logf("%s: delete symlink %s", n.name, name)
	case r < 100 && len(files) > 0: // chmod
		name := c.pick(files)
		mode := fs.FileMode(0o644)
		if c.rng.IntN(2) == 0 {
			mode = 0o755
		}
		time.Sleep(time.Second)
		m.UserDo(func() error {
			if err := m.Chmod(name, mode); err != nil {
				return err
			}
			return m.Chtimes(name, n.now())
		})
		n.given[name] = true
		c.logf("%s: chmod %s %o", n.name, name, mode)
	}
}

// removeEmptyDirs removes d and its subdirectories if they contain only
// directories (conflict copies and other files are left in place).
func removeEmptyDirs(m *fsys.MemFS, d string) {
	entries, err := m.ReadDir(d)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() {
			removeEmptyDirs(m, d+"/"+e.Name())
		}
	}
	m.Remove(d) // fails if not empty, which is fine
}

// changeNature puts a file, a directory or a link where there was maybe
// something else.
func (n *Node) changeNature() {
	c, m := n.c, n.mfs
	name := path.Join(c.pick(simDirs), c.pick([]string{"a", "b", "notes", "link"}))
	nature := c.pick([]string{"file", "directory", "link"})
	n.emptied[name] = true // for a moment, and longer if the power fails
	err := m.UserDo(func() error {
		if err := m.RemoveAll(name); err != nil {
			return err
		}
		switch nature {
		case "directory":
			return m.WriteFile(path.Join(name, c.pick(c.files)), c.newContent(n), n.now())
		case "file":
			return m.WriteFile(name, c.newContent(n), n.now())
		}
		if d := path.Dir(name); d != "." {
			if err := m.MkdirAll(d, 0o755); err != nil {
				return err
			}
		}
		c.counter++
		return m.Symlink(fmt.Sprintf("target-%d", c.counter), name)
	})
	c.logf("%s: %s is now a %s%s", n.name, name, nature, because(err))
}

// writeInPlace changes a file without replacing it: some programs add to its
// end, others write over its beginning.
func (n *Node) writeInPlace() {
	c, m := n.c, n.mfs
	files, _, _ := n.userEntries()
	if len(files) == 0 {
		return
	}
	name := c.pick(files)
	c.counter++
	line := fmt.Sprintf("seed %d node %s in place %d\n", c.seed, n.name, c.counter)
	end := c.rng.IntN(3) > 0
	err := m.UserDo(func() error {
		f, err := m.OpenFile(name, os.O_WRONLY, 0)
		if err != nil {
			return err
		}
		defer f.Close()
		var at int64
		if st, err := f.Stat(); err == nil && end {
			at = st.Size()
		}
		if _, err := f.WriteAt([]byte(line), at); err != nil || c.traits.Has(PowerCut) {
			return err // few programs ask the disk to take it, and a power cut shows it
		}
		return f.Sync()
	})
	c.logf("%s: write in %s, at the end: %v%s", n.name, name, end, because(err))
}

// saveAgain has the user of n save the files that are in error since his disk
// has not taken what they hold: nothing else tells the engine that they are
// safe.
func (n *Node) saveAgain() error {
	if len(n.refused) == 0 {
		return nil
	}
	st, err := n.eng.Status()
	if err != nil {
		return err
	}
	for _, e := range st.Errors {
		if st, err := n.mfs.Lstat(e.Name); n.refused[e.Name] && err == nil && st.Mode().IsRegular() {
			delete(n.refused, e.Name)
			data, _ := n.mfs.ReadFile(e.Name)
			err := n.mfs.WriteFile(e.Name, data, st.ModTime())
			n.c.logf("%s: %s is saved again%s", n.name, e.Name, because(err))
		}
	}
	return nil
}

// undo gives a file back a content it had, whether it is still there or not,
// sometimes with the date it had then, as a backup does.
func (n *Node) undo() {
	c := n.c
	if len(n.past) == 0 {
		return
	}
	name := c.pick(slices.Sorted(maps.Keys(n.past)))
	data, date := c.pick(n.past[name]), n.now()
	if then, ok := c.dates[data]; ok && c.rng.IntN(3) == 0 {
		date = then
	}
	err := n.mfs.WriteFile(name, []byte(data), date)
	c.logf("%s: %s gets a former content back (%q... of %s)%s", n.name, name, truncate(data), date.Format("15:04:05"), because(err))
}

// again puts back what some user took away, under the name it had: a directory,
// or a file with what it held. Rather one that n never had, and only knows as
// deleted.
func (n *Node) again() {
	c := n.c
	names := slices.Sorted(maps.Keys(c.left))
	if len(names) == 0 {
		return
	}
	if !n.away {
		had := func(name string) bool { return len(n.past[name]) > 0 || !n.removedElsewhere(name) }
		if never := slices.DeleteFunc(slices.Clone(names), had); len(never) > 0 {
			names = never
		}
	}
	name := c.pick(names)
	what, err := c.pick(c.left[name]), error(nil)
	if what == aDirectory {
		err = n.mfs.UserDo(func() error { return n.mfs.MkdirAll(name, 0o755) })
	} else {
		err = n.mfs.WriteFile(name, []byte(what), n.now())
	}
	c.logf("%s: %s is put back (%q...)%s", n.name, name, truncate(what), because(err))
}

// makeAndRemove has the user of n make a file or a directory, and remove it
// once his device has seen it: the others may well never have it.
func (n *Node) makeAndRemove() error {
	c := n.c
	if n.untrusted || n.unplugged != nil {
		return nil
	}
	c.counter++
	name, directory := fmt.Sprintf("new %d", c.counter), c.rng.IntN(2) == 0
	for _, act := range []func() error{
		func() error {
			if directory {
				return n.mfs.MkdirAll(name, 0o755)
			}
			return n.mfs.WriteFile(name, c.newContent(n), n.now())
		},
		func() error { return n.mfs.Remove(name) },
	} {
		done := c.track(n)
		err := n.mfs.UserDo(act)
		done()
		c.logf("%s: %s is made, then removed (a directory: %v)%s", n.name, name, directory, because(err))
		if err := c.work(n, "scan", 0); err != nil {
			return err
		}
	}
	return nil
}

// shout writes a file whose name differs from the usual ones by its case.
func (n *Node) shout() {
	c := n.c
	name := path.Join(c.pick(simDirs), c.pick(simFiles))
	if i := c.rng.IntN(len(name)); c.rng.IntN(2) == 0 {
		name = strings.ToUpper(name[:i]) + name[i:]
	} else {
		name = strings.ToUpper(name)
	}
	err := n.mfs.WriteFile(name, c.newContent(n), n.now())
	c.logf("%s: write %s%s", n.name, name, because(err))
}
