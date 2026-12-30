package model

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/brand"
	"hlekkr/core/engine"
	"hlekkr/core/fsys"
	"hlekkr/core/identity"
	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
	"hlekkr/core/vault"
)

// A small group around an untrusted node, linked in memory: trusted devices
// with their files, and the node with its store. Messages wait in a queue, so
// that a test can stop a device in the middle of what it sends.
type station struct {
	g      *group
	name   string
	id     identity.DeviceID
	m      *Model
	fs     *brokenFS
	eng    *engine.Folder
	db     *index.DB
	dbPath string
	ring   *vault.Keyring
	vf     *vault.Folder
	conns  map[*station]*groupConn
	inbox  []groupMessage
	events []Event
	// old: speaks like version 0.14.4, which knows none of the fields the
	// purge relies on.
	old bool
}

type groupMessage struct {
	over *groupConn // the receiver's side of the link
	msg  *pb.Message
}

type groupConn struct {
	from, to *station
	peer     *groupConn
	closed   bool
	// sent keeps every message; room, when not negative, is how many more
	// go through before the link stops carrying anything.
	sent []*pb.Message
	room int
}

func (c *groupConn) DeviceID() identity.DeviceID { return c.to.id }
func (c *groupConn) RemoteAddr() string          { return "mem" }
func (c *groupConn) Close(string)                { c.closed, c.peer.closed = true, true }

func (c *groupConn) Send(m *pb.Message) error {
	if c.closed {
		return errors.New("closed")
	}
	if c.from.old {
		m = asBefore(m)
	}
	c.sent = append(c.sent, m)
	if c.room == 0 {
		return nil // lost
	}
	c.room--
	c.to.inbox = append(c.to.inbox, groupMessage{over: c.peer, msg: m})
	return nil
}

func (c *groupConn) RequestBlock(_ context.Context, req *pb.BlockRequest) (*pb.BlockResponse, error) {
	if c.closed {
		return nil, errors.New("closed")
	}
	return c.to.m.HandleBlockRequest(c.from.id, req), nil
}

// asBefore removes what version 0.14.4 does not send.
func asBefore(m *pb.Message) *pb.Message {
	m = proto.Clone(m).(*pb.Message)
	for _, f := range m.GetClusterConfig().GetFolders() {
		f.MaxSequence = nil
	}
	if u := m.GetSealedIndexUpdate(); u != nil {
		u.PrevSequence = nil
	}
	if p := m.GetVaultPurge(); p != nil {
		p.ForgetKeyIds, p.MaxSequence, p.IndexId = nil, 0, nil
	}
	return m
}

// brokenFS is a memory file system where some files cannot be read.
type brokenFS struct {
	*fsys.MemFS
	unreadable map[string]bool
	away       bool              // the disk is unplugged
	opened     func(name string) // called before a file is opened to be read
}

func (b *brokenFS) Open(name string) (fsys.File, error) {
	if b.opened != nil {
		b.opened(name)
	}
	switch {
	case b.away:
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	case b.unreadable[name]:
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrPermission}
	}
	return b.MemFS.Open(name)
}

func (b *brokenFS) Lstat(name string) (fs.FileInfo, error) {
	if b.away {
		return nil, &fs.PathError{Op: "lstat", Path: name, Err: fs.ErrNotExist}
	}
	return b.MemFS.Lstat(name)
}

type group struct {
	t       *testing.T
	now     time.Time
	dir     string // what the node stores
	node    *station
	members []identity.DeviceID // every trusted device the node knows
	trusted []*station          // those still there
}

func newGroup(t *testing.T) *group {
	t.Helper()
	g := &group{t: t, now: time.Unix(1_800_000_000, 0)}
	g.node = &station{g: g, name: "node", id: identity.ComputeID([]byte("node"), nil), conns: map[*station]*groupConn{}}
	g.node.m = New(g.node.id, "node", g.clock, Hooks{Async: func(fn func()) { fn() }, Event: g.node.record}, nil)
	g.replaceStore()
	return g
}

