package node

import (
	"bytes"
	"time"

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

// taker is a device that takes the changes made here.
type taker struct {
	id identity.DeviceID
	// receiveOnly: it keeps those it makes to itself.
	receiveOnly bool
}

// takes reports whether the device takes a local file, by what it said of it:
// not if it has it, nor if it replaced or deleted it since, nor if it excludes
// it. One that changed it in a receive-only folder keeps that until this
// device changes the file again.
func (t taker) takes(e index.LocalRemotes) bool {
	for _, r := range e.Remotes {
		if r.Device != t.id {
			continue
		}
		theirs := r.File
		c := index.Compare(theirs.Version, e.Local.Version)
		switch {
		case c == index.Greater:
			return false
		case theirs.Invalid && theirs.Deleted && len(theirs.GetVersion().GetCounters()) == 0:
			return true // it has nothing there, and does not exclude it any more
		case theirs.Invalid:
			return t.receiveOnly && c != index.Equal
		case c == index.Equal:
			return !holds(e.Local, theirs)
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

// devicesOf lists the known devices a folder is shared with.
func (n *Node) devicesOf(r *runner) (out []model.Device) {
	for _, s := range r.cfg.Devices {
		if d, ok := n.deviceByString(s); ok {
			out = append(out, d)
		}
	}
	return out
}

// folderDevices maps the devices that keep copies of a folder to their trust:
// those it is shared with, but the ones that no longer have it, or have it in
// a form that nothing is exchanged with.
func (n *Node) folderDevices(r *runner) map[identity.DeviceID]model.Trust {
	out := map[identity.DeviceID]model.Trust{}
	for _, d := range n.devicesOf(r) {
		if n.share(r, d.ID).Keeps() {
			out[d.ID] = d.Trust
		}
	}
	return out
}

// share returns what a device last said of a folder.
func (n *Node) share(r *runner, d identity.DeviceID) model.Share {
	s, err := n.model.Share(r.cfg.ID, d)
	if err != nil {
		n.log.Warn("what a device said of a folder", "folder", r.cfg.ID, "device", d.Short(), "err", err)
	}
	return s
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
	return r.eachLocal(after, func(e index.LocalRemotes) bool {
		fc, ok := copiesOf(e, devices)
		return !ok || fn(fc)
	})
}

// eachLocal calls fn for every entry of the index, in name order, starting
// after `after`; fn returns false to stop.
func (r *runner) eachLocal(after string, fn func(index.LocalRemotes) bool) error {
	for more := true; more; {
		if err := r.interrupted(r.ctx.Err()); err != nil {
			return err
		}
		var page []index.LocalRemotes
		var err error
		if page, more, err = r.db.LocalPage(after, filesPageMax); err != nil {
			return r.interrupted(err)
		}
		for _, e := range page {
			after = e.Local.Name
			if !r.eng.Excluded(after) && !fn(e) {
				return nil
			}
		}
	}
	return nil
}

// FolderFiles lists up to limit files of a folder after `after`, in name
// order, with their copies.
func (n *Node) FolderFiles(folder, after string, limit int) (FilesPage, error) {
	return n.ListFiles(folder, FilesQuery{After: after, Limit: limit})
}

// FolderBackup counts where a folder's files are kept.
func (n *Node) FolderBackup(folder string) (BackupSummary, error) {
	r, err := n.runner(folder)
	if err != nil {
		return BackupSummary{}, err
	}
	if r.db == nil {
		return BackupSummary{}, errVault
	}
	s, err := r.spreadNow()
	if err != nil {
		return BackupSummary{}, err
	}
	return s.BackupSummary, nil
}

func (s *BackupSummary) add(fc FileCopies) {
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
}
