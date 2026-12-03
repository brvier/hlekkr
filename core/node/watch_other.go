//go:build !linux

package node

import "errors"

type watcher struct{}

var errWatchLimit = errors.New("no file change notification on this platform")

func startWatcher(root string, notify func(), onErr func(error)) (*watcher, error) {
	return nil, errors.New("file change notification not supported on this platform")
}

func (w *watcher) Close() error { return nil }
