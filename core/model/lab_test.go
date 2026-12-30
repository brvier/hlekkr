package model

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"hlekkr/core/brand"
	"hlekkr/core/engine"
	"hlekkr/core/fsys"
	"hlekkr/core/identity"
	"hlekkr/core/index"
	"hlekkr/core/protocol"
	"hlekkr/core/protocol/pb"
	"hlekkr/core/vault"
)

// lab is a group of devices sharing the folder "f", linked in memory. What a
// device keeps on its disk outlives it: it can be stopped, started again and
// put back to an earlier state. Messages are encoded as on a real connection,
// and wait until the test has them delivered.
type lab struct {
	t       *testing.T
	now     time.Time
	key     *vault.Key
	members []*member
}

type member struct {
	lab    *lab
	name   string
	id     identity.DeviceID
	trust  Trust // an untrusted one keeps a vault
	with   []*member
	late   time.Duration // of its clock
	dir    string        // its index, or its vault
	fs     *labFS
	ring   *vault.Keyring
	m      *Model // nil: stopped
	eng    *engine.Folder
	vf     *vault.Folder
	close  func() error
	conns  map[*member]*labConn
	events []Event
	hooks  func(*Hooks)
	// old: speaks and listens like version 0.14.4, which has none of the
	// fields added since.
	old bool
}

// labFS says when a file is read.
type labFS struct {
	*fsys.MemFS
	opened func()
}

func (f *labFS) Open(name string) (fsys.File, error) {
	if f.opened != nil {
		f.opened()
	}
	return f.MemFS.Open(name)
}

type labConn struct {
	from, to *member
	peer     *labConn
	closed   bool
	queue    []*pb.Message // sent and not delivered yet
	// told: the index IDs of the last cluster configuration sent.
	told map[string]string
}

func (c *labConn) DeviceID() identity.DeviceID { return c.to.id }
func (c *labConn) RemoteAddr() string          { return "mem" }
func (c *labConn) Close(string)                { c.closed, c.peer.closed = true, true }

func (c *labConn) Send(m *pb.Message) error {
	if c.closed {
		return errors.New("closed")
	}
	var frame bytes.Buffer
	if err := protocol.WriteMessage(&frame, m); err != nil {
		return err
	}
	m, err := protocol.ReadMessage(&frame, protocol.MaxMessageSize)
	if err != nil {
		return err
	}
	c.follows(m)
	if c.from.old || c.to.old {
		asOf0144(m)
	}
	c.queue = append(c.queue, m)
	return nil
}

// follows checks that an update goes after a configuration that tells of the
// index it is a part of: a peer forgets the index it knew for a new one.
func (c *labConn) follows(m *pb.Message) {
	folder, index := m.GetIndexUpdate().GetFolder(), m.GetIndexUpdate().GetIndexId()
	if u := m.GetSealedIndexUpdate(); u != nil {
		folder, index = u.Folder, u.IndexId
	}
	switch cc := m.GetClusterConfig(); {
	case cc != nil:
		c.told = map[string]string{}
		for _, f := range cc.Folders {
			c.told[f.Id] = string(f.IndexId)
		}
	case folder != "" && c.told[folder] != string(index):
		c.from.lab.t.Errorf("%s sent %s a part of an index it was not told of", c.from.name, c.to.name)
	}
}

func (c *labConn) RequestBlock(_ context.Context, req *pb.BlockRequest) (*pb.BlockResponse, error) {
	if c.closed || c.to.m == nil {
		return nil, errors.New("closed")
	}
	return c.to.m.HandleBlockRequest(c.from.id, req), nil
}

// asOf0144 removes the fields that version 0.14.4 does not know.
func asOf0144(m *pb.Message) {
	if cc := m.GetClusterConfig(); cc != nil {
		cc.Shared = nil
		for _, f := range cc.Folders {
			f.MaxSequence = nil
		}
	}
	if u := m.GetIndexUpdate(); u != nil {
		u.PrevSequence = nil
	}
	if u := m.GetSealedIndexUpdate(); u != nil {
		u.PrevSequence = nil
	}
}

func newLab(t *testing.T) *lab {
	return &lab{t: t, now: time.Unix(1_800_000_000, 0), key: mustKey(t, 1, 1)}
}

// add makes a device; share, called once they all exist, starts them.
func (l *lab) add(name string, trust Trust) *member {
	d := &member{lab: l, name: name, id: identity.ComputeID([]byte(name), nil), trust: trust, dir: l.t.TempDir(),
		ring: vault.NewKeyring("f", []*vault.Key{l.key}), conns: map[*member]*labConn{}}
	d.fs = &labFS{MemFS: fsys.NewMemFS(name, d.clock)}
	l.members = append(l.members, d)
	l.t.Cleanup(d.stop)
	return d
}

