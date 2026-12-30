package model

import (
	"encoding/binary"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/engine"
	"hlekkr/core/fsys"
	"hlekkr/core/identity"
	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
	"hlekkr/core/vault"
)

// ------------------------------------------------------------ configurations

// A peer goes by the last configuration it reads: one that was being made
// when a folder was added does not arrive after the one that lists it.
func TestConfigurationsGoInOrder(t *testing.T) {
	l := newLab(t)
	a, b := l.add("a", Trusted), l.add("b", Trusted)
	away := false
	b.hooks = func(h *Hooks) {
		h.GroupStatements = func() []*pb.SignedStatement {
			if away {
				away = false
				b.open()
			}
			return nil
		}
	}
	l.share()
	b.m.RemoveFolder("f")
	b.close()
	away = true
	a.connect(b)
	a.write("from a", "one")
	b.write("from b", "two")
	l.settle()
	want := map[string]string{"from a": "one", "from b": "two"}
	a.check(want)
	b.check(want)
}

// deafConn is a connection to a device that does not read any more.
type deafConn struct {
	PeerConn
	id     identity.DeviceID
	closed chan struct{}
}

func (c *deafConn) DeviceID() identity.DeviceID { return c.id }
func (c *deafConn) RemoteAddr() string          { return "deaf" }
func (c *deafConn) Close(string)                {}
func (c *deafConn) Send(*pb.Message) error      { <-c.closed; return errors.New("closed") }

// A device that no longer reads what it is sent holds up nobody: neither the
// one that connects to it, nor a change of settings, which every other one
// waits behind.
func TestDeviceThatDoesNotReadBlocksNobody(t *testing.T) {
	l := newLab(t)
	a, b := l.add("a", Trusted), l.add("b", Trusted)
	a.hooks = func(h *Hooks) { h.Async = func(fn func()) { go fn() } }
	a.with = []*member{b}
	a.start()
	conn := &deafConn{id: b.id, closed: make(chan struct{})}
	defer close(conn.closed)
	done := make(chan string)
	go func() {
		defer close(done)
		a.m.OnConnected(conn)
		done <- "connection"
		a.m.RemoveFolder("f")
		done <- "folder removed"
		a.m.AddFolder(FolderSpec{Engine: engine.Config{ID: "f"}, Devices: []identity.DeviceID{b.id}}, a.eng)
		done <- "folder added"
		a.m.SetHeld("f", true)
		a.m.SetHeld("f", false)
		done <- "folder held"
		a.m.SetSizeLimit("f", 1<<20)
		done <- "size limit"
		a.m.LocalIndexChanged("f")
		done <- "index"
		a.m.ResendClusterConfig()
		a.m.Broadcast(&pb.Message{}, identity.DeviceID{})
		done <- "group"
	}()
	last := "nothing"
	for {
		select {
		case step, ok := <-done:
			if !ok {
				return
			}
			last = step
		case <-time.After(20 * time.Second):
			t.Fatalf("blocked after: %s", last)
		}
	}
}

// orderConn notes the broadcasts it is given, some slower than the others.
type orderConn struct {
	PeerConn
	id  identity.DeviceID
	mu  sync.Mutex
	got []int
}

