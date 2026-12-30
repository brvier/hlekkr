package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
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
	err = fmt.Errorf("%s is not a conflict copy", name)
	dir, base := path.Split(name)
	i := strings.LastIndex(base, brand.ConflictMarker)
	if i <= 0 {
		return "", "", err
	}
	rest := base[i+len(brand.ConflictMarker):]
	if len(rest) < conflictSuffixLen || rest[7] != '-' {
		return "", "", err
	}
	if _, terr := time.Parse(stampLayout, rest[8:conflictSuffixLen]); terr != nil {
		return "", "", err
	}
	ext := rest[conflictSuffixLen:]
	if strings.HasPrefix(ext, "-") {
		// Two copies of the same author and date: the second one's name
		// also has a digest and, further on, a number (conflictNameN).
		more, _, _ := strings.Cut(ext[1:], ".")
		digest, number, _ := strings.Cut(more, "-")
		if len(digest) != 8 || strings.Trim(digest, "0123456789abcdef") != "" || strings.Trim(number, "0123456789") != "" {
			return "", "", err
		}
		ext = ext[1+len(more):]
	}
	original = dir + base[:i] + ext
	plain = dir + base[:i] + "." + rest
	return original, plain, nil
}

// ConflictOrigin returns the name of the file a conflict copy is a copy of,
// as the name of the copy tells it (see conflictOrigin).
func ConflictOrigin(name string) (string, bool) {
	original, _, err := splitConflictName(name)
	return original, err == nil
}

// ResolveConflict settles a conflict copy by the user's choice and returns
// the name kept. Nothing is deleted: a replaced or discarded file goes to the
// trash. The result is scanned and propagated like any local change.
func (f *Folder) ResolveConflict(name, keep string) (string, error) {
	f.lockNow()
	defer f.mu.Unlock()
	if !fsys.ValidName(name) || isReserved(name) || f.ignored(name) {
		return "", fmt.Errorf("invalid name %q", name)
	}
	_, plain, err := splitConflictName(name)
	if err != nil {
		return "", err
	}
	if err := f.checkRoot(); err != nil {
		return "", err
	}
	if err := f.settleMoves(); err != nil {
		return "", err
	}
	original, err := f.conflictOrigin(name)
	if err != nil {
		return "", err
	}
	ds, err := f.diskState(name)
	if err != nil {
		return "", err
	}
	if !ds.exists {
		return "", fmt.Errorf("conflict copy %s: %w", name, fs.ErrNotExist)
	}
	if ds.st.IsDir() {
		return "", fmt.Errorf("%s is a directory", name)
	}
	ods, err := f.diskState(original)
	if err != nil {
		return "", err
	}
	if ods.exists && ods.st.IsDir() && keep != KeepBoth {
		return "", fmt.Errorf("%s is a directory", original)
	}
	p, err := f.newPuller(context.Background(), nil)
	if err != nil {
		return "", err
	}
	defer p.disk.release()
	kept := original
	switch keep {
	case KeepOriginal:
		err = p.asShown(name, ds)
	case KeepConflict:
		err = p.asShown(original, ods)
	case KeepBoth:
	default:
		return "", fmt.Errorf("unknown choice %q: %s, %s or %s", keep, KeepOriginal, KeepConflict, KeepBoth)
	}
	if err == nil {
		err = p.unlock(parentOf(name), writable)
	}
	switch {
	case err != nil:
	case keep == KeepBoth:
		kept = plain
		if err = p.place(name, plain); errors.Is(err, errDeferred) {
			err = fmt.Errorf("%s already exists", plain)
		}
	case keep == KeepConflict && !ods.exists:
		err = p.place(name, original)
	case keep == KeepConflict:
		var dst string
		if dst, err = f.trashPath(original, p.stamp); err == nil {
			err = p.choose(name, original, dst, ods)
		}
	case !ods.exists:
		// What the copy holds would then be in the trash only.
		err = fmt.Errorf("%s does not exist any more: keep the copy", original)
	default:
		err = p.trash(name, ds)
	}
	if err = cmp.Or(err, p.finish()); err != nil {
		if errors.Is(err, errDeferred) {
			err = justChanged(original)
		}
		return "", err
	}
	f.requestRescan()
	f.event(EventConflictResolved, name, keep+": "+kept, 0)
	return kept, nil
}

// asShown refuses a choice that takes away what name holds, ds, when that is
// not what the index has, and the user was shown (Conflict): they have saved
// something there since.
func (p *puller) asShown(name string, ds diskState) error {
	local, ctime, err := p.f.db.LocalCtime(name)
	if err != nil {
		return err
	}
	p.ctimes[name] = ctime
	if ds.exists && !p.matchesIndex(ds, local) {
		p.f.requestRescan()
		return justChanged(name)
	}
	return nil
}

func justChanged(name string) error {
	return fmt.Errorf("%s has just been changed: try again", name)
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
	original, err := f.conflictOrigin(name)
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
