package engine

import (
	"slices"
	"strings"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/identity"
	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

// keepDirectory settles a directory that is to go, deleted elsewhere or
// replaced there by a file or a link, and that still holds something once
// everything deleted in it is gone. If the devices where it is gone knew
// nothing of that, the directory stays, under a version of its own, as it
// wins a conflict (wins), and what should replace it becomes a conflict copy.
// Whoever deleted it makes it again to receive what it holds, but may be gone
// for ever; whoever has a file there has nowhere to put it. why, the reason
// the directory could not go, is returned in any other case.
//
// A receive-only folder says nothing of its own. A directory the others
// deleted stays there as a change of that folder, as if it had been made
// after they did; what the others have in its place is not given up for it.
func (p *puller) keepDirectory(name string, why error) error {
	f := p.f
	local, err := f.db.Local(name)
	if err != nil {
		return err
	}
	remotes, err := f.db.Remotes(name)
	if err != nil {
		return err
	}
	d := f.decide(name, local, remotes)
	g := d.winner
	if local == nil || local.Deleted || local.Type != pb.FileType_DIRECTORY || d.kind == decideNone ||
		g.local || !g.fi.Deleted && (g.fi.Type == pb.FileType_DIRECTORY || f.cfg.Type == ReceiveOnly) {
		return why
	}
	switch used, err := f.inUse(name, g.devices); {
	case err != nil:
		return err
	case !used && f.rescanRequested():
		return errDeferred // what this pull has put in it is not in the index yet
	case !used:
		return why
	}
	var place copyPlace
	if !g.fi.Deleted {
		if place, err = p.conflictCopy(name, g.fi, local); err != nil {
			return err
		}
		if place.name != "" {
			if err := p.materialize(place, g.fi, g.devices); err != nil {
				return err
			}
		}
	}
	rec := proto.Clone(local).(*pb.FileInfo)
	rec.ModifiedBy = f.short
	// It comes after what took its place, as if its user had put it back: the
	// others would otherwise go on replacing it, where two devices keep it.
	rec.Ancestors = ancestorsAfter(g.fi, rec)
	if f.cfg.Type == ReceiveOnly {
		rec.Version, rec.Invalid = index.Clone(g.fi.Version), true
	} else {
		rec.Version = f.nextVersion(index.Merge(local.Version, g.fi.Version, d.merged))
	}
	p.commit(rec)
	p.announceCopy(place.name, name)
	if place.there != "" {
		return p.keepCopy(place.there)
	}
	return nil
}

// inUse reports whether dir holds an entry that stays and that the given
// devices, where dir is no directory any more, did not have when it went.
func (f *Folder) inUse(dir string, devices []identity.DeviceID) (bool, error) {
	for after := dir + "/"; ; {
		page, more, err := f.db.LocalAfter(after, scanPage)
		if err != nil {
			return false, err
		}
		for _, e := range page {
			if !strings.HasPrefix(e.Info.Name, dir+"/") {
				return false, nil
			}
			if e.Info.Deleted || f.unsent(e.Info) || f.ignored(e.Info.Name) {
				continue
			}
			if e.Info.Invalid {
				return true, nil // a change of a receive-only folder
			}
			remotes, err := f.db.Remotes(e.Info.Name)
			if err != nil {
				return false, err
			}
			if d := f.decide(e.Info.Name, e.Info, remotes); d.kind != decideNone && d.winner.fi.Deleted {
				continue
			}
			if !goesNext(e.Info, remotes, devices) {
				return true, nil
			}
		}
		if !more {
			return false, nil
		}
		after = page[len(page)-1].Info.Name
	}
}

// goesNext reports whether one of devices still announces what local holds,
// or a version that local does not come after: it had it in the directory that
// is gone there, and is about to say that it is gone too. An untrusted node
// is about to say nothing: it has entries, not directories.
func goesNext(local *pb.FileInfo, remotes []index.RemoteEntry, devices []identity.DeviceID) bool {
	return slices.ContainsFunc(remotes, func(r index.RemoteEntry) bool {
		return !r.File.Deleted && !r.File.Invalid && !r.Sealed && slices.Contains(devices, r.Device) &&
			(sameContent(r.File, local) || index.Compare(r.File.Version, local.Version) != index.Lesser)
	})
}
