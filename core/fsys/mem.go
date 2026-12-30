package fsys

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

// ErrCrash is the panic value raised by MemFS when an injected crash point is
// reached. The simulator recovers it and restarts the node.
var ErrCrash = errors.New("memfs: injected crash")

// CrashGarbage replaces file content that was written but never synced when a
// crash is simulated. Seeing it in a synced file means data was lost.
var CrashGarbage = []byte("\x00CRASH-LOST-UNSYNCED-DATA\x00")

type memNode struct {
	mode     fs.FileMode
	mtime    time.Time
	ctime    int64 // see MemFS.changed
	data     []byte
	synced   []byte
	dirty    bool
	written  time.Time // when data last changed, while dirty
	target   string
	children map[string]*memNode
}

func (n *memNode) isDir() bool { return n.mode.IsDir() }

// MemFS is an in-memory filesystem with crash simulation: data written to a
// file is durable only after File.Sync; Crash reverts unsynced data.
// Directory operations (create, rename, remove) are durable immediately,
// unless PowerCuts says otherwise.
type MemFS struct {
	mu         sync.Mutex
	root       *memNode
	name       string
	now        func() time.Time
	faultAfter int    // remaining mutating operations before a crash, 0 = never
	changes    int64  // the last change time given
	mounted    uint64 // changes each time the disk is mounted again (Device)
	fold       bool   // names that differ only by case are the same entry
	noExchange bool   // Exchange is refused

	keep     func(n int) int // see PowerCuts, nil without it
	unsynced []change        // from the oldest to the latest
}

// changed gives n a new change time, as a kernel does for an inode whose
// content, name or attributes change: the time it is, which no caller can set
// (ChangeTime), and never one that something had before.
func (m *MemFS) changed(n *memNode) *memNode {
	m.changes = max(m.changes+1, m.now().UnixNano())
	n.ctime = m.changes
	return n
}

// NewMemFS returns an empty filesystem. now supplies modification times.
func NewMemFS(name string, now func() time.Time) *MemFS {
	m := &MemFS{name: name, now: now, mounted: 1}
	m.root = m.changed(&memNode{mode: fs.ModeDir | 0o755, mtime: now(), children: map[string]*memNode{}})
	return m
}

// FoldCase makes the filesystem case-insensitive and case-preserving, like
// APFS or Android's shared storage: a name finds an entry that differs from
// it only by case, and an entry keeps the case it was created with.
func (m *MemFS) FoldCase() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.fold = true
}

// NoExchange makes the filesystem refuse Exchange, as Android's shared
// storage, FAT and network disks do.
func (m *MemFS) NoExchange() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.noExchange = true
}

// key returns the name under which dir holds base: base itself or, on a
// case-insensitive filesystem, an entry that differs from it only by case.
func (m *MemFS) key(dir *memNode, base string) (string, bool) {
	if _, ok := dir.children[base]; ok {
		return base, true
	}
	if m.fold {
		for k := range dir.children {
			if strings.EqualFold(k, base) {
				return k, true
			}
		}
	}
	return base, false
}

// Root returns the descriptive name.
func (m *MemFS) Root() string { return "mem:" + m.name }

// CrashAfter arms a crash after n mutating operations (n <= 0 disarms).
func (m *MemFS) CrashAfter(n int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.faultAfter = max(n, 0)
}

// mutate counts a mutating operation and panics with ErrCrash when the armed
// crash point is reached, before the operation takes effect. Must be called
// with m.mu held by a caller that releases it with defer.
func (m *MemFS) mutate() {
	if m.faultAfter == 0 {
		return
	}
	m.faultAfter--
	if m.faultAfter == 0 {
		panic(ErrCrash)
	}
}

func (m *MemFS) lookup(name string, followLast bool) (*memNode, error) {
	if !ValidName(name) {
		return nil, &fs.PathError{Op: "lookup", Path: name, Err: ErrInvalidName}
	}
	n := m.root
	if name == "." {
		return n, nil
	}
	parts := strings.Split(name, "/")
	for i, p := range parts {
		if !n.isDir() {
			return nil, &fs.PathError{Op: "lookup", Path: name, Err: fs.ErrNotExist}
		}
		k, ok := m.key(n, p)
		if !ok {
			return nil, &fs.PathError{Op: "lookup", Path: name, Err: fs.ErrNotExist}
		}
		c := n.children[k]
		if c.mode&fs.ModeSymlink != 0 && (i < len(parts)-1 || followLast) {
			// Symlinks are never followed: nothing exists below one.
			return nil, &fs.PathError{Op: "lookup", Path: name, Err: fs.ErrNotExist}
		}
		n = c
	}
	return n, nil
}