func (c *orderConn) DeviceID() identity.DeviceID { return c.id }
func (c *orderConn) RemoteAddr() string          { return "order" }
func (c *orderConn) Close(string)                {}
func (c *orderConn) Send(m *pb.Message) error {
	if m.GetDeviceRevoke() == nil {
		return nil
	}
	i := int(binary.BigEndian.Uint32(m.GetDeviceRevoke().Statement.Body))
	if i%7 == 0 {
		time.Sleep(time.Millisecond)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.got = append(c.got, i)
	return nil
}

// A revocation and the announcement that lifts it are broadcast one after the
// other: a device that got the second one first would refuse it, and keep the
// first.
func TestBroadcastsGoInOrder(t *testing.T) {
	l := newLab(t)
	a, b, c := l.add("a", Trusted), l.add("b", Trusted), l.add("c", Trusted)
	a.hooks = func(h *Hooks) { h.Async = func(fn func()) { go fn() } }
	a.with = []*member{b, c}
	a.start()
	conns := []*orderConn{{id: b.id}, {id: c.id}}
	for _, conn := range conns {
		a.m.OnConnected(conn)
	}
	const n = 300
	var want []int
	for i := range n {
		st := &pb.SignedStatement{Body: binary.BigEndian.AppendUint32(nil, uint32(i))}
		a.m.Broadcast(&pb.Message{Body: &pb.Message_DeviceRevoke{DeviceRevoke: &pb.DeviceRevoke{Statement: st}}}, identity.DeviceID{})
		want = append(want, i)
	}
	for _, conn := range conns {
		for end := time.Now().Add(20 * time.Second); ; time.Sleep(time.Millisecond) {
			conn.mu.Lock()
			got := slices.Clone(conn.got)
			conn.mu.Unlock()
			if len(got) < n && time.Now().Before(end) {
				continue
			}
			if !slices.Equal(got, want) {
				t.Errorf("%d of %d broadcasts, in this order: %v", len(got), n, got)
			}
			break
		}
	}
}

// What a configuration says of the group is applied before anything else is
// taken from it: a device it revokes must not get the folder keys that come
// with it from here.
func TestRevocationsComeBeforeKeys(t *testing.T) {
	l := newLab(t)
	a, b := l.add("a", Trusted), l.add("b", Trusted)
	applied, taken := false, false
	b.hooks = func(h *Hooks) {
		h.Statements = func(identity.DeviceID, []*pb.SignedStatement) {
			b.reopen(nil) // as when a revoked device had the folder
			applied = true
		}
		h.FolderKeys = func(identity.DeviceID, string, []*pb.FolderKey, uint32) {
			taken = true
			if !applied {
				t.Error("keys taken before the statements were applied")
			}
		}
	}
	a.hooks = func(h *Hooks) {
		h.GroupStatements = func() []*pb.SignedStatement { return []*pb.SignedStatement{{Body: []byte("x")}} }
		h.KeysFor = func(identity.DeviceID, string) ([]*pb.FolderKey, uint32) {
			return []*pb.FolderKey{{Generation: 2, Key: []byte("k")}}, 2
		}
	}
	l.share()
	a.connect(b)
	for b.deliverOne(a) {
	}
	if !taken {
		t.Error("keys not taken")
	}
}

// A folder listed under what cannot be an ID is not one: it would name the
// files of a database, and be a part of the addresses of the local API.
func TestListedFoldersAreChecked(t *testing.T) {
	l := newLab(t)
	a, b := l.add("a", Trusted), l.add("b", Trusted)
	b.start()
	conn := &labConn{from: b, to: a}
	conn.peer = &labConn{from: a, to: b, peer: conn}
	b.m.OnConnected(conn)
	label := "Photos\x1b[2J\r\n" + strings.Repeat("é", 1<<20)
	folders := []*pb.ClusterFolder{{Id: "good", Label: label}}
	for _, id := range []string{"", "..", "../config", "a/b", "a b", "é", "x\x00", strings.Repeat("x", 65)} {
		folders = append(folders, &pb.ClusterFolder{Id: id})
	}
	if err := b.m.OnMessage(conn, &pb.Message{Body: &pb.Message_ClusterConfig{ClusterConfig: &pb.ClusterConfig{Folders: folders}}}); err != nil {
		t.Fatal(err)
	}
	offers := b.m.Offered()
	if len(offers) != 1 || offers[0].ID != "good" {
		t.Fatalf("offered: %d folders, %.200q", len(offers), offers)
	}
	if got := offers[0].Label; len(got) > 1<<10 || strings.ContainsAny(got, "\x1b\r\n") || !strings.HasPrefix(got, "Photos") {
		t.Fatalf("label of %d bytes: %.40q", len(got), got)
	}
	for _, e := range b.events {
		if len(e.Message) > 1<<10 || e.Type == "folder-offered" && e.Folder != "good" {
			t.Errorf("event %s of folder %q, message of %d bytes", e.Type, e.Folder, len(e.Message))
		}
	}
}

// What a device lists stays in memory as long as its session.
func TestFoldersListedWithoutEnd(t *testing.T) {
	l := newLab(t)
	a, b := l.add("a", Trusted), l.add("b", Trusted)
	b.start()
	conn := &labConn{from: b, to: a}
	conn.peer = &labConn{from: a, to: b, peer: conn}
	b.m.OnConnected(conn)
	cc := &pb.ClusterConfig{Shared: &pb.FolderList{}}
	for i := range 50_000 {
		id := fmt.Sprintf("f%d", i)
		cc.Folders = append(cc.Folders, &pb.ClusterFolder{Id: id})
		cc.Shared.Ids = append(cc.Shared.Ids, id)
	}
	if err := b.m.OnMessage(conn, &pb.Message{Body: &pb.Message_ClusterConfig{ClusterConfig: cc}}); err != nil {
		t.Fatal(err)
	}
	p := b.m.peers[a.id]
	if n := len(p.listed); n != 10_000 || len(p.shared) != n || len(b.m.Offered()) != n || len(b.events) > n+100 {
		t.Errorf("%d folders kept, %d shared, %d offered, %d events", n, len(p.shared), len(b.m.Offered()), len(b.events))
	}
}

// ------------------------------------------------------------------- updates

// What comes while a folder is not there (its settings change, the network
// is not allowed for it) is asked again, and not taken for received because
// what comes after it is.
func TestUpdatesWhileTheFolderIsAway(t *testing.T) {
	for _, old := range []bool{false, true} {
		for _, away := range []struct {
			name string
			do   func(d *member, meanwhile func())
		}{
			{"registered again", (*member).reopen},
			{"held", func(d *member, meanwhile func()) {
				d.m.SetHeld("f", true)
				meanwhile()
				d.m.SetHeld("f", false)
			}},
		} {
			name := away.name
			if old {
				name += ", sender of version 0.14.4"
			}
			t.Run(name, func(t *testing.T) {
				l := newLab(t)
				a, b := l.add("a", Trusted), l.add("b", Trusted)
				a.old = old
				back := false
				b.hooks = func(h *Hooks) {
					h.KeysFor = func(_ identity.DeviceID, folder string) ([]*pb.FolderKey, uint32) {
						if folder == "another" && back {
							// The folder is there again, but a is not told yet.
							back = false
							b.deliverOne(a)
						}
						return nil, 0
					}
				}
				l.share()
				b.addAnother()
				a.connect(b)
				l.settle()
				want := map[string]string{}
				for _, name := range []string{"one", "two", "three", "four", "five"} {
					a.write(name, name)
					a.scan() // one update for each
					want[name] = name
				}
				b.deliverOne(a)
				away.do(b, func() { b.deliverOne(a); b.deliverOne(a); back = true })
				if back {
					t.Fatal("setup: nothing came before the configuration")
				}
				l.settle()
				b.check(want)

				// In the next session too, everything is known to be there.
				a.connect(b)
				l.settle()
				b.check(want)
				a.check(want)
			})
		}
	}
}

// addAnother registers a second folder, which is before "f" in what the
// others are told.
func (d *member) addAnother() {
	d.lab.t.Helper()
	db, err := index.Open(filepath.Join(d.lab.t.TempDir(), "another.db"), index.Options{Synchronous: "OFF"})
	if err != nil {
		d.lab.t.Fatal(err)
	}
	d.lab.t.Cleanup(func() { db.Close() })
	cfg := engine.Config{ID: "another"}.WithDefaults()
	spec := FolderSpec{Engine: cfg}
	for _, o := range d.with {
		spec.Devices = append(spec.Devices, o.id)
	}
	d.m.AddFolder(spec, engine.New(cfg, fsys.NewMemFS("another", d.clock), db, d.id, d.clock, d.m.EngineEvent))
}

// updateOf is an update of a's index, with an entry that is refused when it
// is recorded: the event of the refusal tells when.
func updateOf(a *member, seq, version uint64) *pb.Message {
	return &pb.Message{Body: &pb.Message_IndexUpdate{IndexUpdate: &pb.IndexUpdate{
		Folder: "f", IndexId: a.eng.DB().IndexID(), PrevSequence: proto.Uint64(0),
		Files: []*pb.FileInfo{
			{Name: "../refused", Sequence: seq},
			{Name: "link", Type: pb.FileType_SYMLINK, SymlinkTarget: "x", Sequence: seq + 1,
				Version: &pb.Vector{Counters: []*pb.Counter{{Id: 7, Value: version}}}},
		},
	}}}
}

// whileRecording has something done in the middle of the recording of an
// update by b. It goes on in the background when it has to wait for its end.
func whileRecording(t *testing.T, b *member, do func()) (wait func()) {
	var started atomic.Bool
	done := make(chan struct{})
	record := b.m.hooks.Event
	b.m.hooks.Event = func(e Event) {
		record(e)
		if e.Type != string(engine.EventRemoteRejected) || !started.CompareAndSwap(false, true) {
			return
		}
		go func() { defer close(done); do() }()
		select {
		case <-done:
		case <-time.After(200 * time.Millisecond):
		}
	}
	return func() {
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			t.Fatal("still waiting for the update")
		}
	}
}

