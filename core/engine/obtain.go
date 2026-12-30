package engine

import (
	"slices"

	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
)

const needPage = 100

// Obtainable reports whether one of devices, those the folder is exchanged
// with now, has something the folder needs and may give it. What only the
// others have waits for them, whatever happens here. Not counted: the names
// of aside, and the deletions, which need nobody.
func (f *Folder) Obtainable(devices []identity.DeviceID, aside map[string]bool) (bool, error) {
	for after := ""; ; {
		page, err := f.db.NeedPage(devices, after, needPage)
		if err != nil || len(page) == 0 {
			return false, err
		}
		for _, n := range page {
			if !aside[n.Name] && f.obtainable(f.decide(n.Name, n.Local, n.Remotes), devices) {
				return true, nil
			}
		}
		after = page[len(page)-1].Name
	}
}

// obtainable reports whether d can be applied with what devices give: the
// version kept and, for a conflict, those that get a copy (resolveConflict).
func (f *Folder) obtainable(d decision, devices []identity.DeviceID) bool {
	if d.kind == decideNone || d.kind == decideDeleted {
		return false
	}
	for _, c := range append([]candidate{d.winner}, d.losers...) {
		if c.local || c.fi.Deleted || c.fi.Type != pb.FileType_FILE || c.fi.Size == 0 ||
			d.local != nil && sameContent(d.local, c.fi) {
			continue // its content is here, or there is none
		}
		if !slices.ContainsFunc(f.allowedSources(c.devices, c.fi.Size), func(dev identity.DeviceID) bool {
			return slices.Contains(devices, dev)
		}) {
			return false
		}
	}
	return true
}
