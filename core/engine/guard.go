package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"time"

	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

// The guard against mass deletions (SPEC.md §8): beyond a number of files, or
// a share of the folder, deletions made elsewhere wait for the user. They are
// counted over an hour, not pull by pull: an index that arrives in parts, or
// a device that deletes little by little, empties a folder just as well. When
// they are too many, those of files that were moved (moved.go) count no more:
// nothing is lost.

// Errors of ConfirmDeletions.
var (
	// ErrNothingPending: no deletion waits for a confirmation.
	ErrNothingPending = errors.New("no deletion waits for a confirmation")
	// ErrMorePending: more deletions wait than the number confirmed.
	ErrMorePending = errors.New("more deletions wait than the number confirmed")
)

// deletionWindow is the time over which deletions are counted together.
const deletionWindow = time.Hour

// ConfirmDeletions allows the next pull to apply the deletions held back,
// and no more than those. count is the number the user was shown, 0 when it is
// not known: a confirmation is refused when nothing waits, or when more
// deletions wait now than what was shown.
func (f *Folder) ConfirmDeletions(count int) error {
	f.stMu.Lock()
	defer f.stMu.Unlock()
	switch {
	case f.pendingDeletions == 0:
		return ErrNothingPending
	case count > 0 && f.pendingDeletions > count:
		return ErrMorePending
	}
	f.confirmed = f.pendingDeletions
	return nil
}

// SetIndexPending gives the engine a way to know that the index of a
// connected device is still being received: the deletions known so far are
// then not all there are, and none is applied yet. nil: never.
func (f *Folder) SetIndexPending(fn func() bool) {
	if fn == nil {
		f.indexPending.Store(nil)
		return
	}
	f.indexPending.Store(&fn)
}

// allowDeletion is asked by the pull in progress right before it removes the
// live file or symlink called name. Only the deletions judged when it started
// go through: one that came since, whatever the need it was then, waits for
// the next pull, which judges it with the others. So does that of a file that
// was moved, if it is not here under its new name: it counts like any other
// from then on.
func (f *Folder) allowDeletion(name string) bool {
	if to := f.moved[name]; to != "" && !f.hasMoved(name, to) {
		f.notMoved[name] = true
		return false
	}
	return f.judged[name]
}

// deletionDone tells the guard that the file called name is gone, and returns
// what to record with its entry for the deletion to be counted
// (index.DeletedAt). That of a file that was moved is not, nor one the user
// has confirmed.
func (f *Folder) deletionDone(name string) int64 {
	if f.moved[name] != "" {
		return 0
	}
	f.stMu.Lock()
	defer f.stMu.Unlock()
	if f.confirmed > 0 {
		f.confirmed--
		return 0
	}
	return index.DeletedAt(f.now())
}

// heldDeletions is kept in the index while deletions wait for a confirmation.
// What was deleted within the hour before goes on counting with them: they
// would go through on their own once it is forgotten otherwise, or once the
// daemon has restarted.
type heldDeletions struct {
	Since int64 `json:"since"` // Unix nanoseconds
	// Files is how many the folder had, when their share is what holds the
	// deletions: files received since do not make it smaller.
	Files int `json:"files,omitempty"`
}

const heldMeta = "deletions-held"

// deletionGuard decides whether the pull that starts may apply deletions, and
// judges them all at once. needs are all the needs of the folder.
func (f *Folder) deletionGuard(needs []index.Need) (bool, error) {
	f.judged, f.moved = map[string]bool{}, nil
	var files []gone
	for _, n := range needs {
		if !n.Deletion {
			continue
		}
		f.judged[n.Name] = true
		local, err := f.db.Local(n.Name)
		if err != nil {
			return false, err
		}
		if local != nil && f.isLiveFile(local) {
			files = append(files, goneFile(local))
		}
	}
	maps.DeleteFunc(f.notMoved, func(name string, _ bool) bool { return !f.judged[name] })
	if len(f.judged) > 0 && f.indexOnItsWay() {
		f.judged = nil // how many there are is not known yet
		return false, nil
	}
	stored, err := f.db.Meta(heldMeta)
	if err != nil {
		return false, err
	}
	var held heldDeletions
	json.Unmarshal(stored, &held) // left empty when none is held yet
	waiting := len(files)
	share, massive, err := f.massive(waiting, 0, needs, held)
	if err == nil && massive {
		var m *moves
		if m, err = f.findMoves(files, needs); err == nil && len(m.to) > 0 {
			f.moved, waiting = m.to, waiting-len(m.to)
			share, massive, err = f.massive(waiting, m.here, needs, held)
		}
	}
	if err != nil {
		return false, err
	}
	confirmed := f.useConfirmation(waiting)
	if massive && !confirmed {
		if stored == nil {
			if stored, err = json.Marshal(heldDeletions{Since: f.now().UnixNano(), Files: share}); err != nil {
				return false, err
			}
			if err := f.db.SetMeta(heldMeta, stored); err != nil {
				return false, err
			}
		}
		f.judged = nil
		f.setPendingDeletions(waiting)
		return false, nil
	}
	if stored != nil {
		err := f.db.Update(func(tx *index.Tx) error {
			if confirmed {
				if err := tx.ForgetDeletions(); err != nil {
					return err
				}
			}
			return tx.SetMeta(heldMeta, nil)
		})
		if err != nil {
			return false, err
		}
	}
	f.setPendingDeletions(0)
	return true, nil
}

