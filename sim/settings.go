package sim

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"slices"
	"strings"
	"time"

	"hlekkr/core/engine"
	"hlekkr/core/fsys"
)

// settings are what the user of a device chose for the folder.
type settings struct {
	kind     engine.FolderType
	patterns []string     // of what is excluded
	limit    int64        // no larger file is exchanged; 0: no limit
	held     bool         // nothing is exchanged on the current network
	unshared map[int]bool // the devices it does not share the folder with
}

func (s settings) clone() settings {
	s.patterns, s.unshared = slices.Clone(s.patterns), maps.Clone(s.unshared)
	return s
}

// restrains reports whether these settings keep the folder from being the
// same as elsewhere.
func (s settings) restrains() bool {
	return s.kind != engine.SendReceive || len(s.patterns) > 0 || s.limit > 0 || s.held || len(s.unshared) > 0
}

// excluded reports whether the patterns exclude a name: each element of the
// path is compared with a pattern without "/", and each of its prefixes with
// one that has some.
func (s settings) excluded(name string) bool {
	elements := strings.Split(name, "/")
	for i, element := range elements {
		for _, p := range s.patterns {
			subject := element
			if strings.Contains(p, "/") {
				subject = strings.Join(elements[:i+1], "/")
			}
			if ok, _ := path.Match(p, subject); ok {
				return true
			}
		}
	}
	return false
}

// simPatterns are the patterns the users draw from.
var simPatterns = []string{"*.dat", "f1.txt", "a", "a/c", "b/*", "notes", "link", "*.r"}

// changes are what may happen to a device besides the ordinary work on its
// files, by trait.
var changes = map[Trait]func(*Node) error{
	Types:        (*Node).changeKind,
	Patterns:     (*Node).changePatterns,
	Limits:       (*Node).changeLimit,
	Hold:         func(n *Node) error { n.changeNetwork(); return nil },
	Unshare:      (*Node).changeSharing,
	Guard:        func(n *Node) error { n.confirm(); return nil },
	Rejoin:       (*Node).leaveOrJoin,
	Restore:      (*Node).restoreIndex,
	Snapshot:     (*Node).rollBack,
	NodeSnapshot: func(n *Node) error { return n.c.nodes[len(n.c.nodes)-1].rollBack() },
	PowerCut:     func(n *Node) error { return n.receive(1 + n.c.rng.IntN(3)) },
	Unplug:       func(n *Node) error { n.plug(); return nil },
	Again:        (*Node).makeAndRemove,
	Resolve:      (*Node).resolve,
	MidPull:      func(n *Node) error { return n.receive(0) },
}

// equip gives the machines what the traits of the scenario say.
func (c *Cluster) equip() {
	some := func(t Trait, equip func(*Node)) {
		if !c.traits.Has(t) {
			return
		}
		one := c.rng.IntN(len(c.trusted()))
		for i, n := range c.trusted() {
			if i == one || c.rng.IntN(3) == 0 {
				equip(n)
			}
		}
	}
	some(NoPermissions, func(n *Node) { n.plain = true })
	some(FoldCase, func(n *Node) { n.folds = true; n.mfs.FoldCase() })
	for _, n := range c.nodes {
		if c.traits.Has(NoExchange) {
			n.mfs.NoExchange()
		}
		if c.traits.Has(PowerCut) {
			n.mfs.PowerCuts(func(k int) int {
				if c.rng.IntN(2) == 0 {
					return k // the disk had just received everything
				}
				return c.rng.IntN(k + 1)
			})
		}
		if c.traits.Has(Skew) {
			n.skew = time.Duration(c.rng.IntN(5)-2) * 40 * time.Minute
		}
	}
}

// reconfigure changes a setting that a folder reads when it opens.
func (n *Node) reconfigure(change func()) error {
	if n.away {
		change()
		return nil
	}
	if err := n.closeFolder(); err != nil {
		return err
	}
	change()
	n.reveal()
	return n.openFolder()
}

