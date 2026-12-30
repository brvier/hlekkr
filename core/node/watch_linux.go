package node

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unsafe"

	"golang.org/x/sys/unix"
)

// watcher reports changes below a folder root through inotify, which watches
// directories one by one (watch.go).
type watcher struct {
	fd       int
	root     string // links followed: only directories are watched
	excluded func(name string) bool
	notify   func()

	mu   sync.Mutex
	dirs map[int]string // watch descriptor -> directory
	// gone: the root was removed, moved or unmounted, or the events can no
	// longer be read.
	gone bool
	// missed: events were lost, and with them the creation of directories.
	missed bool
	// refused is the first directory met that the system would not watch
	// for want of room, if any: it tells later whether there is some.
	refused string
	// mounts is the mount table, open: it tells when a disk is mounted or
	// unmounted somewhere. nested are those below the root (nestedMounts).
	mounts int
	nested string

	once  sync.Once
	done  chan struct{}
	pipeR *os.File
	pipeW *os.File
}

const watchMask = unix.IN_CREATE | unix.IN_DELETE | unix.IN_MODIFY | unix.IN_MOVED_FROM |
	unix.IN_MOVED_TO | unix.IN_ATTRIB | unix.IN_CLOSE_WRITE | unix.IN_DELETE_SELF |
	unix.IN_MOVE_SELF | unix.IN_DONT_FOLLOW | unix.IN_ONLYDIR

// errWatchLimit means that directories are not watched for want of room.
var errWatchLimit = errors.New("the limit of watched directories is reached (fs.inotify.max_user_watches)")

func startWatcher(root string, excluded func(name string) bool, notify func()) (*watcher, error) {
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		return nil, fmt.Errorf("inotify: %w", err)
	}
	pr, pw, err := os.Pipe()
	if err != nil {
		unix.Close(fd)
		return nil, err
	}
	w := &watcher{fd: fd, root: root, excluded: excluded, notify: notify, dirs: map[int]string{},
		done: make(chan struct{}), pipeR: pr, pipeW: pw}
	// Opened first: what changes from now on is told.
	// Not through os.Open: the runtime would wait for it too, and an event is
	// told once per opening. Where there is none, poll passes over a negative
	// descriptor.
	if w.mounts, err = unix.Open(mountTable, unix.O_RDONLY|unix.O_CLOEXEC, 0); err != nil {
		w.mounts = -1
	}
	w.nested = nestedMounts(root)
	if _, err = w.addTree(root); err != nil && (len(w.dirs) == 0 || !errors.Is(err, errWatchLimit)) {
		w.closeFiles()
		return nil, err
	}
	go w.loop()
	return w, nil
}

func (w *watcher) skip(p string) bool { return passedOver(w.root, p, w.excluded) }

const mountTable = "/proc/self/mountinfo"

