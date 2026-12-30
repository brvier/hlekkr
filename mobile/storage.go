package mobile

import (
	"hlekkr/core/engine"
)

// StorageAccess tells whether Android shows this app every file a path
// holds. Without the all-files access, shared storage lists only the files
// the app wrote itself, and says nothing of the others: they would pass for
// deleted. It is asked each time the core is about to use a folder.
type StorageAccess interface {
	Granted(path string) bool
}

// CheckStorage looks again at the folders whose access is no longer what
// they last found: the app calls it when it comes back to the foreground,
// maybe from Android's settings.
func (c *Core) CheckStorage() {
	if c.access == nil {
		return
	}
	for _, f := range c.n.Folders() {
		withdrawn := f.State == engine.StateError && f.Error == engine.ErrNoAccess.Error()
		if !f.Paused && c.access.Granted(f.Path) == withdrawn {
			c.n.Rescan(f.ID)
		}
	}
}