func (n *Node) changeKind() error {
	kinds := []engine.FolderType{engine.SendReceive, engine.SendReceive, engine.ReceiveOnly, engine.SendOnly}
	kind := kinds[n.c.rng.IntN(len(kinds))]
	if n.untrusted || kind == n.kind {
		return nil
	}
	n.c.logf("%s: the folder becomes %s", n.name, kind)
	return n.reconfigure(func() { n.kind = kind })
}

func (n *Node) changePatterns() error {
	if n.untrusted {
		return nil
	}
	p := n.c.pick(simPatterns)
	return n.reconfigure(func() {
		if i := slices.Index(n.patterns, p); i >= 0 {
			n.patterns = slices.Delete(n.patterns, i, i+1)
		} else {
			n.patterns = append(n.patterns, p)
		}
		n.c.logf("%s: excluded: %q", n.name, n.patterns)
	})
}

// changeLimit sets a limit that lets the small files through or not, or
// lifts the one there is.
func (n *Node) changeLimit() error {
	if n.untrusted {
		return nil
	}
	if n.limit > 0 {
		n.limit = 0
	} else {
		n.limit = []int64{10, 1 << 10}[n.c.rng.IntN(2)]
	}
	n.c.logf("%s: exchanges files up to %d bytes", n.name, n.limit)
	n.model.SetSizeLimit("shared", n.limit)
	return nil
}

// changeNetwork moves the device to a network where the folder is held, or
// back.
func (n *Node) changeNetwork() {
	if n.untrusted {
		return
	}
	n.held = !n.held
	n.c.logf("%s: held: %v", n.name, n.held)
	n.model.SetHeld("shared", n.held)
}

// changeSharing makes two devices stop sharing the folder with each other, or
// share it again.
func (n *Node) changeSharing() error {
	o := n.c.nodes[n.c.rng.IntN(len(n.c.nodes))]
	if o == n {
		return nil
	}
	apart := !n.unshared[o.idx]
	n.c.logf("%s and %s share the folder: %v", n.name, o.name, !apart)
	return errors.Join(n.setApart(o, apart), o.setApart(n, apart))
}

func (n *Node) setApart(o *Node, apart bool) error {
	return n.reconfigure(func() {
		if n.unshared == nil {
			n.unshared = map[int]bool{}
		}
		if n.unshared[o.idx] = apart; !apart {
			delete(n.unshared, o.idx)
		}
	})
}

// confirm accepts the deletions that wait for a confirmation, and reports
// whether there were some.
func (n *Node) confirm() bool {
	if n.untrusted || n.away {
		return false
	}
	st, err := n.eng.Status()
	if err != nil || st.PendingDeletions == 0 {
		return false
	}
	err = n.eng.ConfirmDeletions(st.PendingDeletions)
	n.c.logf("%s: %d deletions confirmed%s", n.name, st.PendingDeletions, because(err))
	return err == nil
}

// leaveOrJoin removes the folder from a device, whose files stay, or adds it
// again: the device then finds it with the files it had, and what its user
// made of them.
func (n *Node) leaveOrJoin() error {
	c := n.c
	if n.untrusted || n.away && n.unplugged != nil {
		return nil // nobody adds a folder on a disk that is not there
	}
	if n.away {
		c.logf("%s: joins the folder", n.name)
		n.away = false
		n.reveal()
		return n.openFolder()
	}
	if present := slices.DeleteFunc(c.trusted(), func(o *Node) bool { return o.away }); len(present) == 1 {
		return nil // somebody keeps it
	}
	if err := n.closeFolder(); err != nil {
		return err
	}
	c.logf("%s: leaves the folder", n.name)
	n.away, n.oldIndex = true, nil
	n.forget()
	return os.Remove(n.dbPath)
}