// What is left of a session that was replaced does not come over what the
// next one brought.
func TestUpdateOfAReplacedSession(t *testing.T) {
	l := newLab(t)
	a, b := l.add("a", Trusted), l.add("b", Trusted)
	l.share()
	a.connect(b)
	l.settle()
	before := b.conns[a]
	wait := whileRecording(t, b, func() {
		a.connect(b)
		if err := b.m.OnMessage(b.conns[a], updateOf(a, 50, 2)); err != nil {
			t.Error(err)
		}
	})
	if err := b.m.OnMessage(before, updateOf(a, 10, 1)); err != nil {
		t.Fatal(err)
	}
	wait()
	fi, err := b.eng.DB().Remote(a.id, "link")
	if err != nil || fi.GetVersion().GetCounters()[0].Value != 2 {
		t.Fatalf("kept: %v (%v)", fi, err)
	}
	if err := b.m.OnMessage(before, updateOf(a, 60, 3)); err != nil {
		t.Fatal(err)
	}
	if fi, err := b.eng.DB().Remote(a.id, "link"); err != nil || fi.GetVersion().GetCounters()[0].Value != 2 {
		t.Fatalf("kept: %v (%v)", fi, err)
	}
}

// A folder stopped while an update of its index is recorded concerns nobody
// else: the session goes on, for the others, and for it once it is back.
func TestFolderStoppedWhileAnUpdateIsRecorded(t *testing.T) {
	l := newLab(t)
	a, b := l.add("a", Trusted), l.add("b", Trusted)
	l.share()
	a.connect(b)
	l.settle()
	wait := whileRecording(t, b, func() { b.m.RemoveFolder("f"); b.close() })
	if err := b.m.OnMessage(b.conns[a], updateOf(a, 10, 1)); err != nil {
		t.Fatalf("the session ends: %v", err)
	}
	wait()
	if b.conns[a].closed {
		t.Fatal("the session was closed")
	}
	b.open()
	a.write("x", "one")
	l.settle()
	b.check(map[string]string{"x": "one"})
}