// share has every device share the folder with all the others, except two
// untrusted ones between them, and starts them.
func (l *lab) share() {
	for _, d := range l.members {
		for _, o := range l.members {
			if o != d && (o.trust == Trusted || d.trust == Trusted) {
				d.with = append(d.with, o)
			}
		}
		d.start()
	}
}

func (d *member) clock() time.Time { return d.lab.now.Add(-d.late) }

func (d *member) start() {
	l := d.lab
	l.t.Helper()
	l.now = l.now.Add(time.Minute)
	hooks := Hooks{Async: func(fn func()) { fn() }, Event: func(e Event) { d.events = append(d.events, e) },
		Keyring: func(string) *vault.Keyring { return d.ring }}
	if d.trust == Untrusted {
		hooks.Keyring = nil
	}
	if d.hooks != nil {
		d.hooks(&hooks)
	}
	d.m = New(d.id, d.name, d.clock, hooks, nil)
	for _, o := range l.members {
		if o != d {
			d.m.SetDevice(Device{ID: o.id, Name: o.name, Trust: o.trust})
		}
	}
	d.open()
}

// open opens the folder and registers it.
func (d *member) open() {
	l := d.lab
	l.t.Helper()
	opts := index.Options{Synchronous: "OFF", Now: d.clock}
	var devices []identity.DeviceID
	for _, o := range d.with {
		devices = append(devices, o.id)
	}
	if d.trust == Untrusted {
		disk, err := fsys.NewBasicFS(d.dir)
		if err != nil {
			l.t.Fatal(err)
		}
		st, err := vault.OpenStore("f", filepath.Join(d.dir, "f.db"), disk, opts)
		if err != nil {
			l.t.Fatal(err)
		}
		d.close = st.Close
		d.vf = vault.NewFolder(st, d.clock, func(e vault.Event) {
			if e.Type == "vault-updated" {
				d.m.LocalIndexChanged("f")
			}
		})
		d.m.AddVault(FolderSpec{Engine: engine.Config{ID: "f"}, Devices: devices}, d.vf)
		return
	}
	db, err := index.Open(filepath.Join(d.dir, "f.db"), opts)
	if err != nil {
		l.t.Fatal(err)
	}
	d.close = db.Close
	cfg := engine.Config{ID: "f", MaxBlockParallelism: 1}.WithDefaults()
	d.eng = engine.New(cfg, d.fs, db, d.id, d.clock, d.m.EngineEvent)
	if err := d.eng.Init(); err != nil {
		l.t.Fatal(err)
	}
	d.eng.SetIndexPending(func() bool { return d.m.IndexPending("f") })
	d.m.AddFolder(FolderSpec{Engine: cfg, Devices: devices}, d.eng)
}

func (d *member) stop() {
	if d.m == nil {
		return
	}
	for o := range d.conns {
		d.disconnect(o)
	}
	d.close()
	d.m = nil
}

// reopen has the folder registered again, as when its settings change.
func (d *member) reopen(meanwhile func()) {
	d.m.RemoveFolder("f")
	if meanwhile != nil {
		meanwhile()
	}
	d.close()
	d.open()
}

// shareWith changes the devices the folder is shared with.
func (d *member) shareWith(others ...*member) {
	d.with = others
	d.reopen(nil)
}

func (d *member) connect(others ...*member) {
	for _, o := range others {
		d.disconnect(o)
		mine, theirs := &labConn{from: d, to: o}, &labConn{from: o, to: d}
		mine.peer, theirs.peer = theirs, mine
		d.conns[o], o.conns[d] = mine, theirs
		d.m.OnConnected(mine)
		o.m.OnConnected(theirs)
	}
}

func (d *member) disconnect(o *member) {
	c := d.conns[o]
	if c == nil {
		return
	}
	c.Close("")
	delete(d.conns, o)
	delete(o.conns, d)
	d.m.OnDisconnected(c, nil)
	o.m.OnDisconnected(c.peer, nil)
}

// deliverOne hands over the next message d was sent by o.
func (d *member) deliverOne(o *member) bool {
	d.lab.t.Helper()
	c := o.conns[d]
	if c == nil || len(c.queue) == 0 {
		return false
	}
	msg := c.queue[0]
	c.queue = c.queue[1:]
	if err := d.m.OnMessage(c.peer, msg); err != nil {
		d.lab.t.Fatalf("%s, message from %s: %v", d.name, o.name, err)
	}
	return true
}

