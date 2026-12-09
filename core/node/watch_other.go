//go:build !linux && !(darwin && cgo)

package node

import "errors"

// watcher is absent here: the periodic rescan alone sees the changes. A
// macOS build without cgo is in that case (watch_darwin.go needs it).
type watcher struct{}

func startWatcher(root string, notify func(), onErr func(error)) (*watcher, error) {
	return nil, errors.New("file change notification not supported on this platform")
}

func (w *watcher) Close() error { return nil }