// replaceStore gives the node an empty store, as when its disk was lost.
func (g *group) replaceStore() {
	g.t.Helper()
	g.dir = g.t.TempDir()
	disk, err := fsys.NewBasicFS(g.dir)
	if err != nil {
		g.t.Fatal(err)
	}
	st, err := vault.OpenStore("f", filepath.Join(g.dir, "vault.db"), disk, index.Options{Synchronous: "OFF"})
	if err != nil {
		g.t.Fatal(err)
	}
	g.t.Cleanup(func() { st.Close() })
	g.node.vf = vault.NewFolder(st, g.clock, func(e vault.Event) {
		if e.Type == "vault-updated" {
			g.node.m.LocalIndexChanged("f")
		}
	})
	if len(g.members) > 0 {
		g.node.m.AddVault(FolderSpec{Engine: engine.Config{ID: "f"}, Devices: slices.Clone(g.members)}, g.node.vf)
	}
}

func (g *group) clock() time.Time { return g.now }

// pass lets time go by, with the clean-ups that every device makes meanwhile.
func (g *group) pass(d time.Duration) {
	g.t.Helper()
	for ; d > 0; d -= 6 * time.Hour {
		g.now = g.now.Add(min(d, 6*time.Hour))
		for _, s := range g.trusted {
			if err := s.eng.CleanReserved(); err != nil {
				g.t.Fatal(err)
			}
		}
	}
}

func (s *station) record(e Event) { s.events = append(s.events, e) }

// add makes a new trusted device, known to the node only.
func (g *group) add(name string, keys ...*vault.Key) *station {
	g.t.Helper()
	return g.addExcluding(name, nil, keys...)
}

// addExcluding is add for a device that leaves out the names matching these
// patterns.
func (g *group) addExcluding(name string, ignores []string, keys ...*vault.Key) *station {
	g.t.Helper()
	s := &station{g: g, name: name, id: identity.ComputeID([]byte(name), nil), conns: map[*station]*groupConn{}}
	s.ring = vault.NewKeyring("f", keys)
	s.m = New(s.id, name, g.clock, Hooks{Async: func(fn func()) { fn() }, Event: s.record,
		Keyring: func(string) *vault.Keyring { return s.ring }}, nil)
	s.m.SetDevice(Device{ID: g.node.id, Name: "node", Trust: Untrusted})
	s.fs = &brokenFS{MemFS: fsys.NewMemFS(name, g.clock), unreadable: map[string]bool{}}
	s.dbPath = filepath.Join(g.t.TempDir(), "f.db")
	db, err := index.Open(s.dbPath, index.Options{Synchronous: "OFF", Now: g.clock})
	if err != nil {
		g.t.Fatal(err)
	}
	g.t.Cleanup(func() { db.Close() })
	s.db = db
	cfg := engine.Config{ID: "f", MaxBlockParallelism: 1, Ignores: ignores}.WithDefaults()
	s.eng = engine.New(cfg, s.fs, db, s.id, g.clock, s.m.EngineEvent)
	if err := s.eng.Init(); err != nil {
		g.t.Fatal(err)
	}
	s.m.AddFolder(FolderSpec{Engine: cfg, Devices: []identity.DeviceID{g.node.id}}, s.eng)
	g.node.m.SetDevice(Device{ID: s.id, Name: name, Trust: Trusted})
	g.members = append(g.members, s.id)
	g.node.m.AddVault(FolderSpec{Engine: engine.Config{ID: "f"}, Devices: slices.Clone(g.members)}, g.node.vf)
	g.trusted = append(g.trusted, s)
	return s
}

// setKeys gives a device its keys, as when one is made or received.
func (s *station) setKeys(keys ...*vault.Key) {
	s.ring = vault.NewKeyring("f", keys)
	s.m.KeysChanged("f")
}

// connect opens a session with the node; room limits what the device can
// send in it (-1: no limit).
func (s *station) connect(room int) *groupConn {
	s.disconnect()
	node := s.g.node
	mine := &groupConn{from: s, to: node, room: room}
	theirs := &groupConn{from: node, to: s, room: -1, peer: mine}
	mine.peer = theirs
	s.conns[node], node.conns[s] = mine, theirs
	s.m.OnConnected(mine)
	node.m.OnConnected(theirs)
	return mine
}

func (s *station) disconnect() {
	node := s.g.node
	if c := s.conns[node]; c != nil {
		c.Close("")
		s.m.OnDisconnected(c, nil)
		node.m.OnDisconnected(c.peer, nil)
		delete(s.conns, node)
		delete(node.conns, s)
	}
}

func (s *station) write(name, content string) {
	s.g.t.Helper()
	s.g.now = s.g.now.Add(time.Second)
	if err := s.fs.WriteFile(name, []byte(content), s.g.now); err != nil {
		s.g.t.Fatal(err)
	}
}