// deliver hands over the messages, those they lead to included.
func (l *lab) deliver() (moved bool) {
	l.t.Helper()
	for busy := true; busy; {
		busy = false
		for _, d := range l.members {
			for _, o := range l.members {
				for d.deliverOne(o) {
					busy, moved = true, true
				}
			}
		}
	}
	return moved
}

// settle exchanges, scans and pulls until nothing moves any more.
func (l *lab) settle() {
	l.t.Helper()
	ctx := context.Background()
	for range 60 {
		moved := l.deliver()
		for _, d := range l.members {
			switch {
			case d.m == nil:
			case d.vf != nil:
				st, err := d.vf.Pull(ctx, d.m)
				if err != nil {
					l.t.Fatal(err)
				}
				moved = moved || st.Applied > 0
			default:
				st, err := d.eng.Scan(ctx)
				if err != nil {
					l.t.Fatal(err)
				}
				pst, err := d.eng.Pull(ctx, d.m)
				if err != nil {
					l.t.Fatal(err)
				}
				moved = moved || st.Changed > 0 || pst.Applied > 0
			}
		}
		if !l.deliver() && !moved {
			return
		}
	}
	l.t.Fatal("the group does not settle")
}

func (d *member) write(name, content string) {
	d.lab.t.Helper()
	d.lab.now = d.lab.now.Add(time.Second)
	if err := d.fs.WriteFile(name, []byte(content), d.lab.now); err != nil {
		d.lab.t.Fatal(err)
	}
}

func (d *member) remove(name string) {
	d.lab.t.Helper()
	d.lab.now = d.lab.now.Add(time.Second)
	if err := d.fs.Remove(name); err != nil {
		d.lab.t.Fatal(err)
	}
}

func (d *member) scan() {
	d.lab.t.Helper()
	if _, err := d.eng.Scan(context.Background()); err != nil {
		d.lab.t.Fatal(err)
	}
}

// files lists the user's files and their contents.
func (d *member) files() map[string]string {
	out := map[string]string{}
	for name, e := range d.fs.Snapshot(brand.ReservedDir) {
		if !e.Dir {
			out[name] = string(e.Data)
		}
	}
	return out
}

// check compares the user's files with what they should be.
func (d *member) check(want map[string]string) {
	d.lab.t.Helper()
	if got := d.files(); !maps.Equal(got, want) {
		d.lab.t.Errorf("%s has %q, want %q", d.name, got, want)
	}
}

// saved is what a backup holds of a device.
type saved struct {
	dir   string
	files map[string]savedFile
}

type savedFile struct {
	data  []byte
	mtime time.Time
}

// save stops the device, copies its state and its files, and starts it again
// without any connection.
func (d *member) save() saved {
	d.lab.t.Helper()
	d.stop()
	s := saved{dir: filepath.Join(d.lab.t.TempDir(), "copy"), files: map[string]savedFile{}}
	if err := os.CopyFS(s.dir, os.DirFS(d.dir)); err != nil {
		d.lab.t.Fatal(err)
	}
	for name := range d.files() {
		s.files[name] = d.read(name)
	}
	d.start()
	return s
}

func (d *member) read(name string) savedFile {
	d.lab.t.Helper()
	data, err := d.fs.ReadFile(name)
	if err != nil {
		d.lab.t.Fatal(err)
	}
	st, err := d.fs.Lstat(name)
	if err != nil {
		d.lab.t.Fatal(err)
	}
	return savedFile{data, st.ModTime()}
}

// putBack stops the device and puts its state back to what it was, its files
// too unless they are said to stay; the caller starts it again.
func (d *member) putBack(s saved, filesToo bool) {
	d.lab.t.Helper()
	d.stop()
	if err := os.RemoveAll(d.dir); err != nil {
		d.lab.t.Fatal(err)
	}
	if err := os.CopyFS(d.dir, os.DirFS(s.dir)); err != nil {
		d.lab.t.Fatal(err)
	}
	if !filesToo {
		return
	}
	for name := range d.files() {
		if _, kept := s.files[name]; !kept {
			if err := d.fs.Remove(name); err != nil {
				d.lab.t.Fatal(err)
			}
		}
	}
	for name, f := range s.files {
		if err := d.fs.WriteFile(name, f.data, f.mtime); err != nil {
			d.lab.t.Fatal(err)
		}
	}
}

// trashed lists the contents in the trash of a device.
func (d *member) trashed() (out []string) {
	for name, e := range d.fs.Snapshot("") {
		if ok, _ := filepath.Match(brand.ReservedDir+"/trash/*/*", name); ok && e.Mode&fs.ModeDir == 0 && !e.Dir {
			out = append(out, string(e.Data))
		}
	}
	slices.Sort(out)
	return out
}
