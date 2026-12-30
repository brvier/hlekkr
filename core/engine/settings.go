package engine

import (
	"encoding/json"
	"slices"

	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

// settingsMeta keeps the settings the needs were computed with.
const settingsMeta = "settings"

type needSettings struct {
	Type    string   `json:"type"`
	Ignores []string `json:"ignores"`
}

// followSettings has the needs that depend on the type of the folder and on
// its exclusion patterns computed again when those are not the ones they were
// computed with.
func (f *Folder) followSettings() error {
	now := needSettings{Type: f.cfg.Type.String(), Ignores: f.cfg.Ignores}
	stored, err := f.db.Meta(settingsMeta)
	if err != nil {
		return err
	}
	var old needSettings
	var flagged []string
	mark := func(*index.Tx) error { return nil }
	switch {
	case json.Unmarshal(stored, &old) != nil:
		// The index is new, or an earlier version made it: that one excluded
		// less, and recomputed nothing when a pattern changed. In a folder
		// that only receives, it took for changes files that are what the
		// others have but for their date or their permissions.
		mark = (*index.Tx).MarkUnsettledDirty
		if f.cfg.Type == ReceiveOnly {
			if err := f.db.LocalAll(func(fi *pb.FileInfo) error {
				if fi.Invalid {
					flagged = append(flagged, fi.Name)
				}
				return nil
			}); err != nil {
				return err
			}
		}
	case old.Type != now.Type:
		mark = (*index.Tx).MarkAllDirty
	case slices.Equal(old.Ignores, now.Ignores):
		return nil
	default:
		if err := f.exclusionsChanged(old.Ignores); err != nil {
			return err
		}
	}
	value, err := json.Marshal(now)
	if err != nil {
		return err
	}
	return f.db.Update(func(tx *index.Tx) error {
		if err := mark(tx); err != nil {
			return err
		}
		for _, name := range flagged {
			if err := tx.MarkDirty(name); err != nil {
				return err
			}
		}
		return tx.SetMeta(settingsMeta, value)
	})
}

// exclusionsChanged marks the names that are excluded now and were not, or
// the other way round. They are marked a page at a time: done again if it is
// cut short, the new settings being recorded after it.
func (f *Folder) exclusionsChanged(before []string) error {
	old, _ := parsePatterns(before)
	const page = 1000
	for after := ""; ; {
		names, err := f.db.RemoteNames(after, page)
		if err != nil {
			return err
		}
		if len(names) == 0 {
			return nil
		}
		after = names[len(names)-1]
		names = slices.DeleteFunc(names, func(name string) bool {
			return old.cover(name) == f.excludes.cover(name)
		})
		if len(names) == 0 {
			continue
		}
		err = f.db.Update(func(tx *index.Tx) error {
			for _, name := range names {
				if err := tx.MarkDirty(name); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
}