// settle exchanges, scans and pulls until nothing moves any more.
func (g *group) settle() {
	g.t.Helper()
	for range 60 {
		moved := g.deliver()
		for _, s := range g.trusted {
			if s.conns[g.node] == nil {
				continue
			}
			st, err := s.eng.Scan(context.Background())
			if err != nil {
				g.t.Fatal(err)
			}
			pst, err := s.eng.Pull(context.Background(), s.m)
			if err != nil {
				g.t.Fatal(err)
			}
			s.m.CheckPurges("f")
			moved = moved || st.Changed > 0 || pst.Applied > 0
		}
		st, err := g.node.vf.Pull(context.Background(), g.node.m)
		if err != nil {
			g.t.Fatal(err)
		}
		if !g.deliver() && !moved && st.Applied == 0 {
			return
		}
	}
	g.t.Fatal("the group does not settle")
}

func (g *group) deliver() (moved bool) {
	g.t.Helper()
	all := append([]*station{g.node}, g.trusted...)
	for busy := true; busy; {
		busy = false
		for _, s := range all {
			for len(s.inbox) > 0 {
				e := s.inbox[0]
				s.inbox = s.inbox[1:]
				if e.over.closed {
					continue
				}
				if err := s.m.OnMessage(e.over, e.msg); err != nil {
					g.t.Fatal(err)
				}
				busy, moved = true, true
			}
		}
	}
	return moved
}

func (g *group) store() *vault.Store { return g.node.vf.Store() }

// kept counts the node's entries by key generation.
func (g *group) kept() map[uint32]int {
	g.t.Helper()
	files, err := g.store().LocalSince(0, 1<<30)
	if err != nil {
		g.t.Fatal(err)
	}
	out := map[uint32]int{}
	for _, sf := range files {
		env, err := vault.ParseEnvelope("f", sf)
		if err != nil {
			g.t.Fatal(err)
		}
		out[env.Generation]++
	}
	return out
}

// purges lists the purge requests a device sent in a session.
func (c *groupConn) purges() (out []*pb.VaultPurge) {
	for _, m := range c.sent {
		if p := m.GetVaultPurge(); p != nil {
			out = append(out, p)
		}
	}
	return out
}

// files lists the user's files of a device with their contents.
func (s *station) files() map[string]string {
	out := map[string]string{}
	for name, e := range s.fs.Snapshot(brand.ReservedDir) {
		if !e.Dir {
			out[name] = string(e.Data)
		}
	}
	return out
}

func content(i int) (name, text string) {
	return fmt.Sprintf("doc-%03d", i), fmt.Sprintf("content of document %d", i)
}

// After a key change and a whole resend, the old key is forgotten, with its
// entries and its blocks, and nothing else.
func TestPurgeAfterKeyChange(t *testing.T) {
	k1, k2 := mustKey(t, 1, 1), mustKey(t, 2, 5)
	g := newGroup(t)
	a := g.add("a", k1)
	const n = 30
	for i := range n {
		a.write(content(i))
	}
	c := a.connect(-1)
	g.settle()
	if got := g.kept(); got[1] != n || len(got) != 1 {
		t.Fatalf("entries on the node by key: %v", got)
	}
	a.setKeys(k1, k2)
	g.settle()
	if got := g.kept(); got[2] != n || len(got) != 1 {
		t.Fatalf("after the key change: %v", got)
	}
	if retired, _ := g.store().Retired(); len(retired) != 1 || !bytes.Equal(retired[0], k1.ID) {
		t.Fatalf("retired keys: %x", retired)
	}
	if ct, _ := g.store().Counts(); ct.Blocks != n {
		t.Fatalf("%d blocks left, want %d", ct.Blocks, n)
	}
	if p := c.purges(); len(p) != 1 {
		t.Fatalf("%d purge requests, want one", len(p))
	}
	if vp := a.m.VaultPeers("f")[0]; vp.Unreadable+vp.PurgeBlocked+vp.Tampered != 0 || vp.KeyRetired {
		t.Fatalf("seen from the device: %+v", vp)
	}
}

