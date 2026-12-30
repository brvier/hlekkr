package model

// Announcing reports whether connected devices still wait for a part of this
// device's index. Preparing it is work that no message shows: every file is
// read and sealed for an untrusted node, for minutes on a phone.
func (m *Model) Announcing() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, p := range m.peers {
		for folder, at := range p.sent {
			if f, ok := m.folders[folder]; ok && f.eng != nil && at.sent < f.eng.DB().Sequence() {
				return true
			}
		}
	}
	return false
}
