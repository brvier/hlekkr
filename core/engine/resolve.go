package engine

import (
	"fmt"
	"path"
	"strings"
	"time"

	"hlekkr/core/brand"
	"hlekkr/core/fsys"
	"hlekkr/core/identity"
)

// Choices for ResolveConflict.
const (
	KeepOriginal = "original" // keep the file under its name, trash the copy
	KeepConflict = "conflict" // the copy replaces the file, which is trashed
	KeepBoth     = "both"     // keep both: the copy loses its conflict marker
)

// conflictSuffixLen is "<author, 7>-<YYYYMMDD-HHMMSS, 15>" after the marker.
const conflictSuffixLen = 7 + 1 + 15

// splitConflictName returns the original name of a conflict copy and the
// copy's name without the conflict marker.
func splitConflictName(name string) (original, plain string, err error) {
	dir, base := path.Split(name)
	i := strings.LastIndex(base, brand.ConflictMarker)
	if i <= 0 {
		return "", "", fmt.Errorf("%s is not a conflict copy", name)
	}
	rest := base[i+len(brand.ConflictMarker):]
	if len(rest) < conflictSuffixLen || rest[7] != '-' || rest[16] != '-' {
		return "", "", fmt.Errorf("%s is not a conflict copy", name)
	}
	original = dir + base[:i] + rest[conflictSuffixLen:]
	plain = dir + base[:i] + "." + rest
	return original, plain, nil
}

// ConflictOrigin returns the name of the file a conflict copy is a copy of.
func ConflictOrigin(name string) (string, bool) {
	original, _, err := splitConflictName(name)
	return original, err == nil
}

// ResolveConflict settles a conflict copy by the user's choice and returns
// the name kept. Nothing is deleted: a replaced or discarded file goes to the
// trash. The result is scanned and propagated like any local change.
func (f *Folder) ResolveConflict(name, keep string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !fsys.ValidName(name) || isReserved(name) || f.ignored(name) {
		return "", fmt.Errorf("invalid name %q", name)
	}
	original, plain, err := splitConflictName(name)
	if err != nil {
		return "", err
	}
	if err := f.checkRoot(); err != nil {
		return "", err
	}
	st, err := f.fs.Lstat(name)
	if err != nil {
		return "", fmt.Errorf("conflict copy %s: %w", name, err)
	}
	if st.IsDir() {
		return "", fmt.Errorf("%s is a directory", name)
	}
	stamp := f.now().UTC().Format("20060102-150405")
	var kept string
	switch keep {
	case KeepOriginal:
		err = f.moveToTrash(name, stamp)
		kept = original
	case KeepConflict:
		if ost, oerr := f.fs.Lstat(original); oerr == nil {
			if ost.IsDir() {
				return "", fmt.Errorf("%s is a directory", original)
			}
			if err := f.moveToTrash(original, stamp); err != nil {
				return "", err
			}
		} else if !fsys.IsNotExist(oerr) {
			return "", oerr
		}
		err = f.rename(name, original)
		kept = original
	case KeepBoth:
		if _, perr := f.fs.Lstat(plain); perr == nil {
			return "", fmt.Errorf("%s already exists", plain)
		}
		err = f.rename(name, plain)
		kept = plain
	default:
		return "", fmt.Errorf("unknown choice %q: %s, %s or %s", keep, KeepOriginal, KeepConflict, KeepBoth)
	}
	if err != nil {
		return "", err
	}
	f.requestRescan()
	f.event(EventConflictResolved, name, keep+": "+kept, 0)
	return kept, nil
}

func (f *Folder) rename(from, to string) error {
	if err := f.fs.Rename(from, to); err != nil {
		return err
	}
	if err := f.fs.SyncDir(parentOf(to)); err != nil {
		return err
	}
	if parentOf(from) != parentOf(to) {
		return f.fs.SyncDir(parentOf(from))
	}
	return nil
}

// ConflictInfo describes a conflict copy and the file it conflicts with, as
// the local index knows them. The authors are short device IDs as in
// conflict names (DeviceID.Short): the copy's comes from its name, since its
// index entry is by whichever device indexed the copy first.
type ConflictInfo struct {
	Name             string    `json:"name"`
	Original         string    `json:"original"`
	Size             int64     `json:"size"`
	Modified         time.Time `json:"modified"`
	Author           string    `json:"-"`
	OriginalExists   bool      `json:"originalExists"`
	OriginalSize     int64     `json:"originalSize,omitempty"`
	OriginalModified time.Time `json:"originalModified,omitzero"`
	OriginalAuthor   string    `json:"-"`
}

// Conflict describes a conflict copy for the user's choice.
func (f *Folder) Conflict(name string) (ConflictInfo, error) {
	original, _, err := splitConflictName(name)
	if err != nil {
		return ConflictInfo{}, err
	}
	ci := ConflictInfo{Name: name, Original: original}
	fi, err := f.db.Local(name)
	if err != nil {
		return ConflictInfo{}, err
	}
	if fi == nil || fi.Deleted {
		return ConflictInfo{}, fmt.Errorf("conflict copy %s: not in the index", name)
	}
	base := path.Base(name)
	i := strings.LastIndex(base, brand.ConflictMarker) + len(brand.ConflictMarker)
	ci.Size, ci.Modified, ci.Author = fi.Size, time.Unix(0, fi.ModifiedNs), base[i:i+7]
	if of, err := f.db.Local(original); err == nil && of != nil && !of.Deleted {
		ci.OriginalExists = true
		ci.OriginalSize, ci.OriginalModified = of.Size, time.Unix(0, of.ModifiedNs)
		if of.ModifiedBy != 0 {
			ci.OriginalAuthor = identity.ShortString(of.ModifiedBy)
		}
	}
	return ci, nil
}