// The device that changes the key is lost in the middle of its resend. What
// restores from the node afterwards gets everything, the entries under the
// old key included: they are the only copies.
func TestRestoreAfterInterruptedResend(t *testing.T) {
	k1, k2 := mustKey(t, 1, 1), mustKey(t, 2, 5)
	g := newGroup(t)
	a := g.add("a", k1)
	const n = 40
	want := map[string]string{}
	for i := range n {
		name, text := content(i)
		a.write(name, text)
		want[name] = text
	}
	a.connect(-1)
	g.settle()

	// Seven files are sent again under the new key, then nothing more.
	a.disconnect()
	a.setKeys(k1, k2)
	files, err := a.db.LocalSince(0, 7)
	if err != nil {
		t.Fatal(err)
	}
	g.adopt(a, k2, files...)
	g.trusted = nil
	if got := g.kept(); got[1] != n || got[2] != 7 {
		t.Fatalf("setup: %v", got)
	}

	b := g.add("b", k1, k2)
	c := b.connect(-1)
	g.settle()
	if got := b.files(); !mapsEqual(got, want) {
		t.Fatalf("restored %d files of %d", len(got), n)
	}
	// Everything is under the new key now: only then does the old one go.
	if got := g.kept(); got[2] != n || len(got) != 1 {
		t.Fatalf("on the node after the restore: %v", got)
	}
	if len(c.purges()) == 0 {
		t.Fatal("the old key was not purged by a request")
	}
}

// sealedBlocks is a device that has these encrypted blocks.
type sealedBlocks map[string][]byte

func (s sealedBlocks) FetchSealed(_ context.Context, _ []identity.DeviceID, _ string, id []byte, _ uint32) ([]byte, error) {
	return s[string(id)], nil
}