func (m *MemFS) parent(name string) (*memNode, string, error) {
	if !ValidName(name) || name == "." {
		return nil, "", &fs.PathError{Op: "lookup", Path: name, Err: ErrInvalidName}
	}
	dir, base := path.Split(name)
	dir = strings.TrimSuffix(dir, "/")
	if dir == "" {
		dir = "."
	}
	p, err := m.lookup(dir, false)
	if err != nil {
		return nil, "", err
	}
	if !p.isDir() {
		return nil, "", &fs.PathError{Op: "lookup", Path: name, Err: fs.ErrNotExist}
	}
	return p, base, nil
}

type memInfo struct {
	name   string
	size   int64
	mode   fs.FileMode
	mtime  time.Time
	ctime  int64
	device uint64
}

// ChangeTime and Device implement what the functions of these names read.
func (i memInfo) ChangeTime() int64 { return i.ctime }
func (i memInfo) Device() uint64    { return i.device }

func (i memInfo) Name() string       { return i.name }
func (i memInfo) Size() int64        { return i.size }
func (i memInfo) Mode() fs.FileMode  { return i.mode }
func (i memInfo) ModTime() time.Time { return i.mtime }
func (i memInfo) IsDir() bool        { return i.mode.IsDir() }
func (i memInfo) Sys() any           { return nil }

// info describes n, met under name on the disk that had this number.
func info(name string, n *memNode, device uint64) memInfo {
	size := int64(len(n.data))
	if n.mode&fs.ModeSymlink != 0 {
		size = int64(len(n.target))
	}
	if n.isDir() {
		size = 0
	}
	return memInfo{name: path.Base(name), size: size, mode: n.mode, mtime: n.mtime, ctime: n.ctime, device: device}
}

func (m *MemFS) Lstat(name string) (fs.FileInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n, err := m.lookup(name, false)
	if err != nil {
		return nil, err
	}
	return info(name, n, m.mounted), nil
}

func (m *MemFS) ReadDir(name string) ([]fs.FileInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n, err := m.lookup(name, false)
	if err != nil {
		return nil, err
	}
	if !n.isDir() {
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: syscall.ENOTDIR}
	}
	out := make([]fs.FileInfo, 0, len(n.children))
	for k, c := range n.children {
		out = append(out, info(k, c, m.mounted))
	}
	slices.SortFunc(out, func(a, b fs.FileInfo) int { return strings.Compare(a.Name(), b.Name()) })
	return out, nil
}

func (m *MemFS) Open(name string) (File, error) {
	if st, err := m.Lstat(name); err == nil && !st.Mode().IsRegular() {
		return nil, &fs.PathError{Op: "open", Path: name, Err: ErrNotRegular}
	}
	return m.OpenFile(name, os.O_RDONLY, 0)
}

func (m *MemFS) OpenFile(name string, flag int, perm fs.FileMode) (File, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n, err := m.lookup(name, false)
	switch {
	case err == nil:
		if flag&os.O_CREATE != 0 && flag&os.O_EXCL != 0 {
			return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrExist}
		}
		if n.isDir() || n.mode&fs.ModeSymlink != 0 {
			if flag&(os.O_WRONLY|os.O_RDWR) != 0 || n.mode&fs.ModeSymlink != 0 {
				return nil, &fs.PathError{Op: "open", Path: name, Err: ErrInvalidName}
			}
		}
		if flag&os.O_TRUNC != 0 {
			m.mutate()
			n.data = nil
			m.wrote(n)
		}
	case IsNotExist(err) && flag&os.O_CREATE != 0:
		p, base, perr := m.parent(name)
		if perr != nil {
			return nil, perr
		}
		m.mutate()
		n = &memNode{mode: perm & fs.ModePerm}
		m.wrote(n)
		p.children[base] = n
		m.record(func() { delete(p.children, base) }, p)
	default:
		return nil, err
	}
	return &memFile{m: m, n: n, name: name, device: m.mounted, flag: flag}, nil
}

