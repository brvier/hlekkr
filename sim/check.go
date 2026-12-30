package sim

import (
	"fmt"
	"io/fs"
	"maps"
	"path"
	"slices"

	"hlekkr/core/brand"
	"hlekkr/core/engine"
	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

type liveEntry struct {
	kind    string
	content string
	mode    fs.FileMode
}

func (n *Node) live() map[string]liveEntry {
	out := map[string]liveEntry{}
	for name, e := range n.mfs.Snapshot(brand.ReservedDir) {
		switch {
		case e.Dir:
			out[name] = liveEntry{kind: "dir"}
		case e.Symlink:
			out[name] = liveEntry{kind: "link", content: e.Target}
		default:
			out[name] = liveEntry{kind: "file", content: string(e.Data), mode: e.Mode.Perm()}
		}
	}
	return out
}

// knowing are the traits that leave each device all it knows of the history
// of the files: a change made from a version is always seen as such.
var knowing = Traits{Limits, Hold, Guard, NoPermissions, NoExchange, InPlace, Again, MidScan, MidPull, LongNames}

// Check verifies the invariants once the devices are healed and hold nothing
// back: they all have the same folder, and it lacks nothing that a user wrote.
func (c *Cluster) Check() error {
	var p problems
	first := c.nodes[0]
	ref := first.live()
	if c.mode != NoVault {
		c.checkVault(p.add)
		// A node that went back to a snapshot may present older entries than
		// before, and nothing tells it from one that lies (docs/CRYPTO.md
		// §6.4).
		for _, n := range c.trusted() {
			if want := c.injected[n.idx]; n.tampered != want && !c.nodes[len(c.nodes)-1].wentBack {
				p.add("%s detected %d tamperings, %d were made", n.name, n.tampered, want)
			}
		}
	}
	for _, n := range c.trusted() {
		tree := n.live()
		if n != first {
			for name, e := range ref {
				if o, ok := tree[name]; !ok {
					p.add("%s lacks %s (present on %s)", n.name, name, first.name)
				} else if why := n.differs(first, name, o, e); why != "" {
					p.add("%s: %s differs from %s: %s", n.name, name, first.name, why)
				}
			}
			for name := range tree {
				if _, ok := ref[name]; !ok {
					p.add("%s has extra %s", n.name, name)
				}
			}
		}
		// A twin that one device alone changed has no conflict copy: every
		// other version of it is what these changes were made from. Past
		// the number of states an entry lists, an earlier one may come
		// back as a conflict.
		for name := range tree {
			origin, isCopy := engine.ConflictOrigin(name)
			by := c.changed[origin]
			if !isCopy || !c.twins[origin] || len(by) > 1 || len(c.traits.Without(knowing)) > 0 {
				continue
			}
			few := true
			for _, k := range by {
				few = k < engine.MaxAncestors
			}
			if few {
				p.add("%s: conflict copy %s of a twin changed by %d device", n.name, name, len(by))
			}
		}
		for _, cname := range n.conflicts {
			if _, ok := ref[cname]; !ok && !c.removed[cname] {
				p.add("conflict copy %s (made by %s) missing", cname, n.name)
			}
		}
		if err := c.checkDevice(n, tree, p.add); err != nil {
			return err
		}
	}
	for name, by := range c.dirs {
		if ref[name].kind != "dir" {
			p.add("the directory %s, that the user of %s made, is gone", name, by)
		}
	}
	c.checkAlive(p.add, first)
	return p.err()
}

// differs says how what two devices hold under one name is not the same.
func (n *Node) differs(o *Node, name string, mine, its liveEntry) string {
	switch {
	case mine.kind != its.kind:
		return fmt.Sprintf("a %s, not a %s", mine.kind, its.kind)
	case mine.content != its.content:
		return fmt.Sprintf("%q..., not %q...", truncate(mine.content), truncate(its.content))
	case mine.mode != its.mode && n.keepsMode(name) && o.keepsMode(name):
		return fmt.Sprintf("mode %o, not %o", mine.mode, its.mode)
	}
	return ""
}

// keepsMode reports whether a file of n has the permissions that the others
// give it. One made by a device that keeps none says nothing of them: as a
// conflict copy, or in the place of another file, it has those that n knew
// for that name. Those that its user gives it in a folder that only receives
// stay there.
func (n *Node) keepsMode(name string) bool {
	if n.plain {
		return false
	}
	fi, _ := n.db.Local(name)
	known := fi != nil && fi.Permissions != 0
	if n.given[name] && (n.kind == engine.ReceiveOnly || !known) {
		return false
	}
	return known || !engine.IsConflictName(name) && !n.modes[name]
}

// checkDevice verifies what must be true of any device once nothing moves
// any more, whatever its settings.
func (c *Cluster) checkDevice(n *Node, tree map[string]liveEntry, add func(string, ...any)) error {
	files, size := 0, 0
	for _, name := range slices.Sorted(maps.Keys(tree)) {
		e := tree[name]
		if e.kind != "file" {
			continue
		}
		if _, ok := c.written[e.content]; !ok && e.content != "" {
			add("%s: %s has content never written by a user (%q...)", n.name, name, truncate(e.content))
		}
		if !n.excluded(name) {
			files, size = files+1, size+len(e.content)
		}
	}
	n.answer(add)
	needs, err := n.db.Needs()
	if err != nil {
		return err
	}
	st, err := n.eng.Status()
	if err != nil {
		return err
	}
	if st.State == engine.StateError {
		add("%s: folder in error: %s", n.name, st.Error)
	}
	// A file held back by a limit stays needed, with the error it had.
	if !c.limited() {
		for _, need := range needs {
			if !c.blocked(need.Name) {
				add("%s still needs %s", n.name, need.Name)
			}
		}
		for _, e := range st.Errors {
			if !c.blocked(e.Name) {
				add("%s still shows an error for %s: %s", n.name, e.Name, e.Message)
			}
		}
	}
	if st.State == engine.StateSyncing && len(needs) == 0 {
		add("%s: %d files and %d deletions shown as needed, none is", n.name, st.NeedFiles, st.NeedDeletions)
	}
	if st.LocalFiles != files || st.LocalBytes != int64(size) {
		add("%s shows %d files and %d bytes, its folder has %d and %d", n.name, st.LocalFiles, st.LocalBytes, files, size)
	}
	if st.PendingDeletions > 0 {
		add("%s: %d deletions still wait for a confirmation", n.name, st.PendingDeletions)
	}
	return nil
}

// checkAlive verifies that what the users wrote is in the folder of one of
// these devices, unless some user replaced or removed it.
func (c *Cluster) checkAlive(add func(string, ...any), devices ...*Node) {
	alive := map[string]bool{}
	for _, n := range devices {
		for _, data := range userFiles(n.mfs) {
			alive[data] = true
		}
	}
	for data, where := range c.written {
		if c.gone[data] || alive[data] {
			continue
		}
		var in []string
		for _, n := range c.trusted() {
			for name, e := range n.mfs.Snapshot("") {
				if !e.Dir && string(e.Data) == data {
					in = append(in, n.name+":"+name)
				}
			}
		}
		slices.Sort(in)
		add("content written at %s (%q...) lost, found in %v", where, truncate(data), in)
	}
}

// limited reports whether some device limits the size of what it exchanges.
func (c *Cluster) limited() bool {
	return slices.ContainsFunc(c.trusted(), func(n *Node) bool { return n.limit > 0 })
}

// blocked reports whether a name cannot come to every device as long as the
// settings stay: it is a directory here and something else there, or it is
// below one. A limit holds the file back, a folder that only sends or only
// receives keeps its own, or the directory holds what its device excludes.
// The same goes for two names that differ by case, on a disk where they are
// one (settleCase).
func (c *Cluster) blocked(name string) bool {
	if !c.restrained() {
		return false
	}
	for ; name != "."; name = path.Dir(name) {
		var dir, other bool
		for _, n := range c.trusted() {
			if st, err := n.mfs.Lstat(name); err == nil {
				dir, other = dir || st.IsDir(), other || !st.IsDir()
			}
			if n.folds && n.namesake(name) != "" {
				return true
			}
		}
		if dir && other {
			return true
		}
	}
	return false
}

// fails reports whether n shows an error for something that is not blocked,
// nor held back by a limit.
func (n *Node) fails() bool {
	st, err := n.eng.Status()
	return err != nil || !n.c.limited() &&
		slices.ContainsFunc(st.Errors, func(e engine.FileError) bool { return !n.c.blocked(e.Name) })
}

// checkRestrained verifies what must be true while the devices keep their
// settings: a folder that only sends or only receives, exclusions, a size
// limit, some of the others.
func (c *Cluster) checkRestrained() error {
	var p problems
	trees := map[*Node]map[string]liveEntry{}
	for _, n := range c.trusted() {
		trees[n] = n.live()
	}
	// big are the names that a limit keeps from some device, and hollow the
	// directories that something excluded, or a change of its own, may keep
	// on one device when the others have removed them.
	big, hollow := map[string]bool{}, map[string]bool{}
	for _, n := range c.trusted() {
		own, err := n.ownChanges()
		if err != nil {
			return err
		}
		for name, e := range trees[n] {
			if own[name] || c.excludedSomewhere(name) {
				for d := path.Dir(name); d != "."; d = path.Dir(d) {
					hollow[d] = true
				}
			}
			for _, o := range c.trusted() {
				if o.limit > 0 && int64(len(e.content)) > o.limit {
					big[name] = true
				}
			}
		}
		if err := c.checkDevice(n, trees[n], p.add); err != nil {
			return err
		}
	}
	for _, a := range c.trusted() {
		for _, b := range c.trusted() {
			if a == b || !c.exchanging(a, b) || a.kind == engine.ReceiveOnly || b.kind == engine.SendOnly {
				continue
			}
			if b.kind == engine.ReceiveOnly && !c.agreed() {
				continue // it takes the version of one of the others
			}
			if a.kind == engine.SendOnly {
				continue // the others have their own changes too
			}
			own, err := b.ownChanges()
			if err != nil {
				return err
			}
			// What a has, b has too, as it is.
			for name, e := range trees[a] {
				if a.excluded(name) || b.excluded(name) || big[name] || own[name] || e.kind == "dir" && hollow[name] || c.blocked(name) {
					continue
				}
				o, ok := trees[b][name]
				if !ok {
					p.add("%s (%s) lacks %s (present on %s)", b.name, b.kind, name, a.name)
				} else if why := b.differs(a, name, o, e); why != "" {
					p.add("%s (%s): %s differs from %s: %s", b.name, b.kind, name, a.name, why)
				}
			}
			if b.kind != engine.ReceiveOnly {
				continue // the other way round comes with the pair (b, a)
			}
			for name, e := range trees[b] {
				_, ok := trees[a][name]
				if !ok && !a.excluded(name) && !b.excluded(name) && !big[name] && !own[name] && !(e.kind == "dir" && hollow[name]) && !c.blocked(name) {
					p.add("%s (%s) has extra %s", b.name, b.kind, name)
				}
			}
		}
	}
	// What a device keeps for itself is nowhere else.
	for _, n := range c.trusted() {
		for data, name := range n.kept {
			for _, o := range c.trusted() {
				if o != n && slices.Contains(slices.Collect(maps.Values(userFiles(o.mfs))), data) {
					p.add("%s has the content of %s (%q...), that %s keeps for itself", o.name, name, truncate(data), n.name)
				}
			}
		}
	}
	c.checkAlive(p.add, c.trusted()...)
	return p.err()
}

// ownChanges lists what a folder that only receives keeps of its own, and what
// it changed when it still sent, if nobody has heard of it: the untrusted node
// takes nothing from it any more.
func (n *Node) ownChanges() (map[string]bool, error) {
	own := map[string]bool{}
	silent := n.kind == engine.ReceiveOnly && n.c.mode == RelayVault
	err := n.db.LocalAll(func(fi *pb.FileInfo) error {
		if fi.Invalid && !n.excluded(fi.Name) || silent && !n.heardOf(fi) {
			own[fi.Name] = true
		}
		return nil
	})
	return own, err
}

// heardOf reports whether another device has this version of a file, or one
// that comes after it.
func (n *Node) heardOf(fi *pb.FileInfo) bool {
	entries, _ := n.db.Remotes(fi.Name)
	return slices.ContainsFunc(entries, func(e index.RemoteEntry) bool {
		order := index.Compare(e.File.Version, fi.Version)
		return order == index.Equal || order == index.Greater
	})
}

func (c *Cluster) excludedSomewhere(name string) bool {
	return slices.ContainsFunc(c.trusted(), func(n *Node) bool { return n.excluded(name) })
}

// exchanging reports whether what two devices do goes from one to the other:
// they share the folder with each other, or both do with one that passes
// everything on. A node that lies keeps some of it for itself, and nothing
// tells.
func (c *Cluster) exchanging(a, b *Node) bool {
	share := func(a, b *Node) bool {
		return !a.unshared[b.idx] && !b.unshared[a.idx] && (c.mode != RelayVault || a.untrusted || b.untrusted)
	}
	return share(a, b) || slices.ContainsFunc(c.nodes, func(p *Node) bool {
		s := p.settings
		s.unshared = nil
		return p != a && p != b && !s.restrains() && share(a, p) && share(p, b) && (c.mode != MaliciousVault || !p.untrusted)
	})
}

// agreed reports whether the devices that send all exchange with each other,
// and so hold one same version of everything.
func (c *Cluster) agreed() bool {
	for _, a := range c.trusted() {
		if a.kind == engine.SendOnly {
			return false
		}
		for _, b := range c.trusted() {
			if a != b && !c.exchanging(a, b) {
				return false
			}
		}
	}
	return true
}