// nestedMounts returns the lines of the mount table for what is mounted below
// a directory: inotify does not tell that a disk covers one of the directories
// that it watches, and stops watching those of a disk that leaves.
func nestedMounts(root string) string {
	table, _ := os.ReadFile(mountTable)
	below := strings.NewReplacer(`\`, `\134`, " ", `\040`, "\t", `\011`, "\n", `\012`).Replace(strings.TrimSuffix(root, "/")) + "/"
	var nested strings.Builder
	for line := range strings.Lines(string(table)) {
		if f := strings.Fields(line); len(f) > 4 && strings.HasPrefix(f[4], below) {
			nested.WriteString(line)
		}
	}
	return nested.String()
}

// add watches one directory, and reports whether it was not watched yet.
func (w *watcher) add(dir string) (added bool, err error) {
	// Held until the directory is noted: the loop would take its first
	// events for those of an unknown one.
	w.mu.Lock()
	defer w.mu.Unlock()
	wd, err := unix.InotifyAddWatch(w.fd, dir, watchMask)
	if errors.Is(err, unix.ENOSPC) || errors.Is(err, unix.ENOMEM) {
		w.refused = dir
		return false, errWatchLimit
	}
	if err != nil {
		return false, &fs.PathError{Op: "watch", Path: dir, Err: err}
	}
	_, known := w.dirs[wd]
	w.dirs[wd] = dir
	return !known, nil
}

// addTree watches dir and every directory below it (symlinks not followed),
// as long as there is room, and reports whether some were not watched yet.
func (w *watcher) addTree(dir string) (added bool, err error) {
	err = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil {
			if !d.IsDir() {
				return nil
			}
			if w.skip(p) {
				return filepath.SkipDir
			}
			var isNew bool
			isNew, err = w.add(p)
			added = added || isNew
		}
		if errors.Is(err, errWatchLimit) || p == w.root {
			return err
		}
		return nil // vanished or unreadable: the scan reports it
	})
	return added, err
}

// left is told that a directory was moved, and its watches with it. If it is
// no longer in the folder, or is excluded there now, they are dropped, for it
// and for what it holds: what goes on in it is not the folder's.
func (w *watcher) left(moved int, dir string) {
	still := func(wd int, p string) bool {
		at, err := unix.InotifyAddWatch(w.fd, p, watchMask)
		return err == nil && at == wd
	}
	if still(moved, dir) {
		return // its new name was heard of first (IN_MOVED_TO)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for wd, p := range w.dirs {
		if (p == dir || strings.HasPrefix(p, dir+"/")) && !still(wd, p) {
			delete(w.dirs, wd)
			unix.InotifyRmWatch(w.fd, uint32(wd))
		}
	}
}

func (w *watcher) lost() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.gone
}

func (w *watcher) complete() (added bool, err error) {
	w.mu.Lock()
	missed, refused := w.missed, w.refused
	w.missed, w.refused = false, ""
	w.mu.Unlock()
	if refused != "" && !missed {
		// The tree is not walked for nothing while there is no room.
		if _, err := w.add(refused); errors.Is(err, errWatchLimit) {
			return false, err
		}
	}
	if refused == "" && !missed {
		return false, nil
	}
	added, err = w.addTree(w.root)
	if err != nil && !errors.Is(err, errWatchLimit) {
		w.mu.Lock()
		w.missed = true
		w.mu.Unlock()
	}
	return added, err
}

// ended notes that nothing more will be reported.
func (w *watcher) ended() {
	w.mu.Lock()
	w.gone = true
	w.mu.Unlock()
	w.notify()
}

func (w *watcher) loop() {
	defer close(w.done)
	buf := make([]byte, 64<<10)
	fds := []unix.PollFd{{Fd: int32(w.fd), Events: unix.POLLIN}, {Fd: int32(w.pipeR.Fd()), Events: unix.POLLIN},
		{Fd: int32(w.mounts), Events: unix.POLLPRI}}
	for {
		fds[0].Revents, fds[1].Revents, fds[2].Revents = 0, 0, 0
		if _, err := unix.Poll(fds, -1); err != nil {
			if errors.Is(err, unix.EINTR) {
				continue
			}
			w.ended()
			return
		}
		if fds[1].Revents != 0 {
			return
		}
		if fds[2].Revents&unix.POLLPRI != 0 {
			if nested := nestedMounts(w.root); nested != w.nested {
				w.nested = nested
				w.mu.Lock()
				w.missed = true
				w.mu.Unlock()
				w.notify()
			}
		} else if fds[2].Revents != 0 {
			fds[2].Fd = -1 // it cannot be waited for here
		}
		if fds[0].Revents == 0 {
			continue
		}
		n, err := unix.Read(w.fd, buf)
		if err != nil {
			if errors.Is(err, unix.EAGAIN) || errors.Is(err, unix.EINTR) {
				continue
			}
			w.ended()
			return
		}
		changed := false
		for off := 0; off+unix.SizeofInotifyEvent <= n; {
			ev := (*unix.InotifyEvent)(unsafe.Pointer(&buf[off]))
			nameLen := int(ev.Len)
			name := ""
			if nameLen > 0 {
				raw := buf[off+unix.SizeofInotifyEvent : off+unix.SizeofInotifyEvent+nameLen]
				name = strings.TrimRight(string(raw), "\x00")
			}
			off += unix.SizeofInotifyEvent + nameLen
			changed = w.event(int(ev.Wd), ev.Mask, name) || changed
		}
		if changed {
			w.notify()
		}
	}
}

// event takes one event into account, and reports whether it is one of the
// folder.
func (w *watcher) event(wd int, mask uint32, name string) bool {
	w.mu.Lock()
	dir, ok := w.dirs[wd]
	if mask&unix.IN_IGNORED != 0 {
		delete(w.dirs, wd)
	}
	if mask&unix.IN_Q_OVERFLOW != 0 {
		w.missed = true
	}
	if ok && dir == w.root && mask&(unix.IN_IGNORED|unix.IN_UNMOUNT|unix.IN_DELETE_SELF|unix.IN_MOVE_SELF) != 0 {
		w.gone = true
	}
	w.mu.Unlock()
	if mask&unix.IN_Q_OVERFLOW != 0 {
		return true
	}
	if !ok {
		return false
	}
	full := dir
	if name != "" {
		full = filepath.Join(dir, name)
	}
	if w.skip(full) {
		return false
	}
	switch {
	case mask&unix.IN_MOVE_SELF != 0 && dir != w.root:
		w.left(wd, dir)
	case mask&unix.IN_ISDIR == 0:
	case mask&(unix.IN_CREATE|unix.IN_MOVED_TO) != 0:
		w.addTree(full)
	case mask&unix.IN_ATTRIB != 0:
		// One that could not be read so far, perhaps.
		if added, _ := w.add(full); added {
			w.addTree(full)
		}
	}
	return true
}

func (w *watcher) Close() {
	w.once.Do(func() {
		w.pipeW.Write([]byte{0})
		<-w.done
		w.closeFiles()
	})
}

func (w *watcher) closeFiles() {
	unix.Close(w.fd)
	w.pipeR.Close()
	w.pipeW.Close()
	if w.mounts >= 0 {
		unix.Close(w.mounts)
	}
}
