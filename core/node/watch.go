package node

import (
	"errors"
	"path/filepath"
)

// A watcher (watch_linux.go, watch_darwin.go) reports that something changed
// below a folder's root, through:
//
//	startWatcher(root, excluded, notify)  watches what the path root leads to
//	lost()      the root it watches is gone, or it reports nothing any more:
//	            another one has to be started
//	complete()  watches the directories that were missed, and tells whether
//	            there were some and why some are still not watched
//	Close()     notify is not called once it has returned
//
// notify is also called when the watcher becomes lost or incomplete, as when a
// disk is mounted or unmounted somewhere below the root. Any event only
// triggers a scan of the folder: the scan decides what changed. excluded tells
// the names of the folder that are not synchronized: what happens to them is
// not notified, as a log may be written all day. Both are called from any
// goroutine.

// errWatchUnsupported means that this build cannot be told of changes: the
// periodic rescan alone sees them.
var errWatchUnsupported = errors.New("file change notification not supported on this platform")

// passedOver tells whether a change of p is not worth a scan of the folder at
// root: p is excluded there, like the reserved directory where the daemon
// itself writes. The root never is, nor a path that is not below it as it is
// written, the system naming it in another way: a scan too many costs less
// than a change missed.
func passedOver(root, p string, excluded func(name string) bool) bool {
	rel, err := filepath.Rel(root, p)
	return err == nil && rel != "." && filepath.IsLocal(rel) && excluded(filepath.ToSlash(rel))
}