// useConfirmation reports whether the user has confirmed the deletions that
// wait. What they confirmed is worth for those only: it is forgotten once
// they are applied or not wanted any more, and as soon as there are others.
func (f *Folder) useConfirmation(waiting int) bool {
	f.stMu.Lock()
	defer f.stMu.Unlock()
	if waiting > f.confirmed {
		f.confirmed = 0
		return false
	}
	f.confirmed = waiting
	return waiting > 0
}

func (f *Folder) setPendingDeletions(n int) {
	f.stMu.Lock()
	changed := f.pendingDeletions != n
	f.pendingDeletions = n
	f.stMu.Unlock()
	if changed && n > 0 {
		f.event(EventMassDeletion, "", fmt.Sprintf("%d files would be deleted", n), n)
	}
}

// massive reports whether the deletions that wait are too many, with those
// already applied, to go through without a confirmation. twice is how many
// files are here under two names, the one that goes and their new one. files is
// the number of files the folder had before them, when it is their share that
// is too large.
func (f *Folder) massive(waiting, twice int, needs []index.Need, held heldDeletions) (files int, massive bool, err error) {
	if waiting == 0 {
		return 0, false, nil
	}
	start := f.now()
	if held.Since != 0 {
		start = time.Unix(0, held.Since)
	}
	applied, err := f.db.DeletionsSince(start.Add(-deletionWindow))
	if err != nil {
		return 0, false, err
	}
	total, ratio := applied+waiting, f.cfg.MassDeleteRatio
	if total > f.cfg.MassDeleteMax {
		return 0, true, nil
	}
	if ratio >= 1 {
		return 0, false, nil
	}
	// The files are counted no further than what makes a difference: the
	// index may be large.
	enough := max(int(float64(total)/ratio)+1-applied, waiting+1)
	left, err := f.countFiles(enough + twice)
	if err != nil {
		return 0, false, err
	}
	left -= twice
	if files = held.Files; files == 0 {
		files = left + applied
	}
	if total >= f.cfg.MassDeleteRatioMin && float64(total) > ratio*float64(files) {
		return files, true, nil
	}
	if left > waiting {
		return 0, false, nil
	}
	// No file would be left, unless this pull brings some: a folder whose
	// only file was renamed is not emptied.
	brings, err := f.bringsFile(needs)
	return 0, !brings, err
}

// isLiveFile reports whether fi is a file or a symlink that this folder holds
// and synchronizes.
func (f *Folder) isLiveFile(fi *pb.FileInfo) bool {
	return !fi.Deleted && fi.Type != pb.FileType_DIRECTORY && !(fi.Invalid && f.ignored(fi.Name))
}

// countFiles counts the files and symlinks of the folder, up to limit.
func (f *Folder) countFiles(limit int) (int, error) {
	n := 0
	enough := errors.New("enough")
	err := f.db.LocalAll(func(fi *pb.FileInfo) error {
		if f.isLiveFile(fi) {
			n++
		}
		if n >= limit {
			return enough
		}
		return nil
	})
	if errors.Is(err, enough) {
		err = nil
	}
	return n, err
}

// bringsFile reports whether one of the needs ends with a file or a symlink in
// the folder.
func (f *Folder) bringsFile(needs []index.Need) (bool, error) {
	for _, n := range needs {
		if n.Deletion {
			continue
		}
		local, err := f.db.Local(n.Name)
		if err != nil {
			return false, err
		}
		remotes, err := f.db.Remotes(n.Name)
		if err != nil {
			return false, err
		}
		d := f.decide(n.Name, local, remotes)
		if d.kind != decideNone && !d.winner.fi.Deleted && d.winner.fi.Type != pb.FileType_DIRECTORY {
			return true, nil
		}
	}
	return false, nil
}
