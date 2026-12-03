package node

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unsafe"

	"golang.org/x/sys/unix"

	"hlekkr/core/brand"
)

// watcher reports changes below a folder root through inotify. Any event
// only triggers a scan of the folder: the scan decides what changed.
type watcher struct {
	fd     int
	root   string
	notify func()
	onErr  func(error)

	mu    sync.Mutex
	dirs  map[int]string // watch descriptor -> directory
	stop  chan struct{}
	done  chan struct{}
	pipeR *os.File
	pipeW *os.File
}

const watchMask = unix.IN_CREATE | unix.IN_DELETE | unix.IN_MODIFY | unix.IN_MOVED_FROM |
	unix.IN_MOVED_TO | unix.IN_ATTRIB | unix.IN_CLOSE_WRITE | unix.IN_DELETE_SELF |
	unix.IN_MOVE_SELF | unix.IN_DONT_FOLLOW | unix.IN_ONLYDIR

// errWatchLimit means the inotify watch limit was reached; the periodic
// rescan still covers the folder.
var errWatchLimit = errors.New("inotify watch limit reached (fs.inotify.max_user_watches): changes will only be seen by the periodic rescan")

func startWatcher(root string, notify func(), onErr func(error)) (*watcher, error) {
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		return nil, err
	}
	pr, pw, err := os.Pipe()
	if err != nil {
		unix.Close(fd)
		return nil, err
	}
	w := &watcher{fd: fd, root: root, notify: notify, onErr: onErr, dirs: map[int]string{},
		stop: make(chan struct{}), done: make(chan struct{}), pipeR: pr, pipeW: pw}
	if err := w.addTree(root); err != nil {
		unix.Close(fd)
		pr.Close()
		pw.Close()
		return nil, err
	}
	go w.loop()
	return w, nil
}

func (w *watcher) skip(dir string) bool {
	rel, err := filepath.Rel(w.root, dir)
	if err != nil {
		return true
	}
	return rel == brand.ReservedDir || strings.HasPrefix(rel, brand.ReservedDir+string(filepath.Separator))
}

// addTree watches dir and every directory below it (symlinks not followed).
func (w *watcher) addTree(dir string) error {
	return filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil // vanished or unreadable: the scan reports it
		}
		if !d.IsDir() {
			return nil
		}
		if w.skip(p) {
			return filepath.SkipDir
		}
		wd, err := unix.InotifyAddWatch(w.fd, p, watchMask)
		if err != nil {
			if errors.Is(err, unix.ENOSPC) {
				return errWatchLimit
			}
			return nil
		}
		w.mu.Lock()
		w.dirs[wd] = p
		w.mu.Unlock()
		return nil
	})
}

func (w *watcher) loop() {
	defer close(w.done)
	buf := make([]byte, 64<<10)
	fds := []unix.PollFd{{Fd: int32(w.fd), Events: unix.POLLIN}, {Fd: int32(w.pipeR.Fd()), Events: unix.POLLIN}}
	for {
		fds[0].Revents, fds[1].Revents = 0, 0
		if _, err := unix.Poll(fds, -1); err != nil {
			if errors.Is(err, unix.EINTR) {
				continue
			}
			w.onErr(err)
			return
		}
		if fds[1].Revents != 0 {
			return
		}
		n, err := unix.Read(w.fd, buf)
		if err != nil {
			if errors.Is(err, unix.EAGAIN) || errors.Is(err, unix.EINTR) {
				continue
			}
			w.onErr(err)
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
			w.mu.Lock()
			dir, ok := w.dirs[int(ev.Wd)]
			if ev.Mask&unix.IN_IGNORED != 0 {
				delete(w.dirs, int(ev.Wd))
			}
			w.mu.Unlock()
			if ev.Mask&unix.IN_Q_OVERFLOW != 0 {
				changed = true
				continue
			}
			if !ok {
				continue
			}
			full := dir
			if name != "" {
				full = filepath.Join(dir, name)
			}
			if w.skip(full) {
				continue
			}
			changed = true
			if ev.Mask&unix.IN_ISDIR != 0 && ev.Mask&(unix.IN_CREATE|unix.IN_MOVED_TO) != 0 {
				if err := w.addTree(full); err != nil {
					w.onErr(err)
				}
			}
		}
		if changed {
			w.notify()
		}
	}
}

// Close stops the watcher and waits for its goroutine.
func (w *watcher) Close() error {
	select {
	case <-w.stop:
		return nil
	default:
	}
	close(w.stop)
	w.pipeW.Write([]byte{0})
	<-w.done
	unix.Close(w.fd)
	w.pipeR.Close()
	w.pipeW.Close()
	return nil
}
