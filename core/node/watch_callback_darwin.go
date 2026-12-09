//go:build darwin && cgo

package node

// The exported function is alone in its file: cgo copies the C code above
// the import of a file that exports into two C files, where the definitions
// of watch_darwin.go would be there twice.

/*
#include <stddef.h>
#include <stdint.h>
*/
import "C"

import (
	"runtime/cgo"
	"unsafe"
)

// watchEvents is called by FSEvents, on a thread of the watcher's queue,
// with the paths that changed below its folder.
//
//export watchEvents
func watchEvents(handle C.uintptr_t, n C.size_t, paths **C.char) {
	w := cgo.Handle(handle).Value().(*watcher)
	for _, p := range unsafe.Slice(paths, int(n)) {
		if w.changed(C.GoString(p)) {
			w.notify()
			return
		}
	}
}
