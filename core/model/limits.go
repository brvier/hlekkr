package model

import (
	"hlekkr/core/engine"
	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
	"hlekkr/core/vault"
)

// File size limits (SPEC.md §10): a phone on mobile data exchanges files
// only up to a size per folder. Its own limit holds back what it pulls and
// serves, and is sent in its cluster configurations (max_file_size): peers
// do not request larger files from it and count it as absent for them.

// SetSizeLimit sets this device's file size limit for a folder (0: none).
// Peers learn it from a new cluster configuration; a lifted or raised
// limit lets held files through at once.
func (m *Model) SetSizeLimit(folderID string, limit int64) {
	m.mu.Lock()
	f := m.folders[folderID]
	if f == nil || f.limit == limit {
		m.mu.Unlock()
		return
	}
	relaxed := limit == 0 || (f.limit != 0 && limit > f.limit)
	f.limit = limit
	var conns []PeerConn
	for _, d := range f.spec.Devices {
		if p, ok := m.peers[d]; ok {
			conns = append(conns, p.conn)
		}
	}
	m.mu.Unlock()
	for _, c := range conns {
		m.sendClusterConfig(c)
	}
	if relaxed {
		m.hooks.FolderNeedsPull(folderID)
	}
}

// SizeLimit returns this device's file size limit for a folder (0: none).
func (m *Model) SizeLimit(folderID string) int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	if f := m.folders[folderID]; f != nil {
		return f.limit
	}
	return 0
}

// PeerSizeLimit returns the file size limit a connected peer announced for
// a folder (0: none, or not connected).
func (m *Model) PeerSizeLimit(d identity.DeviceID, folderID string) int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.peerLimitLocked(d, folderID)
}

func (m *Model) peerLimitLocked(d identity.DeviceID, folderID string) int64 {
	p := m.peers[d]
	if p == nil || p.lastCC == nil {
		return 0
	}
	for _, cf := range p.lastCC.Folders {
		if cf.Id == folderID {
			return int64(min(cf.MaxFileSize, 1<<62))
		}
	}
	return 0
}

// allowedLocked reports whether a file of this size may be exchanged with
// device d now: within this device's limit and within d's.
func (m *Model) allowedLocked(f *folder, d identity.DeviceID, size int64) bool {
	if f.limit > 0 && size > f.limit {
		return false
	}
	pl := m.peerLimitLocked(d, f.spec.Engine.ID)
	return pl == 0 || size <= pl
}

// Allowed reports whether a file of this size may be exchanged with device
// d for this folder now.
func (m *Model) Allowed(folderID string, d identity.DeviceID, size int64) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	f := m.folders[folderID]
	return f == nil || m.allowedLocked(f, d, size)
}

// SourceFilter is the engine's filter of block sources for a folder.
func (m *Model) SourceFilter(folderID string) engine.SourceFilter {
	return func(d identity.DeviceID, size int64) bool { return m.Allowed(folderID, d, size) }
}

// VaultSourceFilter is the same for a folder kept as a vault on this
// untrusted node; sizes are those of the encrypted blocks, a little larger
// than the file.
func (m *Model) VaultSourceFilter(folderID string) vault.SourceFilter {
	return func(d identity.DeviceID, size int64) bool { return m.Allowed(folderID, d, size) }
}

// Activity counts index messages and blocks exchanged with peers; a
// background synchronization ends early once it stops moving.
func (m *Model) Activity() uint64 { return m.activity.Load() }

// PeerFolderType returns the type a connected peer announced for a folder
// (FOLDER_TYPE_UNSPECIFIED if unknown).
func (m *Model) PeerFolderType(d identity.DeviceID, folderID string) pb.FolderType {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.peers[d]
	if p == nil || p.lastCC == nil {
		return pb.FolderType_FOLDER_TYPE_UNSPECIFIED
	}
	for _, cf := range p.lastCC.Folders {
		if cf.Id == folderID {
			return cf.Type
		}
	}
	return pb.FolderType_FOLDER_TYPE_UNSPECIFIED
}
