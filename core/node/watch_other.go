//go:build !linux && !(darwin && cgo)

package node

// watcher is absent here: the periodic rescan alone sees the changes. A
// macOS build without cgo is in that case (watch_darwin.go needs it).
type watcher struct{}

func startWatcher(root string, excluded func(name string) bool, notify func()) (*watcher, error) {
	return nil, errWatchUnsupported
}

func (w *watcher) lost() bool                        { return false }
func (w *watcher) complete() (added bool, err error) { return false, nil }
func (w *watcher) Close()                            {}
