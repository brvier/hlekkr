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
extern void watchEvents(uintptr_t handle, size_t n, char **paths);

typedef struct {
	FSEventStreamRef stream;
	dispatch_queue_t queue;
} fsWatch;

static void fsCallback(ConstFSEventStreamRef stream, void *info, size_t n, void *paths,
		const FSEventStreamEventFlags flags[], const FSEventStreamEventId ids[]) {
	watchEvents((uintptr_t)info, n, (char **)paths);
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
	"unsafe"
)

// watchLatency is how long the system gathers changes before it reports
// them, in seconds. The runner then waits for the folder to be quiet.
const watchLatency = 0.2

// watcher reports changes below a folder root through FSEvents: one stream
// for the whole tree, whatever its size. Any event only triggers a scan of
// the folder: the scan decides what changed.
type watcher struct {
	given  string // the root as configured
	root   string // the root as the system names it
	notify func()
	handle cgo.Handle
	fs     unsafe.Pointer // the C side's fsWatch
	once   sync.Once
}

func startWatcher(root string, notify func(), _ func(error)) (*watcher, error) {
	w := &watcher{given: filepath.Clean(root), notify: notify}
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
// absolute. Paths it would name in another form than the root are taken as
// changes: a scan too many costs less than a change missed.
func (w *watcher) changed(p string) bool {
	return !reservedPath(w.root, p) && !reservedPath(w.given, p)
}

// Close stops the watcher: notify is not called once it has returned.
func (w *watcher) Close() error {
	w.once.Do(func() {
		C.fsStop(w.fs)
		w.handle.Delete()
	})
	return nil
}
