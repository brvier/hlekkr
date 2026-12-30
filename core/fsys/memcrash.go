package fsys

import (
	"bytes"
	"maps"
	"slices"
	"time"
)

// This file is what a MemFS keeps of a crash, and of an earlier day.
//
// By default a crash loses the content of the files that were never synced,
// and nothing else. PowerCuts makes it lose what a real disk would: names
// and attributes too, whoever changed them, the engine or the user.

// writeback is how long a kernel keeps a change in memory when nothing asks
// for it on the disk.
const writeback = 30 * time.Second

// change is a change of names or of attributes that the disk may not hold
// yet.
type change struct {
	at time.Time
	// in are the directories whose entries it changes, or the entry whose
	// attributes it changes: syncing one of them makes it durable.
	in   []*memNode
	undo func()
}

// PowerCuts makes crashes lose every change that no sync followed, unless it
// is old enough for the kernel to have written it: a file created, renamed or
// removed whose directory was not synced, attributes, and the content of the
// files the user writes. The disk receives changes in their order: a crash
// undoes the last ones, all but the first keep(n) of the n it could lose.
func (m *MemFS) PowerCuts(keep func(n int) int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.keep = keep
}

// record notes a change that was just made in these entries. Called with
// m.mu held.
func (m *MemFS) record(undo func(), in ...*memNode) {
	if m.keep != nil {
		m.unsynced = append(m.unsynced, change{at: m.now(), in: in, undo: undo})
	}
}

// commit makes durable what changed in n, with the earlier changes this
// depends on: a new directory is not on the disk without its own name in the
// directory above. Nothing is said of the rest. Called with m.mu held.
func (m *MemFS) commit(n *memNode) {
	in := map[*memNode]bool{n: true}
	for i, c := range slices.Backward(m.unsynced) {
		if slices.ContainsFunc(c.in, func(d *memNode) bool { return in[d] }) {
			for _, d := range c.in {
				in[d] = true
			}
			m.unsynced = slices.Delete(m.unsynced, i, i+1)
		}
	}
}

// wrote marks the content of n as just changed and not synced. Called with
// m.mu held.
func (m *MemFS) wrote(n *memNode) {
	n.dirty, n.written, n.mtime = true, m.now(), m.now()
	m.changed(n)
}

// attributes notes that those of n are about to change. Called with m.mu
// held.
func (m *MemFS) attributes(n *memNode) {
	mode, mtime, ctime := n.mode, n.mtime, n.ctime
	m.changed(n)
	m.record(func() { n.mode, n.mtime, n.ctime = mode, mtime, ctime }, n)
}

// dirs lists the directories of the tree at n, n included.
func (n *memNode) dirs() []*memNode {
	if !n.isDir() {
		return nil
	}
	out := []*memNode{n}
	for _, c := range n.children {
		out = append(out, c.dirs()...)
	}
	return out
}

// Crash loses what the disk does not hold, and mounts it again.
func (m *MemFS) Crash() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.faultAfter = 0
	m.mounted++
	written := func(at time.Time) bool { return m.keep != nil && m.now().Sub(at) >= writeback }
	lost := slices.DeleteFunc(m.unsynced, func(c change) bool { return written(c.at) })
	if len(lost) > 0 {
		for _, c := range slices.Backward(lost[m.keep(len(lost)):]) {
			c.undo()
		}
	}
	m.unsynced = nil
	var walk func(n *memNode)
	walk = func(n *memNode) {
		if n.isDir() {
			for _, c := range n.children {
				walk(c)
			}
			return
		}
		if !n.dirty {
			return
		}
		n.dirty = false
		if written(n.written) {
			n.synced = bytes.Clone(n.data)
			return
		}
		if n.synced == nil {
			n.data = bytes.Clone(CrashGarbage)
		} else {
			n.data = bytes.Clone(n.synced)
		}
		m.changed(n)
	}
	walk(m.root)
}

// Copy returns a copy of the whole disk as it is now, for Restore.
func (m *MemFS) Copy() *MemFS {
	m.mu.Lock()
	defer m.mu.Unlock()
	return &MemFS{root: m.root.copy()}
}

// Restore puts the disk back to a copy made earlier, as a snapshot of a
// virtual machine does. What changes afterwards still gets change times that
// nothing had before.
func (m *MemFS) Restore(from *MemFS) {
	from.mu.Lock()
	root := from.root.copy()
	from.mu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.root, m.unsynced = root, nil
	m.mounted++
}

func (n *memNode) copy() *memNode {
	c := *n
	c.data, c.synced = bytes.Clone(n.data), bytes.Clone(n.synced)
	if n.children != nil {
		c.children = maps.Clone(n.children)
		for name, child := range c.children {
			c.children[name] = child.copy()
		}
	}
	return &c
}