func (m *MemFS) Mkdir(name string, perm fs.FileMode) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, base, err := m.parent(name)
	if err != nil {
		return err
	}
	if _, ok := m.key(p, base); ok {
		return &fs.PathError{Op: "mkdir", Path: name, Err: fs.ErrExist}
	}
	m.mutate()
	n := m.changed(&memNode{mode: fs.ModeDir | perm&fs.ModePerm, mtime: m.now(), children: map[string]*memNode{}})
	p.children[base] = n
	m.record(func() { delete(p.children, base) }, p, n)
	return nil
}

func (m *MemFS) MkdirAll(name string, perm fs.FileMode) error {
	if name == "." {
		return nil
	}
	parts := strings.Split(name, "/")
	for i := range parts {
		sub := strings.Join(parts[:i+1], "/")
		err := m.Mkdir(sub, perm)
		if err != nil && !IsExist(err) {
			return err
		}
		if st, err := m.Lstat(sub); err == nil && !st.IsDir() {
			return &fs.PathError{Op: "mkdir", Path: sub, Err: errors.New("not a directory")}
		}
	}
	return nil
}

func (m *MemFS) Remove(name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, base, err := m.parent(name)
	if err != nil {
		return err
	}
	k, ok := m.key(p, base)
	n := p.children[k]
	if !ok {
		return &fs.PathError{Op: "remove", Path: name, Err: fs.ErrNotExist}
	}
	if n.isDir() && len(n.children) > 0 {
		return &fs.PathError{Op: "remove", Path: name, Err: errors.New("directory not empty")}
	}
	m.mutate()
	delete(p.children, k)
	m.record(func() { p.children[k] = n }, append(n.dirs(), p)...)
	return nil
}

func (m *MemFS) Rmdir(name string) error {
	m.mu.Lock()
	n, err := m.lookup(name, false)
	m.mu.Unlock()
	if err != nil {
		return err
	}
	if !n.isDir() {
		return &fs.PathError{Op: "rmdir", Path: name, Err: errors.New("not a directory")}
	}
	return m.Remove(name)
}

func (m *MemFS) RemoveAll(name string) error {
	if name == "." {
		return &fs.PathError{Op: "removeall", Path: name, Err: ErrInvalidName}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	p, base, err := m.parent(name)
	if err != nil {
		if IsNotExist(err) {
			return nil
		}
		return err
	}
	if k, ok := m.key(p, base); ok {
		n := p.children[k]
		m.mutate()
		delete(p.children, k)
		m.record(func() { p.children[k] = n }, append(n.dirs(), p)...)
	}
	return nil
}

func (m *MemFS) Rename(oldname, newname string) error { return m.rename(oldname, newname, true) }

func (m *MemFS) RenameNoReplace(oldname, newname string) error {
	return m.rename(oldname, newname, false)
}

func (m *MemFS) rename(oldname, newname string, replace bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	op, ob, err := m.parent(oldname)
	if err != nil {
		return err
	}
	okey, found := m.key(op, ob)
	n := op.children[okey]
	if !found {
		return &fs.PathError{Op: "rename", Path: oldname, Err: fs.ErrNotExist}
	}
	np, nb, err := m.parent(newname)
	if err != nil {
		return err
	}
	if n.isDir() && (newname == oldname || strings.HasPrefix(newname, oldname+"/")) {
		return &fs.PathError{Op: "rename", Path: newname, Err: ErrInvalidName}
	}
	// On a case-insensitive filesystem the new name may be the old one in
	// another case: the entry is then only renamed.
	ek, exists := m.key(np, nb)
	if existing := np.children[ek]; exists && existing != n {
		if !replace {
			return &fs.PathError{Op: "rename", Path: newname, Err: fs.ErrExist}
		}
		if existing.isDir() != n.isDir() {
			return &fs.PathError{Op: "rename", Path: newname, Err: fs.ErrExist}
		}
		if existing.isDir() && len(existing.children) > 0 {
			return &fs.PathError{Op: "rename", Path: newname, Err: errors.New("directory not empty")}
		}
	}
	m.mutate()
	in, ctime, replaced := []*memNode{op, np}, n.ctime, np.children[ek]
	delete(op.children, okey)
	if exists {
		delete(np.children, ek)
		in = append(in, replaced.dirs()...)
	}
	np.children[nb] = m.changed(n)
	m.record(func() {
		delete(np.children, nb)
		if exists {
			np.children[ek] = replaced
		}
		op.children[okey], n.ctime = n, ctime
	}, in...)
	return nil
}

func (m *MemFS) Exchange(a, b string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.noExchange {
		return &fs.PathError{Op: "exchange", Path: b, Err: errors.ErrUnsupported}
	}
	pa, ba, err := m.parent(a)
	if err != nil {
		return err
	}
	pb, bb, err := m.parent(b)
	if err != nil {
		return err
	}
	ka, oka := m.key(pa, ba)
	kb, okb := m.key(pb, bb)
	if !oka || !okb {
		return &fs.PathError{Op: "exchange", Path: b, Err: fs.ErrNotExist}
	}
	m.mutate()
	na, nb := pa.children[ka], pb.children[kb]
	ca, cb := na.ctime, nb.ctime
	pa.children[ka], pb.children[kb] = m.changed(nb), m.changed(na)
	m.record(func() {
		pa.children[ka], pb.children[kb] = na, nb
		na.ctime, nb.ctime = ca, cb
	}, pa, pb)
	return nil
}

func (m *MemFS) Symlink(target, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, base, err := m.parent(name)
	if err != nil {
		return err
	}
	if _, ok := m.key(p, base); ok {
		return &fs.PathError{Op: "symlink", Path: name, Err: fs.ErrExist}
	}
	m.mutate()
	p.children[base] = m.changed(&memNode{mode: fs.ModeSymlink | 0o777, mtime: m.now(), target: target})
	m.record(func() { delete(p.children, base) }, p)
	return nil
}

func (m *MemFS) Readlink(name string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n, err := m.lookup(name, false)
	if err != nil {
		return "", err
	}
	if n.mode&fs.ModeSymlink == 0 {
		return "", &fs.PathError{Op: "readlink", Path: name, Err: errors.New("not a symlink")}
	}
	return n.target, nil
}

func (m *MemFS) Chtimes(name string, mtime time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	n, err := m.lookup(name, false)
	if err != nil {
		return err
	}
	m.mutate()
	m.attributes(n)
	n.mtime = mtime
	return nil
}

func (m *MemFS) Chmod(name string, mode fs.FileMode) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	n, err := m.lookup(name, false)
	if err != nil {
		return err
	}
	m.mutate()
	m.attributes(n)
	n.mode = n.mode&^fs.ModePerm | mode&fs.ModePerm
	return nil
}

