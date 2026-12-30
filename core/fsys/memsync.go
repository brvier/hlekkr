package fsys

import (
	"errors"
	"io/fs"
)

// Space is not told: memory has no limit here.
func (m *MemFS) Space() (free, total int64, err error) { return 0, 0, errors.ErrUnsupported }

// SyncFile counts as an operation: a crash may come before it, as before a
// File.Sync.
func (m *MemFS) SyncFile(name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	n, err := m.lookup(name, false)
	if err != nil {
		return err
	}
	if n.mode&fs.ModeSymlink != 0 {
		return &fs.PathError{Op: "sync", Path: name, Err: ErrInvalidName}
	}
	m.mutate()
	n.reached()
	m.commit(n)
	return nil
}

func (m *MemFS) SyncAll() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.mutate()
	var walk func(n *memNode)
	walk = func(n *memNode) {
		n.reached()
		for _, c := range n.children {
			walk(c)
		}
	}
	walk(m.root)
	m.unsynced = nil
	return nil
}

// WriteError finds nothing: memory refuses no write.
func (m *MemFS) WriteError(name string) error {
	_, err := m.Lstat(name)
	return err
}

// reached marks the content of n as being on the disk.
func (n *memNode) reached() {
	if n.dirty {
		n.synced, n.dirty = append([]byte{}, n.data...), false
	}
}