// adopt stores entries of a device on the node, sealed with key, as if the
// device had sent them before it was lost.
func (g *group) adopt(from *station, key *vault.Key, files ...*pb.FileInfo) {
	g.t.Helper()
	blocks := sealedBlocks{}
	var sealed []*pb.SealedFile
	for _, fi := range files {
		fi = proto.Clone(fi).(*pb.FileInfo)
		for i, b := range fi.Blocks {
			data, err := from.eng.ReadBlock(fi.Name, int64(i)*index.BlockSize, b.Size, b.Hash)
			if err != nil {
				g.t.Fatal(err)
			}
			c, id, err := key.EncryptBlock(b.Hash, data)
			if err != nil {
				g.t.Fatal(err)
			}
			blocks[string(id)], b.EncryptedHash = c, id
		}
		sf, err := key.Seal(fi)
		if err != nil {
			g.t.Fatal(err)
		}
		sealed = append(sealed, sf)
	}
	if _, err := g.node.vf.ApplyRemote(from.id, key.ID, nil, sealed); err != nil {
		g.t.Fatal(err)
	}
	if st, err := g.node.vf.Pull(context.Background(), blocks); err != nil || st.Applied != len(files) {
		g.t.Fatalf("setup: %+v, %v", st, err)
	}
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// A device with a wrong key (a recovery sheet copied with one mistake) has
// nothing left to receive and no entry of its own missing on the node: it
// must not take that for having found everything again.
func TestWrongKeyPurgesNothing(t *testing.T) {
	right, wrong := mustKey(t, 1, 1), mustKey(t, 1, 2)
	g := newGroup(t)
	a := g.add("a", right)
	const n = 12
	for i := range n {
		a.write(content(i))
	}
	a.connect(-1)
	g.settle()
	a.disconnect()
	g.trusted = nil

	b := g.add("b", wrong)
	b.write("own file", "written on the restored device")
	c := b.connect(-1)
	g.settle()
	if p := c.purges(); len(p) != 0 {
		t.Fatalf("purge requested: %v", p)
	}
	files, _ := g.store().LocalSince(0, 100)
	if len(files) != n+1 {
		t.Fatalf("%d entries on the node, want %d", len(files), n+1)
	}
	if vp := b.m.VaultPeers("f")[0]; vp.Unreadable != n {
		t.Fatalf("the device does not say what it cannot read: %+v", vp)
	}

	// Even a device that asks for it gets nothing deleted.
	_, err := g.store().Purge(&pb.VaultPurge{KeepKeyId: wrong.ID, Generation: 1, ForgetKeyIds: [][]byte{right.ID},
		IndexId: g.store().IndexID(), MaxSequence: g.store().Sequence()})
	var refused vault.PurgeRefused
	if !errors.As(err, &refused) {
		t.Fatalf("purge of the only entries accepted: %v", err)
	}

	// With the right key the data is still there.
	b.setKeys(right)
	g.settle()
	if got := len(b.files()); got != n+1 {
		t.Fatalf("%d files after the right key, want %d", got, n+1)
	}
}

// Nothing is forgotten for a device of version 0.14.4, and nothing is asked
// of a node of that version, which would forget too much; files still travel
// both ways.
func TestPurgeWithEarlierVersion(t *testing.T) {
	for _, old := range []string{"device", "node"} {
		t.Run(old, func(t *testing.T) {
			k1, k2 := mustKey(t, 1, 1), mustKey(t, 2, 5)
			g := newGroup(t)
			a := g.add("a", k1)
			b := g.add("b", k1)
			a.old, b.old, g.node.old = old == "device", old == "device", old == "node"
			a.write("x", "from a")
			ca, cb := a.connect(-1), b.connect(-1)
			g.settle()
			if b.files()["x"] != "from a" {
				t.Fatalf("not synchronized: %v", b.files())
			}
			a.setKeys(k1, k2)
			b.setKeys(k1, k2)
			g.settle()
			if got := g.kept(); got[1] != 1 || got[2] != 1 {
				t.Fatalf("on the node: %v", got)
			}
			if old == "node" && len(ca.purges())+len(cb.purges()) != 0 {
				t.Fatal("purge asked of a node that would delete the entries of every other key")
			}
			b.write("y", "from b")
			g.settle()
			if a.files()["y"] != "from b" {
				t.Fatalf("not synchronized after the key change: %v", a.files())
			}

			// Up to date, they finish the job.
			a.disconnect()
			b.disconnect()
			a.old, b.old, g.node.old = false, false, false
			a.connect(-1)
			g.settle()
			if got := g.kept(); got[1] != 0 || got[2] != 2 {
				t.Fatalf("after the update: %v", got)
			}
		})
	}
}

// A device that read the index of the node before it noted what the node
// holds reads it once more, from the start, and then only what is new.
func TestNodeReadAgainOnceAfterUpdate(t *testing.T) {
	k1 := mustKey(t, 1, 1)
	g := newGroup(t)
	a, b := g.add("a", k1), g.add("b", k1)
	g.node.old = true
	a.write("x", "one")
	a.connect(-1)
	b.connect(-1)
	g.settle()
	if _, _, noted, err := b.db.NodeRead(g.node.id); err != nil || noted {
		t.Fatalf("index of an earlier version counted as noted (%v)", err)
	}
	b.disconnect()
	g.node.old = false
	resends := func(c *groupConn) (n int) {
		for _, m := range c.sent {
			for _, f := range m.GetClusterConfig().GetFolders() {
				if f.Resend {
					n++
				}
			}
		}
		return n
	}
	c := b.connect(-1)
	g.settle()
	if idx, seq, noted, err := b.db.NodeRead(g.node.id); err != nil || !noted || !bytes.Equal(idx, g.store().IndexID()) || seq != g.store().Sequence() {
		t.Fatalf("not read again: noted=%v seq=%d err=%v", noted, seq, err)
	}
	if resends(c) != 1 {
		t.Fatalf("index asked again %d times, want once", resends(c))
	}
	c = b.connect(-1)
	g.settle()
	if resends(c) != 0 {
		t.Fatal("index asked again in a later session")
	}
}

// An update that never arrived is noticed at the next one, and asked again:
// on the device, what it missed is received; until then no purge can rely on
// what it knows.
func TestMissedUpdateIsAskedAgain(t *testing.T) {
	k1 := mustKey(t, 1, 1)
	g := newGroup(t)
	a, b := g.add("a", k1), g.add("b", k1)
	a.connect(-1)
	b.connect(-1)
	a.write("x", "one")
	g.settle()

	// The node's next update to b is lost.
	toB := g.node.conns[b]
	toB.room = 0
	a.write("y", "two")
	g.settle()
	toB.room = -1
	if _, ok := b.files()["y"]; ok {
		t.Fatal("setup: the update was not lost")
	}
	a.write("z", "three")
	g.settle()
	if got := b.files(); got["y"] != "two" || got["z"] != "three" {
		t.Fatalf("missed update not recovered: %v", got)
	}

	// The same from a device to the node.
	toNode := a.conns[g.node]
	toNode.room = 0
	a.write("v", "four")
	g.settle()
	toNode.room = -1
	a.write("w", "five")
	g.settle()
	if ct, _ := g.store().Counts(); ct.Entries != 5 {
		t.Fatalf("the node holds %d entries, want 5", ct.Entries)
	}
}

// The two sides of a conflict are on the node under different keys: the
// author of the one under the old key is gone. Both are taken, one after the
// other, and end as a conflict like any other.
func TestConflictAcrossKeysIsTaken(t *testing.T) {
	k1, k2 := mustKey(t, 1, 1), mustKey(t, 2, 5)
	g := newGroup(t)
	lost, b := g.add("lost", k1), g.add("b", k1)
	lost.connect(-1)
	b.connect(-1)
	b.write("doc", "base")
	g.settle()
	b.disconnect()
	lost.write("doc", "last work of the lost device")
	g.settle()
	lost.disconnect()
	g.trusted = []*station{b}

	b.write("doc", "work of b")
	if _, err := b.eng.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	b.setKeys(k1, k2)
	// The entry under the new key reaches the node before b reads the other.
	fi, err := b.db.Local("doc")
	if err != nil {
		t.Fatal(err)
	}
	g.adopt(b, k2, fi)
	b.connect(-1)
	g.settle()

	var texts []string
	for _, text := range b.files() {
		texts = append(texts, text)
	}
	slices.Sort(texts)
	if !slices.Equal(texts, []string{"last work of the lost device", "work of b"}) {
		t.Fatalf("contents after the conflict: %q", texts)
	}
	if got := g.kept(); got[1] != 0 || got[2] != 2 {
		t.Fatalf("on the node: %v", got)
	}
}

// The same with a device that has neither side: it takes the one under the
// current key first, then the other.
func TestConflictAcrossKeysOnNewDevice(t *testing.T) {
	k1, k2 := mustKey(t, 1, 1), mustKey(t, 2, 5)
	g := newGroup(t)
	x, y := g.add("x", k1), g.add("y", k2)
	x.write("doc", "side x")
	y.write("doc", "side y")
	for _, s := range []*station{x, y} {
		if _, err := s.eng.Scan(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	fx, _ := x.db.Local("doc")
	fy, _ := y.db.Local("doc")
	g.adopt(x, k1, fx)
	g.adopt(y, k2, fy)
	g.trusted = nil

	b := g.add("b", k1, k2)
	b.connect(-1)
	g.settle()
	var texts []string
	for _, text := range b.files() {
		texts = append(texts, text)
	}
	slices.Sort(texts)
	if !slices.Equal(texts, []string{"side x", "side y"}) {
		t.Fatalf("contents: %q", texts)
	}
	if got := g.kept(); got[1] != 0 {
		t.Fatalf("on the node: %v", got)
	}
}

// Entries under a key superseded too long ago are not taken any more. They
// are not deleted either: the device says how many there are.
func TestEntriesOfAnOldKeyAreKeptAndCounted(t *testing.T) {
	k1, k2, foreign := mustKey(t, 1, 1), mustKey(t, 2, 5), mustKey(t, 1, 9)
	g := newGroup(t)
	a, late := g.add("a", k1), g.add("late", k1)
	a.write("x", "one")
	a.connect(-1)
	late.connect(-1)
	g.settle()
	late.disconnect()
	// The node does not purge: it still is of an earlier version.
	a.disconnect()
	g.node.old = true
	a.connect(-1)
	a.setKeys(k1, k2)
	g.settle()

	late.write("y", "two")
	if _, err := late.eng.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	fy, err := late.db.Local("y")
	if err != nil {
		t.Fatal(err)
	}
	a.disconnect()
	g.adopt(late, k1, fy)
	g.adopt(late, foreign, fy)
	g.pass(SupersededKeyGrace + time.Hour)
	g.node.old = false
	c := a.connect(-1)
	g.settle()
	if _, ok := a.files()["y"]; ok {
		t.Fatal("entry under a superseded key accepted")
	}
	if len(c.purges()) != 0 {
		t.Fatalf("purge requested: %v", c.purges())
	}
	if vp := a.m.VaultPeers("f")[0]; vp.PurgeBlocked != 1 || vp.Unreadable != 1 {
		t.Fatalf("seen from the device: %+v", vp)
	}
	if got := g.kept(); got[1] != 3 || got[2] != 1 {
		t.Fatalf("on the node: %v", got)
	}

	// Its author receives the new key and sends the file again: nothing is
	// left that exists under the old key only.
	late.setKeys(k1, k2)
	late.connect(-1)
	g.settle()
	if got := a.files()["y"]; got != "two" {
		t.Fatalf("file sent again under the new key: %q", got)
	}
	if vp := a.m.VaultPeers("f")[0]; vp.PurgeBlocked != 0 || vp.Unreadable != 1 {
		t.Fatalf("seen from the device at the end: %+v", vp)
	}
	if got := g.kept(); got[1] != 1 || got[2] != 2 {
		t.Fatalf("on the node at the end: %v", got)
	}
}

// What a device leaves aside, because the key was replaced too long ago, is
// still there for a new device that has both keys (docs/UNTRUSTED-NODE.md):
// restored from a recovery sheet, it gives it back to everyone.
func TestNewDeviceTakesTheEntriesOfAnOldKey(t *testing.T) {
	k1, k2 := mustKey(t, 1, 1), mustKey(t, 2, 5)
	g := newGroup(t)
	a, lost := g.add("a", k1), g.add("lost", k1)
	a.write("x", "one")
	a.connect(-1)
	g.settle()
	// The node does not purge: it still is of an earlier version.
	a.disconnect()
	g.node.old = true
	a.connect(-1)
	a.setKeys(k1, k2)
	g.settle()
	a.disconnect()
	lost.write("y", "two")
	lost.connect(-1)
	g.settle()
	lost.disconnect()

	g.pass(SupersededKeyGrace + time.Hour)
	g.node.old = false
	a.connect(-1)
	g.settle()
	if _, ok := a.files()["y"]; ok || a.m.VaultPeers("f")[0].PurgeBlocked != 1 {
		t.Fatalf("setup: %+v", a.m.VaultPeers("f")[0])
	}

	restored := g.add("restored", k1, k2)
	restored.connect(-1)
	g.settle()
	for _, s := range []*station{restored, a} {
		if got := s.files(); len(got) != 2 || got["y"] != "two" {
			t.Fatalf("on %s: %v", s.name, got)
		}
	}
	if got := g.kept(); got[2] != 2 || len(got) != 1 || a.m.VaultPeers("f")[0].PurgeBlocked != 0 {
		t.Fatalf("on the node by generation of the key: %v", got)
	}
}

// A key received while the node is away has its index read again at the next
// connection, even if this device was restarted in between.
func TestKeyReceivedWhileNodeIsAway(t *testing.T) {
	k1, k2 := mustKey(t, 1, 1), mustKey(t, 2, 5)
	g := newGroup(t)
	a, b := g.add("a", k1), g.add("b", k1)
	a.write("x", "one")
	a.connect(-1)
	b.connect(-1)
	g.settle()
	a.setKeys(k1, k2)
	a.write("y", "two")
	g.settle()
	if vp := b.m.VaultPeers("f")[0]; vp.Unreadable != 2 {
		t.Fatalf("b reads what it cannot: %+v", vp)
	}
	b.disconnect()
	b.setKeys(k1, k2)
	b.connect(-1)
	g.settle()
	if got := b.files(); got["y"] != "two" {
		t.Fatalf("entries read before the key came were not read again: %v", got)
	}
	if vp := b.m.VaultPeers("f")[0]; vp.Unreadable != 0 {
		t.Fatalf("still counted as unreadable: %+v", vp)
	}
}

// A file that cannot be read when its entry is sealed is not forgotten: it is
// reported, does not hold back the others, and goes once it can be read.
func TestUnreadableFileIsSentLater(t *testing.T) {
	k1 := mustKey(t, 1, 1)
	g := newGroup(t)
	a := g.add("a", k1)
	a.write("1-before", "1")
	a.write("2-locked", "2")
	a.write("3-after", "3")
	if _, err := a.eng.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	a.fs.unreadable["2-locked"] = true
	a.connect(-1)
	g.deliver()
	if _, err := g.node.vf.Pull(context.Background(), g.node.m); err != nil {
		t.Fatal(err)
	}
	if ct, _ := g.store().Counts(); ct.Entries != 2 {
		t.Fatalf("the node holds %d entries, want the two readable ones", ct.Entries)
	}
	list := a.m.Unannounced("f")
	if len(list) != 1 || list[0].Name != "2-locked" {
		t.Fatalf("files reported as not sent: %+v", list)
	}

	// Another session: the node asks for what follows the last entry it
	// got, which is after the locked one.
	a.connect(-1)
	g.deliver()
	if list := a.m.Unannounced("f"); len(list) != 1 {
		t.Fatalf("forgotten in the next session: %+v", list)
	}
	a.fs.unreadable["2-locked"] = false
	g.now = g.now.Add(unsentRetry)
	a.m.CheckPurges("f")
	g.deliver()
	if _, err := g.node.vf.Pull(context.Background(), g.node.m); err != nil {
		t.Fatal(err)
	}
	if ct, _ := g.store().Counts(); ct.Entries != 3 {
		t.Fatalf("the node holds %d entries, want 3", ct.Entries)
	}
	if list := a.m.Unannounced("f"); len(list) != 0 {
		t.Fatalf("still reported: %+v", list)
	}
}

// A message of a session that was replaced changes nothing.
func TestUpdateOfReplacedSessionIsIgnored(t *testing.T) {
	k1 := mustKey(t, 1, 1)
	g := newGroup(t)
	a := g.add("a", k1)
	first := a.connect(-1)
	g.settle()
	a.write("x", "one")
	if _, err := a.eng.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	late := g.node.inbox
	g.node.inbox = nil
	if len(late) == 0 {
		t.Fatal("setup: nothing in flight")
	}
	a.connect(-1)
	for _, e := range late {
		if e.over != first.peer {
			t.Fatal("setup: message of another session")
		}
		if err := g.node.m.OnMessage(e.over, e.msg); err != nil {
			t.Fatal(err)
		}
	}
	if _, seq, _ := g.store().RemoteState(a.id); seq != 0 {
		t.Fatalf("update of the replaced session recorded up to %d", seq)
	}
	g.settle()
	if ct, _ := g.store().Counts(); ct.Entries != 1 {
		t.Fatalf("the node holds %d entries, want 1", ct.Entries)
	}
}

// A block damaged on the node's disk is not served, shows as a problem of the
// node for as long as no device can give it again, then comes back.
func TestDamagedBlockIsAskedAgain(t *testing.T) {
	k1 := mustKey(t, 1, 1)
	g := newGroup(t)
	a, b := g.add("a", k1), g.add("b", k1)
	a.write("x", "content")
	a.connect(-1)
	g.settle()
	a.disconnect()

	sf, err := g.store().LocalSince(0, 1)
	if err != nil || len(sf) != 1 {
		t.Fatalf("setup: %v", err)
	}
	env, err := vault.ParseEnvelope("f", sf[0])
	if err != nil {
		t.Fatal(err)
	}
	id := hex.EncodeToString(env.Blocks[0].Id)
	if err := os.WriteFile(filepath.Join(g.dir, "blocks", id[:2], id), []byte("rust"), 0o600); err != nil {
		t.Fatal(err)
	}
	damaged := func() int {
		c, err := g.store().Counts()
		if err != nil {
			t.Fatal(err)
		}
		return c.Damaged
	}
	b.connect(-1)
	g.settle()
	if len(b.files()) != 0 || damaged() != 1 {
		t.Fatalf("files %v, %d damaged blocks", b.files(), damaged())
	}
	if n := g.node.count("vault-block-corrupt"); n != 1 {
		t.Fatalf("reported %d times, want once", n)
	}
	a.connect(-1)
	g.settle()
	if b.files()["x"] != "content" || damaged() != 0 {
		t.Fatalf("files %v, %d damaged blocks", b.files(), damaged())
	}
}

// Whether a node can forget a key is looked at after every pull, for as long
// as the first backup lasts: this must not cost more in a larger folder. Here
// the node lacks the file that comes last, and another device sends its own.
func TestLookingForAPurgeDoesNotReadTheFolder(t *testing.T) {
	k1 := mustKey(t, 1, 1)
	g := newGroup(t)
	a, b := g.add("a", k1), g.add("b", k1)
	const files = 300
	for i := range files {
		name, text := content(i)
		a.write(name, text)
	}
	a.write("last", "cannot be read")
	if _, err := a.eng.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	a.fs.unreadable["last"] = true
	a.connect(-1)
	g.settle()
	b.write("other", "from b")
	b.connect(-1)
	g.settle()
	if ct, err := g.store().Counts(); err != nil || ct.Entries != files+1 {
		t.Fatalf("the node holds %+v, %v", ct, err)
	}
	made := testing.AllocsPerRun(5, func() {
		a.m.nodeChanged("f", g.node.id) // as after each message of the node
		a.m.CheckPurges("f")
	})
	if made > files {
		t.Errorf("%.0f allocations each time, for %d files that the node holds under the current key", made, files)
	}
}

func (s *station) count(event string) (n int) {
	for _, e := range s.events {
		if e.Type == event {
			n++
		}
	}
	return n
}