func (m *MemFS) SyncDir(name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	n, err := m.lookup(name, false)
	if err != nil {
		return err
	}
	m.commit(n)
	return nil
}

type memFile struct {
	m      *MemFS
	n      *memNode
	name   string
	device uint64 // of the disk it was opened on
	flag   int
	off    int64
	closed bool
}

func (f *memFile) check(write bool) error {
	if f.closed {
		return fs.ErrClosed
	}
	if write && f.flag&(os.O_WRONLY|os.O_RDWR) == 0 {
		return &fs.PathError{Op: "write", Path: f.name, Err: fs.ErrPermission}
	}
	return nil
}

func (f *memFile) ReadAt(p []byte, off int64) (int, error) {
	f.m.mu.Lock()
	defer f.m.mu.Unlock()
	if err := f.check(false); err != nil {
		return 0, err
	}
	if off >= int64(len(f.n.data)) {
		return 0, io.EOF
	}
	n := copy(p, f.n.data[off:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func (f *memFile) Read(p []byte) (int, error) {
	n, err := f.ReadAt(p, f.off)
	f.off += int64(n)
	if err == io.EOF && n > 0 {
		err = nil
	}
	return n, err
}

func (f *memFile) WriteAt(p []byte, off int64) (int, error) {
	f.m.mu.Lock()
	defer f.m.mu.Unlock()
	if err := f.check(true); err != nil {
		return 0, err
	}
	f.m.mutate()
	end := off + int64(len(p))
	if end > int64(len(f.n.data)) {
		grown := make([]byte, end)
		copy(grown, f.n.data)
		f.n.data = grown
	}
	copy(f.n.data[off:], p)
	f.m.wrote(f.n)
	return len(p), nil
}

func (f *memFile) Write(p []byte) (int, error) {
	if f.flag&os.O_APPEND != 0 {
		st, _ := f.Stat()
		f.off = st.Size()
	}
	n, err := f.WriteAt(p, f.off)
	f.off += int64(n)
	return n, err
}

func (f *memFile) Truncate(size int64) error {
	f.m.mu.Lock()
	defer f.m.mu.Unlock()
	if err := f.check(true); err != nil {
		return err
	}
	f.m.mutate()
	if size <= int64(len(f.n.data)) {
		f.n.data = f.n.data[:size:size]
	} else {
		grown := make([]byte, size)
		copy(grown, f.n.data)
		f.n.data = grown
	}
	f.m.wrote(f.n)
	return nil
}

func (f *memFile) Sync() error {
	f.m.mu.Lock()
	defer f.m.mu.Unlock()
	if err := f.check(false); err != nil {
		return err
	}
	f.m.mutate()
	f.n.synced = bytes.Clone(f.n.data)
	if f.n.synced == nil {
		f.n.synced = []byte{}
	}
	f.n.dirty = false
	f.m.commit(f.n)
	return nil
}

func (f *memFile) Stat() (fs.FileInfo, error) {
	f.m.mu.Lock()
	defer f.m.mu.Unlock()
	return info(f.name, f.n, f.device), nil
}

func (f *memFile) Close() error {
	f.m.mu.Lock()
	defer f.m.mu.Unlock()
	if f.closed {
		return fs.ErrClosed
	}
	f.closed = true
	return nil
}

// ---------------------------------------------------------------- helpers
// The helpers below act as "the user": their changes are immediately
// durable (unless PowerCuts says otherwise) and never count towards crash
// injection.

// WriteFile creates or replaces a regular file with the given content and
// modification time, creating parent directories.
func (m *MemFS) WriteFile(name string, data []byte, mtime time.Time) error {
	dir := path.Dir(name)
	if dir != "." {
		if err := m.userMkdirAll(dir); err != nil {
			return err
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	p, base, err := m.parent(name)
	if err != nil {
		return err
	}
	k, ok := m.key(p, base)
	if c := p.children[k]; ok && (c.isDir() || c.mode&fs.ModeSymlink != 0) {
		return &fs.PathError{Op: "writefile", Path: name, Err: fs.ErrExist}
	}
	n := &memNode{mode: 0o644, data: bytes.Clone(data), synced: append([]byte{}, data...)}
	if m.keep != nil {
		// Nothing syncs it: its name may reach the disk before its content.
		n.synced = []byte{}
		m.wrote(n)
	}
	n.mtime = mtime
	// An existing entry keeps its case, as on a real filesystem.
	old := p.children[k]
	p.children[k] = m.changed(n)
	m.record(func() {
		delete(p.children, k)
		if ok {
			p.children[k] = old
		}
	}, p)
	return nil
}

func (m *MemFS) userMkdirAll(dir string) error {
	saved := m.disarm()
	defer m.rearm(saved)
	return m.MkdirAll(dir, 0o755)
}

func (m *MemFS) disarm() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	f := m.faultAfter
	m.faultAfter = 0
	return f
}

func (m *MemFS) rearm(f int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.faultAfter = f
}

// UserDo runs fn with crash injection disabled (user actions).
func (m *MemFS) UserDo(fn func() error) error {
	saved := m.disarm()
	defer m.rearm(saved)
	return fn()
}

// ReadFile returns a regular file's content.
func (m *MemFS) ReadFile(name string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n, err := m.lookup(name, false)
	if err != nil {
		return nil, err
	}
	if n.isDir() || n.mode&fs.ModeSymlink != 0 {
		return nil, &fs.PathError{Op: "readfile", Path: name, Err: ErrInvalidName}
	}
	return bytes.Clone(n.data), nil
}

// Entry describes one node for snapshots.
type Entry struct {
	Dir     bool
	Symlink bool
	Target  string
	Data    []byte
	Mode    fs.FileMode
}

// Snapshot returns every node below the root (excluding "."), keyed by name.
// Names starting with skipPrefix (and the directory itself) are omitted.
func (m *MemFS) Snapshot(skipPrefix string) map[string]Entry {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]Entry{}
	var walk func(prefix string, n *memNode)
	walk = func(prefix string, n *memNode) {
		for k, c := range n.children {
			name := k
			if prefix != "" {
				name = prefix + "/" + k
			}
			if skipPrefix != "" && (name == skipPrefix || strings.HasPrefix(name, skipPrefix+"/")) {
				continue
			}
			e := Entry{Dir: c.isDir(), Symlink: c.mode&fs.ModeSymlink != 0, Target: c.target, Mode: c.mode}
			if !e.Dir && !e.Symlink {
				e.Data = bytes.Clone(c.data)
			}
			out[name] = e
			if c.isDir() {
				walk(name, c)
			}
		}
	}
	walk("", m.root)
	return out
}
