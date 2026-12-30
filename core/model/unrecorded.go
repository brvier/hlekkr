package model

import "fmt"

// notRecorded stops taking a peer's updates of a folder after one, covering s,
// that could not be recorded here, or after another change that its index
// leads to (a full disk, a damaged database). Those that follow would hide the
// gap. The session goes on, for the other folders and for what the peer asks
// here; the host asks for the rest later (ReceiveAgain).
func (m *Model) notRecorded(p *peer, f *folder, s span, err error) {
	id := f.spec.Engine.ID
	m.mu.Lock()
	// The database of a folder stopped meanwhile is closed. Once started
	// again, the folder resumes from what is recorded.
	stopped := m.folders[id] != f
	if !stopped {
		p.unrecorded[id] = err
		p.follows(id, s, false)
	}
	m.mu.Unlock()
	if stopped {
		return
	}
	m.log.Warn("index update not recorded", "folder", id, "device", p.conn.DeviceID().Short(), "err", err)
	m.hooks.FolderNeedsPull(id)
}

// ReceiveError is why what the connected devices announce for a folder is not
// recorded, nil when it is.
func (m *Model) ReceiveError(folder string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	f := m.folders[folder]
	if f == nil || f.held {
		return nil
	}
	for _, d := range f.spec.Devices {
		if p := m.peers[d]; p != nil && p.unrecorded[folder] != nil {
			return fmt.Errorf("what the other devices announce cannot be recorded: %w", p.unrecorded[folder])
		}
	}
	return nil
}

// ReceiveAgain asks the connected devices again for the updates of a folder's
// index that could not be recorded.
func (m *Model) ReceiveAgain(folder string) {
	var again []*peer
	m.mu.Lock()
	for _, p := range m.peers {
		if p.unrecorded[folder] != nil {
			delete(p.unrecorded, folder)
			again = append(again, p)
		}
	}
	m.mu.Unlock()
	for _, p := range again {
		m.follow(p, folder) // what failed may be what a configuration led to
		m.mu.Lock()
		failed := p.unrecorded[folder] != nil
		m.mu.Unlock()
		if !failed {
			m.askIndex(p, folder)
		}
	}
}
