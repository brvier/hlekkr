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
	peers := m.connected(f)
	m.mu.Unlock()
	m.configure(peers...)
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
	if p == nil || p.listed[folderID] == nil {
		return 0
	}
	return p.listed[folderID].limit()
}

// limit is the file size limit of a peer for a folder (0: none).
func (l *listing) limit() int64 { return int64(min(l.MaxFileSize, 1<<62)) }

// ExchangeLimit returns the size of the largest file exchanged with device d
// for this folder now, by its limit and by this device's (0: none).
func (m *Model) ExchangeLimit(folderID string, d identity.DeviceID) int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	limit := m.peerLimitLocked(d, folderID)
	if f := m.folders[folderID]; f != nil && f.limit > 0 && (limit == 0 || f.limit < limit) {
		limit = f.limit
	}
	return limit
}

// Allowed reports whether a file of this size may be exchanged with device
// d for this folder now.
func (m *Model) Allowed(folderID string, d identity.DeviceID, size int64) bool {
	limit := m.ExchangeLimit(folderID, d)
	return limit == 0 || size <= limit
}

// SourceFilter is the engine's filter of block sources for a folder.
func (m *Model) SourceFilter(folderID string) engine.SourceFilter {
	return func(d identity.DeviceID, size int64) bool { return m.Allowed(folderID, d, size) }
}

// VaultSourceFilter is the same for a folder kept as a vault on this
// untrusted node.
func (m *Model) VaultSourceFilter(folderID string) vault.SourceFilter {
	return func(d identity.DeviceID, size int64) bool { return m.Allowed(folderID, d, size) }
}

// Activity counts index messages and blocks exchanged with peers, and what the
// folders do of their own (engine.Folder.Activity); a background
// synchronization ends early once it stops moving.
func (m *Model) Activity() uint64 {
	n := m.activity.Load()
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, f := range m.folders {
		if f.eng != nil {
			n += f.eng.Activity()
		}
	}
	return n
}

// PeerFolderType returns the type a connected peer announced for a folder
// (FOLDER_TYPE_UNSPECIFIED if unknown).
func (m *Model) PeerFolderType(d identity.DeviceID, folderID string) pb.FolderType {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.peers[d]
	if p == nil || p.listed[folderID] == nil {
		return pb.FolderType_FOLDER_TYPE_UNSPECIFIED
	}
	return p.listed[folderID].Type
}