// Nothing stays of a device that is removed while its index comes: what only
// it had would be waited for for good.
func TestDeviceRemovedWhileItsIndexIsRecorded(t *testing.T) {
	l := newLab(t)
	a, b := l.add("a", Trusted), l.add("b", Trusted)
	l.share()
	a.connect(b)
	l.settle()
	wait := whileRecording(t, b, func() { b.m.RemoveDevice(a.id) })
	if err := b.m.OnMessage(b.conns[a], updateOf(a, 10, 1)); err != nil {
		t.Fatal(err)
	}
	wait()
	b.nothingOf(a)
}

// nothingOf checks that nothing is known of the index of a device any more,
// nor waited for from it.
func (d *member) nothingOf(o *member) {
	d.lab.t.Helper()
	if n, err := d.eng.DB().RemoteCount(o.id); err != nil || n != 0 {
		d.lab.t.Errorf("%s keeps %d entries of %s (%v)", d.name, n, o.name, err)
	}
	if devices, err := d.eng.DB().RemoteDevices(); err != nil || slices.Contains(devices, o.id) {
		d.lab.t.Errorf("%s keeps the index of %s (%v)", d.name, o.name, err)
	}
	if n, _, _, err := d.eng.DB().NeedTotals(); err != nil || n != 0 {
		d.lab.t.Errorf("%s waits for %d files (%v)", d.name, n, err)
	}
}

