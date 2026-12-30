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
// with the paths that changed below its folder; gone is not 0 when the root
// itself went away, or was replaced.
//
//export watchEvents
func watchEvents(handle C.uintptr_t, n C.size_t, paths **C.char, gone C.int) {
	w := cgo.Handle(handle).Value().(*watcher)
	if gone != 0 {
		w.gone.Store(true)
		w.notify()
		return
	}
	for _, p := range unsafe.Slice(paths, int(n)) {
		if w.changed(C.GoString(p)) {
			w.notify()
			return
		}
	}
}