// restoreIndex stops the daemon, keeps a copy of the index or puts back the one
// it kept, and starts it again: its state restored without the files.
func (n *Node) restoreIndex() error {
	c := n.c
	if n.untrusted || n.away {
		return nil
	}
	up := c.cut(n)
	if err := n.closeFolder(); err != nil {
		return err
	}
	if n.oldIndex == nil {
		c.logf("%s: its index is copied", n.name)
		var err error
		n.oldIndex, err = os.ReadFile(n.dbPath)
		n.oldPast = pastOf(n)
		return errors.Join(err, c.restart(n, up))
	}
	c.logf("%s: gets the copy of its index back", n.name)
	err := errors.Join(os.WriteFile(n.dbPath, n.oldIndex, 0o600), c.restart(n, up))
	if err != nil {
		return err
	}
	n.oldIndex = nil
	n.excuse()
	n.forget()
	maps.Copy(n.past, n.oldPast)
	return nil
}

// pastOf copies what the index of n has known (Node.past).
func pastOf(n *Node) map[string][]string {
	past := map[string][]string{}
	for name, had := range n.past {
		past[name] = slices.Clone(had)
	}
	return past
}

// snapshot is a whole device at some moment, or the untrusted node.
type snapshot struct {
	disk     *fsys.MemFS
	index    []byte
	settings settings
	// What its user had there that the others did not know of, and what its
	// index had known (Node).
	private, kept, unseen map[string]string
	past                  map[string][]string
}

// rollBack takes a snapshot of the device or puts it back to the one it has.
// Half of the time only files come back from it, as from a backup.
func (n *Node) rollBack() error {
	c := n.c
	if n.away || n.unplugged != nil || n.untrusted && c.mode == NoVault {
		return nil
	}
	old := n.oldSnapshot
	if old != nil && !n.untrusted && c.rng.IntN(2) == 0 {
		n.restoreFiles(old.disk)
		return nil
	}
	up := c.cut(n)
	n.abandon()
	n.close()
	present := userFiles(n.mfs)
	var err error
	if old == nil {
		c.logf("%s: SNAPSHOT", n.name)
		old = &snapshot{
			disk: n.mfs.Copy(), settings: n.settings.clone(),
			private: maps.Clone(n.private), kept: maps.Clone(n.kept), unseen: maps.Clone(n.unseen), past: pastOf(n),
		}
		old.index, err = os.ReadFile(n.dbPath)
		n.oldSnapshot = old
	} else {
		c.logf("%s: BACK TO ITS SNAPSHOT", n.name)
		n.wentBack = true
		n.private, n.kept, n.unseen = old.private, old.kept, old.unseen
		n.mfs.Restore(old.disk)
		// Two devices stop or share together: this stays as it is.
		old.settings.unshared = n.unshared
		n.settings = old.settings.clone()
		err = os.WriteFile(n.dbPath, old.index, 0o600)
		n.oldSnapshot = nil
	}
	if err := errors.Join(err, c.restart(n, up)); err != nil {
		return err
	}
	c.afterRollBack(n, present)
	maps.Copy(n.past, old.past)
	return nil
}

// restoreFiles puts old copies of the files over those of n, with their
// dates.
func (n *Node) restoreFiles(from *fsys.MemFS) {
	defer n.c.track(n)()
	files := userFiles(from)
	n.c.logf("%s: old copies of %d files put back", n.name, len(files))
	for _, name := range slices.Sorted(maps.Keys(files)) {
		now, err := n.mfs.ReadFile(name)
		if st, serr := from.Lstat(name); serr == nil && (err != nil || string(now) != files[name]) {
			n.mfs.WriteFile(name, []byte(files[name]), st.ModTime())
		}
	}
}

// plug takes away the disk the folder is on, or brings it back. Without it,
// the directory where it is mounted is there, and empty.
func (n *Node) plug() {
	if n.untrusted {
		return
	}
	if n.unplugged != nil {
		n.c.logf("%s: the disk is BACK", n.name)
		n.mfs.Restore(n.unplugged)
		n.unplugged = nil
		return
	}
	n.c.logf("%s: the disk is UNPLUGGED", n.name)
	n.c.fail(n)
	n.unplugged = n.mfs.Copy()
	n.mfs.Restore(fsys.NewMemFS("mount point", n.now))
}