// What was sealed for a node before it is told of the next folder key does not
// go after: it would take it for another index, and forget the one it has.
func TestUpdateReadyWhenTheKeyChanges(t *testing.T) {
	for _, old := range []bool{false, true} {
		l := newLab(t)
		a, b, node := l.add("a", Trusted), l.add("b", Trusted), l.add("node", Untrusted)
		node.old = old
		l.share()
		want := map[string]string{"x": "one", "y": "two"}
		for name, content := range want {
			a.write(name, content)
		}
		a.scan()
		ring := vault.NewKeyring("f", []*vault.Key{l.key, mustKey(t, 2, 2)})
		a.fs.opened = func() {
			a.fs.opened = nil
			a.ring, b.ring = ring, ring
			a.m.KeysChanged("f")
		}
		a.connect(node)
		l.settle()
		a.stop()
		b.connect(node)
		l.settle()
		b.check(want)
	}
}

// Up to version 0.14.4, a configuration made before a change of the folder key
// can arrive after the first entries sealed with the new one: it does not have
// the node forget them.
func TestLateConfigurationOfAnEarlierVersion(t *testing.T) {
	l := newLab(t)
	a, node := l.add("a", Trusted), l.add("node", Untrusted)
	a.old = true
	l.share()
	a.connect(node)
	late := proto.CloneOf(a.conns[node].queue[0])
	if late.GetClusterConfig() == nil {
		t.Fatal("setup: not a configuration")
	}
	a.write("x", "one")
	l.settle()

	a.ring = vault.NewKeyring("f", []*vault.Key{l.key, mustKey(t, 2, 2)})
	a.m.KeysChanged("f")
	for node.deliverOne(a) {
	}
	if err := node.m.OnMessage(node.conns[a], late); err != nil {
		t.Fatal(err)
	}
	a.write("y", "two")
	l.settle()
	files, err := node.vf.Store().LocalSince(0, 100)
	if err != nil {
		t.Fatal(err)
	}
	current := 0
	for _, sf := range files {
		if env, err := vault.ParseEnvelope("f", sf); err != nil {
			t.Fatal(err)
		} else if env.Generation == 2 {
			current++
		}
	}
	if current != 2 {
		t.Fatalf("%d entries under the new key on the node, want 2", current)
	}
}

// ---------------------------------------------------------------------- sides

// A device that no longer shares a folder gives nothing any more: what only
// it had is not waited for, and its changes do not stand in the way of those
// of the others.
func TestDeviceNoLongerSharingAFolder(t *testing.T) {
	l := newLab(t)
	a, b, c := l.add("a", Trusted), l.add("b", Trusted), l.add("c", Trusted)
	l.share()
	b.connect(a, c)
	a.write("doc", "base")
	l.settle()
	b.disconnect(c)
	c.write("doc", "from c")
	c.write("only c has it", "x")
	c.scan()
	b.connect(c)
	l.deliver()
	c.stop() // before b gets the files

	b.shareWith(a)
	b.nothingOf(c)
	a.write("doc", "from a")
	l.settle()
	b.check(map[string]string{"doc": "from a"})
}

