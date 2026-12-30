//go:build darwin && cgo

package node

/*
#cgo LDFLAGS: -framework CoreServices -framework CoreFoundation
#include <CoreServices/CoreServices.h>
#include <dispatch/dispatch.h>
#include <fcntl.h>
#include <stdint.h>
#include <stdlib.h>
#include <string.h>
#include <sys/param.h>
#include <unistd.h>

// Written in Go (watch_callback_darwin.go).
extern void watchEvents(uintptr_t handle, size_t n, char **paths, int gone);

typedef struct {
	FSEventStreamRef stream;
	dispatch_queue_t queue;
} fsWatch;

static void fsCallback(ConstFSEventStreamRef stream, void *info, size_t n, void *paths,
		const FSEventStreamEventFlags flags[], const FSEventStreamEventId ids[]) {
	int gone = 0;
	for (size_t i = 0; i < n; i++) {
		// The root, or a directory above it, was removed, moved or replaced.
		if (flags[i] & kFSEventStreamEventFlagRootChanged) {
			gone = 1;
		}
	}
	watchEvents((uintptr_t)info, n, (char **)paths, gone);
}

// fsCanonical returns the path the system itself gives to root: links
// followed, letters in the case of the disk. Events carry paths in that
// form. The result is to be freed; NULL if root cannot be opened.
static char *fsCanonical(const char *root) {
	char buf[MAXPATHLEN];
	int fd = open(root, O_EVTONLY);
	if (fd < 0) {
		return NULL;
	}
	int r = fcntl(fd, F_GETPATH, buf);
	close(fd);
	return r == -1 ? NULL : strdup(buf);
}

// fsStart reports what changes below root, from now on, to the Go watcher
// behind handle. It returns the watch as a plain pointer, so that no type
// of the system crosses to Go; NULL: the stream could not be made or started.
static void *fsStart(const char *root, uintptr_t handle, double latency) {
	CFStringRef path = CFStringCreateWithCString(NULL, root, kCFStringEncodingUTF8);
	if (path == NULL) {
		return NULL;
	}
	CFArrayRef paths = CFArrayCreate(NULL, (const void **)&path, 1, &kCFTypeArrayCallBacks);
	CFRelease(path);
	if (paths == NULL) {
		return NULL;
	}
	fsWatch *w = calloc(1, sizeof(fsWatch));
	if (w == NULL) {
		CFRelease(paths);
		return NULL;
	}
	FSEventStreamContext context = {0, (void *)handle, NULL, NULL, NULL};
	w->stream = FSEventStreamCreate(NULL, fsCallback, &context, paths, kFSEventStreamEventIdSinceNow, latency,
		kFSEventStreamCreateFlagFileEvents | kFSEventStreamCreateFlagNoDefer | kFSEventStreamCreateFlagWatchRoot);
	CFRelease(paths);
	if (w->stream == NULL) {
		free(w);
		return NULL;
	}
	w->queue = dispatch_queue_create("watch", DISPATCH_QUEUE_SERIAL);
	FSEventStreamSetDispatchQueue(w->stream, w->queue);
	if (!FSEventStreamStart(w->stream)) {
		FSEventStreamInvalidate(w->stream);
		FSEventStreamRelease(w->stream);
		dispatch_release(w->queue);
		free(w);
		return NULL;
	}
	return w;
}

static void fsEnd(void *context) {
	fsWatch *w = context;
	FSEventStreamStop(w->stream);
	FSEventStreamInvalidate(w->stream);
}

// fsStop ends the stream from its own queue: when it returns, no call to
// the Go watcher is running and none is to come.
static void fsStop(void *watch) {
	fsWatch *w = watch;
	dispatch_sync_f(w->queue, w, fsEnd);
	FSEventStreamRelease(w->stream);
	dispatch_release(w->queue);
	free(w);
}
*/
import "C"

import (
	"errors"
	"path/filepath"
	"runtime/cgo"
	"sync"
	"sync/atomic"
	"unsafe"
)

// watchLatency is how long the system gathers changes before it reports
// them, in seconds. The runner then waits for the folder to be quiet.
const watchLatency = 0.2

// watcher reports changes below a folder root through FSEvents (watch.go):
// one stream for the whole tree, whatever its size. The system asks for a
// directory to be read again when it drops events, which is a change like any
// other here: a watcher is never incomplete.
type watcher struct {
	given    string // the root as configured
	root     string // the root as the system names it, links followed
	excluded func(name string) bool
	notify   func()
	gone     atomic.Bool
	handle   cgo.Handle
	fs       unsafe.Pointer // the C side's fsWatch
	once     sync.Once
}

func (w *watcher) lost() bool                        { return w.gone.Load() }
func (w *watcher) complete() (added bool, err error) { return false, nil }

func startWatcher(root string, excluded func(name string) bool, notify func()) (*watcher, error) {
	w := &watcher{given: filepath.Clean(root), excluded: excluded, notify: notify}
	w.root = w.given
	given := C.CString(w.given)
	defer C.free(unsafe.Pointer(given))
	if canonical := C.fsCanonical(given); canonical != nil {
		w.root = C.GoString(canonical)
		C.free(unsafe.Pointer(canonical))
	}
	watched := C.CString(w.root)
	defer C.free(unsafe.Pointer(watched))
	w.handle = cgo.NewHandle(w)
	w.fs = C.fsStart(watched, C.uintptr_t(w.handle), C.double(watchLatency))
	if w.fs == nil {
		w.handle.Delete()
		return nil, errors.New("file change notification could not be started (FSEvents)")
	}
	return w, nil
}

// changed is called with each path the system reports, canonical and
// absolute. It is a change, unless what the path names is excluded.
func (w *watcher) changed(p string) bool {
	return !passedOver(w.root, p, w.excluded) && !passedOver(w.given, p, w.excluded)
}

func (w *watcher) Close() {
	w.once.Do(func() {
		C.fsStop(w.fs)
		w.handle.Delete()
	})
}