// resolve settles one of the conflicts that n shows, in the application or by
// hand.
func (n *Node) resolve() error {
	c := n.c
	if n.untrusted || n.away || n.unplugged != nil || n.task != nil {
		return nil
	}
	var copies []string
	for name := range userFiles(n.mfs) {
		if engine.IsConflictName(name) {
			copies = append(copies, name)
		}
	}
	if len(copies) == 0 {
		return nil
	}
	slices.Sort(copies)
	name := c.pick(copies)
	origin, ok := engine.ConflictOrigin(name)
	if !ok {
		return nil
	}
	held := maps.Clone(n.custody)
	done := c.track(n)
	var err error
	how := []string{engine.KeepOriginal, engine.KeepConflict, engine.KeepBoth, "delete the copy", "move the copy"}[c.rng.IntN(5)]
	switch how {
	case "delete the copy":
		err = n.mfs.UserDo(func() error { return n.mfs.Remove(name) })
	case "move the copy":
		err = n.mfs.UserDo(func() error { return n.mfs.Rename(name, origin) })
	default:
		_, err = n.eng.ResolveConflict(name, how)
	}
	c.logf("%s: conflict %s settled: %s%s", n.name, name, how, because(err))
	done()
	if slices.Contains([]string{engine.KeepOriginal, engine.KeepConflict, engine.KeepBoth}, how) {
		maps.Copy(n.custody, held) // what the engine sets aside is in the trash
	}
	n.conflicts = slices.DeleteFunc(n.conflicts, func(s string) bool { return s == name })
	c.checkCustody(n)
	return nil
}

// restrained reports whether some device holds something back.
func (c *Cluster) restrained() bool {
	return slices.ContainsFunc(c.trusted(), func(n *Node) bool { return n.restrains() })
}

// liftSettings gives every device a plain folder, shared with all.
func (c *Cluster) liftSettings() error {
	c.logf("=== plain folders ===")
	for _, n := range c.nodes {
		if !n.restrains() {
			continue
		}
		n.model.SetSizeLimit("shared", 0)
		if err := n.reconfigure(func() { n.settings = settings{} }); err != nil {
			return fmt.Errorf("%s: %w", n.name, err)
		}
	}
	return nil
}

// settleCase renames what the disk of n cannot hold beside what comes: names
// that differ only by case. The error shown to the user says so. When what he
// renamed comes back, something still holds back the rest of it elsewhere: he
// leaves it at that until every folder is plain.
func (n *Node) settleCase() {
	if !n.folds {
		return
	}
	needs, err := n.db.Needs()
	if err != nil {
		return
	}
	defer n.c.track(n)()
	for _, need := range needs {
		// The first element that differs is the one to rename.
		at := ""
		for _, element := range strings.Split(need.Name, "/") {
			at = path.Join(at, element)
			has := n.namesake(at)
			if has == "" || n.c.restrained() && n.renamed[has] {
				continue
			}
			n.renamed[has] = true
			n.c.counter++
			to := fmt.Sprintf("%s-%d", has, n.c.counter)
			n.mfs.UserDo(func() error { return n.mfs.Rename(has, to) })
			n.c.logf("%s: rename %s -> %s, for %s", n.name, has, to, need.Name)
		}
	}
}

// namesake returns the name that the disk of n has beside this one, and that
// differs from it only by case, in its last element.
func (n *Node) namesake(name string) string {
	dir, want := path.Split(name)
	entries, _ := n.mfs.ReadDir(path.Clean(dir))
	for _, e := range entries {
		if has := e.Name(); has != want && strings.EqualFold(has, want) {
			return dir + has
		}
	}
	return ""
}
