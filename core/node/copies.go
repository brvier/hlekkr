package node

import (
	"bytes"
	"slices"
	"time"

	"hlekkr/core/engine"
	"hlekkr/core/identity"
	"hlekkr/core/index"
	"hlekkr/core/model"
	"hlekkr/core/protocol/pb"
)

// FileCopies is a local file with the devices of its folder that hold the
// same content (SPEC.md §10: « sauvegardée sur N appareils »), trusted
// devices and untrusted nodes apart.
type FileCopies struct {
	Name      string    `json:"name"`
	Size      int64     `json:"size"`
	Modified  time.Time `json:"modified"`
	Trusted   []string  `json:"trusted"`
	Untrusted []string  `json:"untrusted"`
}

// FilesPage is one page of a folder's files; Next, when set, is the
// "after" of the following page.
type FilesPage struct {
	Files []FileCopies `json:"files"`
	Next  string       `json:"next,omitempty"`
}

// BackupSummary counts a folder's files by where they are kept besides
// here: on at least one trusted device, on untrusted nodes only, nowhere.
type BackupSummary struct {
	Files        int   `json:"files"`
	Bytes        int64 `json:"bytes"`
	OnTrusted    int   `json:"onTrusted"`
	OnNodesOnly  int   `json:"onNodesOnly"`
	Nowhere      int   `json:"nowhere"`
	NowhereBytes int64 `json:"nowhereBytes"`
}

const (
	filesPageDefault = 200
	filesPageMax     = 1000
)

// holds reports whether a remote entry keeps the content of a local one:
// not deleted, same or later version, same content. Equal versions with
// different contents are concurrent (docs/DECISIONS.md D8), so the content
// is always compared.
func holds(local, remote *pb.FileInfo) bool {
	if remote.Deleted || remote.Invalid || remote.Type != local.Type {
		return false
	}
	if c := index.Compare(remote.Version, local.Version); c != index.Equal && c != index.Greater {
		return false
	}
	if local.Type == pb.FileType_SYMLINK {
		return remote.SymlinkTarget == local.SymlinkTarget
	}
	if len(local.Blocks) != len(remote.Blocks) || local.Size != remote.Size {
		return false
	}
	for i, b := range local.Blocks {
		if !bytes.Equal(b.Hash, remote.Blocks[i].Hash) {
			return false
		}
	}
	return true
}

// copiesOf builds the copies of a live local file among the folder's
// devices; ok is false for directories and deletions.
func copiesOf(e index.LocalRemotes, devices map[identity.DeviceID]model.Trust) (FileCopies, bool) {
	l := e.Local
	if l.Deleted || l.Type == pb.FileType_DIRECTORY {
		return FileCopies{}, false
	}
	fc := FileCopies{Name: l.Name, Size: l.Size, Modified: time.Unix(0, l.ModifiedNs),
		Trusted: []string{}, Untrusted: []string{}}
	for _, r := range e.Remotes {
		trust, ok := devices[r.Device]
		if !ok || !holds(l, r.File) {
			continue
		}
		if trust == model.Trusted {
			fc.Trusted = append(fc.Trusted, r.Device.String())
		} else {
			fc.Untrusted = append(fc.Untrusted, r.Device.String())
		}
	}
	return fc, true
}

// folderDevices maps the devices a folder is shared with to their trust.
func (n *Node) folderDevices(r *runner) map[identity.DeviceID]model.Trust {
	out := map[identity.DeviceID]model.Trust{}
	for _, s := range r.cfg.Devices {
		id, err := identity.ParseDeviceID(s)
		if err != nil {
			continue
		}
		if d, ok := n.model.Device(id); ok {
			out[id] = d.Trust
		}
	}
	return out
}

// eachCopies calls fn for every live local file of a folder, in name order,
// starting after `after`; fn returns false to stop.
func (n *Node) eachCopies(folder, after string, fn func(FileCopies) bool) error {
	r, err := n.runner(folder)
	if err != nil {
		return err
	}
	if r.db == nil {
		return errVault
	}
	devices := n.folderDevices(r)
	for {
		page, err := r.db.LocalPage(after, filesPageMax)
		if err != nil {
			return err
		}
		for _, e := range page {
			if fc, ok := copiesOf(e, devices); ok && !fn(fc) {
				return nil
			}
		}
		if len(page) < filesPageMax {
			return nil
		}
		after = page[len(page)-1].Local.Name
	}
}

// FolderFiles lists up to limit files of a folder after `after`, with
// their copies.
func (n *Node) FolderFiles(folder, after string, limit int) (FilesPage, error) {
	if limit <= 0 {
		limit = filesPageDefault
	}
	limit = min(limit, filesPageMax)
	out := FilesPage{Files: []FileCopies{}}
	err := n.eachCopies(folder, after, func(fc FileCopies) bool {
		if len(out.Files) == limit {
			out.Next = out.Files[limit-1].Name
			return false
		}
		out.Files = append(out.Files, fc)
		return true
	})
	return out, err
}

// FolderBackup counts where a folder's files are kept.
func (n *Node) FolderBackup(folder string) (BackupSummary, error) {
	var s BackupSummary
	err := n.eachCopies(folder, "", func(fc FileCopies) bool {
		s.Files++
		s.Bytes += fc.Size
		switch {
		case len(fc.Trusted) > 0:
			s.OnTrusted++
		case len(fc.Untrusted) > 0:
			s.OnNodesOnly++
		default:
			s.Nowhere++
			s.NowhereBytes += fc.Size
		}
		return true
	})
	return s, err
}

// Exchanged reports whether every folder exchanged now is settled with the
// devices connected right now: nothing being scanned or pulled, nothing to
// receive from them, and each of them holds every local file. Phones use it
// to end a background synchronization (SPEC.md §10). The reason says what
// is still going on.
func (n *Node) Exchanged() (bool, string) {
	for _, id := range n.folderIDs() {
		r, err := n.runner(id)
		if err != nil || r.db == nil || r.cfg.Paused || n.model.Held(id) {
			continue
		}
		peers := n.model.SharingPeers(id)
		if len(peers) == 0 {
			continue
		}
		st, err := r.eng.Status()
		if err != nil {
			return false, id + ": " + err.Error()
		}
		// "syncing" also covers items only absent devices have: what is
		// pulled from connected ones is checked just below.
		if st.State == engine.StateScanning {
			return false, id + ": " + string(st.State)
		}
		needed, err := r.db.NeededFrom(peers)
		if err != nil {
			return false, id + ": " + err.Error()
		}
		for _, e := range needed {
			for _, rm := range e.Remotes {
				if e.Local == nil {
					return false, id + ": items to receive"
				}
				if c := index.Compare(rm.File.Version, e.Local.Version); c == index.Greater || c == index.Concurrent {
					return false, id + ": items to receive"
				}
			}
		}
		lacking := ""
		err = n.eachCopies(id, "", func(fc FileCopies) bool {
			for _, p := range peers {
				if !slices.Contains(fc.Trusted, p.String()) && !slices.Contains(fc.Untrusted, p.String()) {
					lacking = fc.Name
					return false
				}
			}
			return true
		})
		if err != nil {
			return false, id + ": " + err.Error()
		}
		if lacking != "" {
			return false, id + ": not yet on every connected device (" + lacking + ")"
		}
	}
	return true, ""
}