// The two devices share a folder with each other, or nothing is exchanged:
// each side can tell when the other does not.
func TestShareOnOneSide(t *testing.T) {
	l := newLab(t)
	a, b, old := l.add("a", Trusted), l.add("b", Trusted), l.add("old", Trusted)
	old.old = true
	b.with, old.with = []*member{a, old}, []*member{b}
	a.start()
	b.start()
	old.start()
	b.connect(a, old)
	l.settle()
	if got := b.m.OneSided("f"); !slices.Equal(got, []identity.DeviceID{a.id}) {
		t.Fatalf("shared without return with %v", got)
	}
	if got := a.m.OfferedBy("f"); !slices.Equal(got, []identity.DeviceID{b.id}) {
		t.Fatalf("offered by %v", got)
	}
	count := 0
	for _, e := range a.events {
		if e.Type == "share-one-sided" && e.Folder == "f" && e.Device == b.id.String() {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("told %d times", count)
	}
	// It is still so while one of them is away: a phone that comes back every
	// quarter of an hour is not a new problem each time.
	b.disconnect(a)
	if got := b.m.OneSided("f"); !slices.Equal(got, []identity.DeviceID{a.id}) {
		t.Fatalf("once it has left, shared without return with %v", got)
	}
	if got := a.m.OfferedBy("f"); !slices.Equal(got, []identity.DeviceID{b.id}) {
		t.Fatalf("once it has left, offered by %v", got)
	}
	// What it said before is no answer to a new share.
	b.shareWith(old)
	b.shareWith(a, old)
	if got := b.m.OneSided("f"); len(got) != 0 {
		t.Fatalf("shared again while it is away, without return with %v", got)
	}
	b.connect(a)
	l.settle()
	if got := b.m.OneSided("f"); !slices.Equal(got, []identity.DeviceID{a.id}) {
		t.Fatalf("once it has answered, shared without return with %v", got)
	}

	// A device of version 0.14.4 does not say what it shares: a folder that
	// it does not list may only be waiting for its network.
	old.shareWith()
	l.settle()
	if got := b.m.OneSided("f"); slices.Contains(got, old.id) {
		t.Fatalf("shared without return with %v", got)
	}
	// Nor is a folder that the other side does not exchange for now.
	a.shareWith(b)
	l.settle()
	if len(b.m.OneSided("f"))+len(a.m.OfferedBy("f")) != 0 {
		t.Fatal("still one-sided once shared back")
	}
	b.disconnect(a)
	if len(b.m.OneSided("f"))+len(a.m.OfferedBy("f")) != 0 {
		t.Fatal("one-sided again once one of them has left")
	}
	b.connect(a)
	l.settle()
	a.m.SetHeld("f", true)
	l.deliver()
	if got := b.m.OneSided("f"); len(got) != 0 {
		t.Fatalf("a folder held by %v is taken for not shared", got)
	}
}

// A folder that is removed here, and that another device still shares, is
// offered again: it can be added in another place.
func TestRemovedFolderIsOfferedAgain(t *testing.T) {
	l := newLab(t)
	a, b := l.add("a", Trusted), l.add("b", Trusted)
	starts := false
	b.hooks = func(h *Hooks) {
		h.Shares = func() map[string][]identity.DeviceID {
			if starts {
				return map[string][]identity.DeviceID{"f": {a.id}}
			}
			return nil
		}
	}
	l.share()
	a.connect(b)
	a.write("x", "one")
	l.settle()

	starts = true
	b.reopen(func() {
		if got := b.m.Offered(); len(got) != 0 {
			t.Fatalf("a folder that starts again is offered: %+v", got)
		}
	})
	starts = false
	b.m.RemoveFolder("f")
	got := b.m.Offered()
	if len(got) != 1 || got[0].ID != "f" || got[0].Device != a.id.String() {
		t.Fatalf("offered: %+v", got)
	}
	for _, e := range b.events {
		if e.Type == "folder-offered" {
			t.Errorf("announced as a new folder: %+v", e)
		}
	}
	b.close()
	b.open()
	if got := b.m.Offered(); len(got) != 0 {
		t.Fatalf("still offered: %+v", got)
	}
	l.settle()
	b.check(map[string]string{"x": "one"})
}

// ------------------------------------------------------------------- waiting

// The rest of an index is waited for as long as it comes: a device that
// announces more than it sends does not hold back the deletions for good.
func TestIndexIsNotWaitedForWithoutEnd(t *testing.T) {
	l := newLab(t)
	a, b := l.add("a", Trusted), l.add("b", Trusted)
	l.share()
	a.connect(b)
	l.settle()
	for range 3 {
		a.write("x", l.now.String())
		a.scan()
	}
	b.stop()
	b.start()
	a.connect(b)
	for i, m := range a.conns[b].queue {
		if m.GetClusterConfig() == nil {
			a.conns[b].queue = a.conns[b].queue[:i]
			break
		}
	}
	a.conns[b].queue[0].GetClusterConfig().Folders[0].MaxSequence = proto.Uint64(1 << 60)
	l.deliver()
	if !b.m.IndexPending("f") {
		t.Fatal("not waited for")
	}
	l.now = l.now.Add(9 * time.Minute)
	a.write("y", "one")
	a.scan()
	l.deliver()
	l.now = l.now.Add(9 * time.Minute)
	if !b.m.IndexPending("f") {
		t.Fatal("no longer waited for while it comes")
	}
	l.now = l.now.Add(2 * time.Minute)
	if b.m.IndexPending("f") {
		t.Fatal("still waited for, though nothing comes any more")
	}
}
