package node

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/identity"
	"hlekkr/core/model"
	"hlekkr/core/pairing"
	"hlekkr/core/protocol/pb"
	"hlekkr/core/transport"
	"hlekkr/core/vault"
)

// unwritable keeps a node from writing its configuration and its state, as a
// full disk does, until the function returned is called.
func unwritable(t *testing.T, n *tnode) (restore func()) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root writes everywhere")
	}
	set := func(mode os.FileMode) {
		for _, dir := range []string{n.paths.StateDir, filepath.Dir(n.paths.ConfigFile)} {
			if err := os.Chmod(dir, mode); err != nil {
				t.Error(err)
			}
		}
	}
	set(0o500)
	restore = func() { set(0o700) }
	t.Cleanup(restore)
	return restore
}

// connected waits for a session between each pair of nodes.
func connected(t *testing.T, nodes ...*tnode) {
	t.Helper()
	waitFor(t, "sessions", 20*time.Second, func() bool {
		for i, a := range nodes {
			for _, b := range nodes[i+1:] {
				if !a.Model().Connected(b.ID()) || !b.Model().Connected(a.ID()) {
					return false
				}
			}
		}
		return true
	})
}

// followed waits until a node followed all that it heard.
func followed(t *testing.T, n *Node) {
	t.Helper()
	waitFor(t, "the registry followed", 20*time.Second, func() bool {
		n.groupMu.Lock()
		defer n.groupMu.Unlock()
		n.mu.Lock()
		defer n.mu.Unlock()
		return n.heard.empty()
	})
}

// problemKinds lists the kinds of a node's own problems.
func problemKinds(n *tnode) []string {
	var out []string
	for _, p := range n.Status().Problems {
		if p.Source == "" {
			out = append(out, p.Kind)
		}
	}
	return out
}

// savedPeer tells whether the configuration file names a device, in any form.
func savedPeer(t *testing.T, n *tnode, dev *tnode) bool {
	t.Helper()
	return strings.Contains(strings.ToUpper(readFile(n.paths.ConfigFile)), dev.ID().String())
}

// The removal of a device that cannot be written still cuts it off at once.
// The caller is told, and a problem stays until everything is written.
func TestRevokeWithUnwritableFiles(t *testing.T) {
	a, b := newTestNode(t, "alpha"), newTestNode(t, "beta")
	link(t, a, b)
	connected(t, a, b)
	restore := unwritable(t, a)
	err := a.RevokePeer(b.ID())
	if !errors.Is(err, ErrInternal) {
		t.Errorf("RevokePeer = %v, want an internal error", err)
	}
	if a.Model().IsKnown(b.ID()) || a.Model().Connected(b.ID()) || a.session(b.ID()) != nil && a.session(b.ID()).Err() == nil {
		t.Fatal("the device is still a member, or connected")
	}
	if fc, _ := a.Config().Folder("f"); len(fc.Devices) != 0 {
		t.Errorf("the folder is still shared with %v", fc.Devices)
	}
	if !slices.Contains(problemKinds(a), "save-failed") {
		t.Errorf("no problem tells that the removal is not written: %v", problemKinds(a))
	}
	restore()
	a.retrySaves()
	if slices.Contains(problemKinds(a), "save-failed") {
		t.Errorf("still shown once written: %v", problemKinds(a))
	}
	if savedPeer(t, a, b) {
		t.Error("the configuration file still has the device")
	}
	a.Stop()
	again, err := New(a.opts)
	if err != nil {
		t.Fatal(err)
	}
	if !again.group.Revoked(b.ID()) {
		t.Error("the registry read back does not hold the revocation")
	}
}

// Asking again for a removal that could not be written writes it.
func TestRevokeAgainWritesTheRemoval(t *testing.T) {
	a, b := newTestNode(t, "alpha"), newTestNode(t, "beta")
	link(t, a, b)
	connected(t, a, b)
	restore := unwritable(t, a)
	if err := a.RevokePeer(b.ID()); err == nil {
		t.Fatal("no error")
	}
	if err := a.RevokePeer(b.ID()); !errors.Is(err, ErrInternal) {
		t.Errorf("second try, files still read-only: %v", err)
	}
	restore()
	if err := a.RevokePeer(b.ID()); err != nil {
		t.Errorf("third try, files writable: %v", err)
	}
	if savedPeer(t, a, b) || slices.Contains(problemKinds(a), "save-failed") {
		t.Error("the removal is still not written")
	}
	if err := a.RevokePeer(b.ID()); !errors.Is(err, ErrNotFound) {
		t.Errorf("once everything is written: %v, want not found", err)
	}
}

// The same for a revocation received from another member.
func TestReceivedRevocationWithUnwritableFiles(t *testing.T) {
	a, b, c := newTestNode(t, "alpha"), newTestNode(t, "beta"), newTestNode(t, "gamma")
	pairAll(t, a, b, c)
	connected(t, a, b, c)
	unwritable(t, b)
	if err := a.RevokePeer(c.ID()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "beta drops gamma", 20*time.Second, func() bool {
		return !b.Model().IsKnown(c.ID()) && slices.Contains(problemKinds(b), "save-failed")
	})
}

// A device that stops before the removal of another one is written does it
// again when it starts, and still tells of every folder that needs a new key.
func TestInterruptedRemoval(t *testing.T) {
	a, b := newTestNode(t, "alpha"), newTestNode(t, "beta")
	pairAll(t, a, b)
	folders := []string{"one", "two", "three"}
	for _, id := range folders {
		if err := a.AddFolder(config.Folder{ID: id, Path: t.TempDir(), Devices: []string{b.ID().String()}}); err != nil {
			t.Fatal(err)
		}
	}
	before := readFile(a.paths.ConfigFile)
	if err := a.RevokePeer(b.ID()); err != nil {
		t.Fatal(err)
	}
	a.Stop()
	// As if it had been stopped before it wrote the configuration, and what
	// it had to tell.
	if err := errors.Join(os.WriteFile(a.paths.ConfigFile, []byte(before), 0o600), os.Remove(a.statePath())); err != nil {
		t.Fatal(err)
	}
	again, err := New(a.opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := again.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer again.Stop()
	if again.Model().IsKnown(b.ID()) {
		t.Fatal("the removed device is back")
	}
	for _, id := range folders {
		if !slices.ContainsFunc(again.Status().Problems, func(p Problem) bool { return p.Kind == "key-rotation-needed" && p.Folder == id }) {
			t.Errorf("nothing asks for a new key of the folder %s", id)
		}
	}
}

// A device whose removal is in the configuration and not in the registry, the
// one file that could not be written, does not come back at the next start.
func TestRemovalWithoutTheRegistry(t *testing.T) {
	a, b := newTestNode(t, "alpha"), newTestNode(t, "beta")
	pairAll(t, a, b)
	registry := readFile(a.groupPath())
	if err := a.RevokePeer(b.ID()); err != nil {
		t.Fatal(err)
	}
	a.Stop()
	if err := os.WriteFile(a.groupPath(), []byte(registry), 0o600); err != nil {
		t.Fatal(err)
	}
	again, err := New(a.opts)
	if err != nil {
		t.Fatal(err)
	}
	if again.group.Revoked(b.ID()) || again.group.Announcement(b.ID()) == nil {
		t.Fatal("setup: the registry holds the removal")
	}
	if err := again.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer again.Stop()
	if again.Model().IsKnown(b.ID()) || savedPeer(t, a, b) {
		t.Fatal("the removed device is back")
	}
}

// Nothing is served to a device that the registry holds revoked, nor taken
// from it, while its session is still open.
func TestRevokedDeviceIsNotServed(t *testing.T) {
	a, b := newTestNode(t, "alpha"), newTestNode(t, "beta")
	link(t, a, b)
	if err := os.WriteFile(filepath.Join(a.folder, "file.txt"), []byte("content"), 0o644); err != nil {
		t.Fatal(err)
	}
	a.Rescan("f")
	waitFor(t, "the file on beta", 20*time.Second, func() bool { return readFile(filepath.Join(b.folder, "file.txt")) == "content" })
	s := a.session(b.ID())
	if s == nil {
		t.Fatal("no session")
	}
	h, sum := sessionHandler{a.Node}, sha256.Sum256([]byte("content"))
	ask := &pb.BlockRequest{Id: 1, Folder: "f", Name: "file.txt", Hash: sum[:], Size: 7}
	if r := h.OnBlockRequest(s, ask); string(r.Data) != "content" {
		t.Fatalf("setup: block refused: %v", r.Error)
	}
	st, err := a.group.Revoke(a.id, b.ID(), a.now())
	if err != nil {
		t.Fatal(err)
	}
	a.group.Record(st)
	if r := h.OnBlockRequest(s, ask); r.Error != pb.BlockError_BLOCK_NOT_SHARED || len(r.Data) != 0 {
		t.Errorf("a removed device got a block: %v, %d bytes", r.Error, len(r.Data))
	}
	if err := h.OnMessage(s, &pb.Message{Body: &pb.Message_ClusterConfig{ClusterConfig: &pb.ClusterConfig{
		DeviceName: "beta", Folders: []*pb.ClusterFolder{{Id: "offered", Label: "offered"}}}}}); err != nil {
		t.Error(err)
	}
	if offered(a, "offered") {
		t.Error("a folder of a removed device is offered")
	}
}

// A device that the group took back as an untrusted node gets nothing any more
// as a trusted one, even before its folders are taken from it here: a key
// renewed because of that comes along with the news.
func TestDemotedDeviceIsNotServed(t *testing.T) {
	a, b, c := newTestNode(t, "alpha"), newTestNode(t, "beta"), newTestNode(t, "gamma")
	link(t, a, b)
	knows(t, a, c, "", false)
	connected(t, a, b)
	if keys, _ := a.keysFor(b.ID(), "f"); len(keys) == 0 {
		t.Fatal("setup: beta is given no key")
	}
	s := a.session(b.ID())
	h := sessionHandler{a.Node}
	group := pairing.NewGroup(pairing.KeysOf(c.id))
	rev, err := group.Revoke(c.id, b.ID(), a.now())
	if err != nil {
		t.Fatal(err)
	}
	group.Record(rev)
	ann, err := group.Announce(c.id, pairing.AnnounceInfo{Keys: pairing.KeysOf(b.id), Name: "beta", Trust: pb.TrustLevel_UNTRUSTED}, a.now())
	if err != nil {
		t.Fatal(err)
	}
	group.Record(ann)
	a.group.AddKeys(pairing.KeysOf(c.id))
	a.hear(c.ID(), group.Statements())
	if d, _ := a.Model().Device(b.ID()); d.Trust != model.Trusted {
		t.Fatal("setup: the change is already followed")
	}
	if keys, _ := a.keysFor(b.ID(), "f"); len(keys) > 0 {
		t.Error("beta is still given the folder key")
	}
	if r := h.OnBlockRequest(s, &pb.BlockRequest{Id: 1, Folder: "f"}); r.Error != pb.BlockError_BLOCK_NOT_SHARED {
		t.Errorf("beta is still served: %v", r.Error)
	}
	a.receiveFolderKeys(b.ID(), "f", []*pb.FolderKey{{Generation: 7, Key: bytes.Repeat([]byte{7}, vault.KeySize)}}, 7)
	if gen := a.FolderKeyGeneration("f"); gen == 7 {
		t.Error("a key made by beta is used")
	}
	select {
	case <-s.Done():
	case <-time.After(20 * time.Second):
		t.Error("the session with beta goes on")
	}
	a.followGroup()
	if d, ok := a.Model().Device(b.ID()); !ok || d.Trust != model.Untrusted {
		t.Fatalf("beta is known %v, %v, want untrusted", ok, d.Trust)
	}
	connected(t, a, b)
	if f, _ := a.Config().Folder("f"); len(f.Devices) != 0 {
		t.Errorf("the folder is still shared with %v", f.Devices)
	}
}

// A folder may name a device in any form an ID can be typed in: its removal
// takes it out of the folder all the same.
func TestRevokeDeviceTypedInLowercase(t *testing.T) {
	a, b := newTestNode(t, "alpha"), newTestNode(t, "beta")
	link(t, a, b)
	connected(t, a, b)
	a.cfgMu.Lock()
	_, err := a.updateConfig(func(c *config.Config) error {
		f, _ := c.Folder("f")
		f.Devices = []string{strings.ToLower(strings.ReplaceAll(b.ID().String(), "-", ""))}
		return nil
	})
	a.cfgMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if err := a.RevokePeer(b.ID()); err != nil {
		t.Fatal(err)
	}
	if a.Model().IsKnown(b.ID()) || a.Model().Connected(b.ID()) {
		t.Error("the device is still a member, or connected")
	}
	if fc, _ := a.Config().Folder("f"); len(fc.Devices) != 0 || savedPeer(t, a, b) {
		t.Errorf("the folder is still shared with %v", fc.Devices)
	}
	if !slices.Contains(problemKinds(a), "key-rotation-needed") {
		t.Error("nothing asks for a new folder key")
	}
}

// A device the registry holds revoked is not dialed, whatever the
// configuration says.
func TestRevokedDeviceIsNotDialed(t *testing.T) {
	a, b := newTestNode(t, "alpha"), newTestNode(t, "beta")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var dialed atomic.Int32
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			dialed.Add(1)
			c.Close()
		}
	}()
	a.group.AddKeys(pairing.KeysOf(b.id))
	st, err := a.group.Revoke(a.id, b.ID(), a.now())
	if err != nil {
		t.Fatal(err)
	}
	a.group.Record(st)
	a.model.SetDevice(model.Device{ID: b.ID(), Name: "beta"})
	if s := a.dial(context.Background(), b.ID(), []string{ln.Addr().String()}); s != nil || dialed.Load() != 0 {
		t.Fatalf("a revoked device was dialed %d times, session %v", dialed.Load(), s != nil)
	}
}

// A device is told that it was removed, and no longer once it is back.
func TestRevokedDeviceIsTold(t *testing.T) {
	a, b, c := newTestNode(t, "alpha"), newTestNode(t, "beta"), newTestNode(t, "gamma")
	pairAll(t, a, b, c)
	connected(t, a, b, c)
	if err := a.RevokePeer(c.ID()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "gamma learns that it was removed", 20*time.Second, func() bool { return hasProblem(c, "self-revoked") })
	waitFor(t, "beta drops gamma", 20*time.Second, func() bool { return !b.Model().IsKnown(c.ID()) })

	// Paired again: the description of the group has both the revocation and
	// the announcement that lifts it.
	st, err := a.group.Announce(a.id, pairing.AnnounceInfo{Keys: pairing.KeysOf(c.id), Name: "gamma", Trust: pb.TrustLevel_TRUSTED}, a.now())
	if err != nil {
		t.Fatal(err)
	}
	a.group.Record(st)
	c.handleStatements(a.ID(), a.group.Statements())
	if c.group.Revoked(c.ID()) || hasProblem(c, "self-revoked") {
		t.Fatalf("gamma is a member again: revoked %v, problems %v", c.group.Revoked(c.ID()), problemKinds(c))
	}

	// A device that was away gets both at once: nothing to report.
	d := newTestNode(t, "delta")
	d.group.AddKeys(pairing.KeysOf(a.id))
	if err := d.addPeerConfig(config.Peer{ID: a.ID().String(), Name: "alpha"}); err != nil {
		t.Fatal(err)
	}
	rev, err := pairing.Revoke(a.id, d.ID(), a.now(), nil)
	if err != nil {
		t.Fatal(err)
	}
	ann, err := pairing.Announce(a.id, pairing.AnnounceInfo{Keys: pairing.KeysOf(d.id), Trust: pb.TrustLevel_TRUSTED,
		Supersedes: [][]byte{rev.Hash[:]}}, a.now())
	if err != nil {
		t.Fatal(err)
	}
	d.handleStatements(a.ID(), []*pb.SignedStatement{ann.Signed, rev.Signed})
	if hasProblem(d, "self-revoked") || hasEvent(d, "self-revoked", a.ID()) {
		t.Fatal("a revocation lifted in the same message is reported")
	}
}

// A device that was off when it was removed calls the others as before, and
// would only find its connections refused. The first one that it reaches tells
// it why, be it an untrusted node, and gives it nothing else.
func TestRemovedDeviceLearnsItWhenItCalls(t *testing.T) {
	for _, trust := range []string{"trusted", "untrusted"} {
		t.Run("from a device that is "+trust, func(t *testing.T) {
			a, b, c := newTestNode(t, "alpha"), newTestNode(t, "beta"), newTestNode(t, "gamma")
			pairAll(t, a, c)
			join, err := b.CreatePairing(pairing.KindJoin, pairing.Grant{})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := a.UsePairing(context.Background(), join.Payload, pairing.Grant{Trust: trust}); err != nil {
				t.Fatal(err)
			}
			connected(t, a, b, c)
			c.Stop()
			if err := a.RevokePeer(c.ID()); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "beta drops gamma", 20*time.Second, func() bool { return !b.Model().IsKnown(c.ID()) })
			a.Stop()
			before := connectedEvents(b)

			if err := c.Start(context.Background()); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "gamma learns that it was removed", 30*time.Second, func() bool { return hasProblem(c, "self-revoked") })
			waitFor(t, "gamma hung up on", 20*time.Second, func() bool { return !c.Model().Connected(b.ID()) })
			if b.Model().IsKnown(c.ID()) || connectedEvents(b) != before {
				t.Errorf("beta opened a session with gamma")
			}
			if err := b.acceptPeer(transport.Peer{ID: c.ID()}); err == nil {
				t.Error("gamma knows, and is let in again")
			}
		})
	}
}

// A removed device that goes on calling is let in once to hear it, and is given
// nothing else. It is let in again a minute later when its connection was lost
// before that, a day later otherwise, and at once when it was removed again.
func TestRemovedDeviceIsLetInOnce(t *testing.T) {
	var ahead atomic.Int64
	a := newTestNodeWith(t, "alpha", aheadBy(&ahead))
	id, err := identity.Generate()
	if err != nil {
		t.Fatal(err)
	}
	removed := func() {
		t.Helper()
		keys := pairing.KeysOf(id)
		gamma := transport.Peer{ID: id.ID, EdPublic: keys.Ed25519, MLPublic: keys.MLDSA}
		if _, err := a.addPairedDevice(gamma, config.Peer{ID: id.ID.String(), Name: "gamma"}, model.Trusted); err != nil {
			t.Fatal(err)
		}
		if err := a.RevokePeer(id.ID); err != nil {
			t.Fatal(err)
		}
	}
	// call returns what gamma reads, and whether it is let in.
	call := func(lost bool) (got []*pb.Message, in bool) {
		t.Helper()
		raw, err := net.Dial("tcp", a.ListenAddrs()[0])
		if err != nil {
			t.Fatal(err)
		}
		c, err := transport.Connect(context.Background(), raw, transport.Options{Identity: id, Name: "gamma"}, a.ID())
		if errors.Is(err, transport.ErrRejected) {
			return nil, false
		} else if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		c.WriteMessage(&pb.Message{Body: &pb.Message_ClusterConfig{ClusterConfig: &pb.ClusterConfig{DeviceName: "gamma"}}})
		if lost {
			raw.(*net.TCPConn).SetLinger(0)
			raw.Close()
			return nil, true
		}
		for len(got) == 0 || got[len(got)-1].GetClose() == nil {
			m, err := c.ReadMessage()
			if err != nil {
				t.Fatalf("after %d messages: %v", len(got), err)
			}
			got = append(got, m)
		}
		return got, true
	}

	removed()
	if _, in := call(true); !in {
		t.Fatal("gamma is refused without a word")
	}
	if _, in := call(false); in {
		t.Error("let in at every call")
	}
	ahead.Add(int64(tellRetry))
	got, in := call(false)
	if !in || len(got) != 2 {
		t.Fatalf("a minute after a connection that was lost: let in %v, told %v", in, got)
	}
	if st, err := pairing.Decode(got[0].GetDeviceRevoke().GetStatement()); err != nil || st.Subject != id.ID || st.Issuer != a.ID() {
		t.Errorf("told %v (%v)", st, err)
	}
	heard := func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.told[id.ID].again.Sub(a.now()) > tellAgain-time.Minute
	}
	waitFor(t, "alpha takes note that gamma heard it", 20*time.Second, heard)
	ahead.Add(int64(tellRetry))
	if _, in := call(false); in {
		t.Error("let in although it heard it")
	}
	removed()
	if _, in := call(false); !in {
		t.Error("removed again, gamma is refused without a word")
	}
	waitFor(t, "alpha takes note that gamma heard it again", 20*time.Second, heard)
	ahead.Add(int64(tellAgain))
	if _, in := call(false); !in {
		t.Error("a day later, gamma is refused without a word")
	}

	// While a code is shown, anyone is let in, for a pairing only.
	removed()
	if _, err := a.CreatePairing(pairing.KindPair, pairing.Grant{}); err != nil {
		t.Fatal(err)
	}
	if got, in := call(false); !in || len(got) != 2 {
		t.Errorf("while a code is shown, gamma is let in: %v, and told %v", in, got)
	}
}

// Applying a revocation reopens folders and writes the configuration. The
// session that brought it goes on meanwhile: the blocks a folder waits for
// may come through it.
func TestSessionGoesOnWhileARevocationIsApplied(t *testing.T) {
	a, b, c := newTestNode(t, "alpha"), newTestNode(t, "beta"), newTestNode(t, "gamma")
	link(t, a, b)
	knows(t, a, c, "", false)
	knows(t, b, c, "", false)
	connected(t, a, b)
	func() {
		b.cfgMu.Lock() // a change of the configuration is under way
		defer b.cfgMu.Unlock()
		if err := a.RevokePeer(c.ID()); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "beta records the revocation", 20*time.Second, func() bool { return b.group.Revoked(c.ID()) })
		if err := os.WriteFile(filepath.Join(a.folder, "after.txt"), []byte("sent after the revocation"), 0o644); err != nil {
			t.Fatal(err)
		}
		a.Rescan("f")
		waitFor(t, "a file through the same session", 20*time.Second, func() bool {
			return readFile(filepath.Join(b.folder, "after.txt")) == "sent after the revocation"
		})
	}()
	waitFor(t, "beta drops gamma", 20*time.Second, func() bool { return !b.Model().IsKnown(c.ID()) })
}

// An announcement accepted while the configuration cannot be written is
// applied as soon as it can.
func TestAnnouncementAppliedLater(t *testing.T) {
	a, b, c := newTestNode(t, "alpha"), newTestNode(t, "beta"), newTestNode(t, "gamma")
	pairAll(t, a, b)
	connected(t, a, b)
	restore := unwritable(t, b)
	pairAll(t, a, c)
	waitFor(t, "beta records the announcement", 20*time.Second, func() bool { return b.group.Announcement(c.ID()) != nil })
	followed(t, b.Node)
	if b.Model().IsKnown(c.ID()) {
		t.Fatal("setup: beta could write its configuration")
	}
	restore()
	b.Stop()
	if err := b.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !b.Model().IsKnown(c.ID()) || trustOfPeer(b, c.ID()) != "trusted" {
		t.Fatal("beta still does not know gamma after a restart")
	}
	// A device the user took out of the file by hand stays out.
	b.Stop()
	cfg := b.Config()
	cfg.Peers = slices.DeleteFunc(cfg.Peers, func(p config.Peer) bool { return p.ID == c.ID().String() })
	if err := cfg.Save(b.paths.ConfigFile); err != nil {
		t.Fatal(err)
	}
	again, err := New(b.opts)
	if err != nil {
		t.Fatal(err)
	}
	again.handleStatements(a.ID(), a.group.Statements())
	if again.Model().IsKnown(c.ID()) {
		t.Fatal("a device removed from the file by hand came back")
	}
}

// Without its state, a device no longer knows which members it never had and
// which ones the user took out of the configuration by hand: they stay out.
func TestLostStateBringsNobodyBack(t *testing.T) {
	a, b, c := newTestNode(t, "alpha"), newTestNode(t, "beta"), newTestNode(t, "gamma")
	pairAll(t, a, b, c)
	waitFor(t, "beta learns gamma", 20*time.Second, func() bool { return b.Model().IsKnown(c.ID()) })
	b.Stop()
	for _, damage := range []func() error{
		func() error { return os.Remove(b.statePath()) },
		func() error { return os.WriteFile(b.statePath(), []byte("{"), 0o600) },
	} {
		cfg, err := config.Load(b.paths.ConfigFile)
		if err != nil {
			t.Fatal(err)
		}
		cfg.Peers = slices.DeleteFunc(cfg.Peers, func(p config.Peer) bool { return p.ID == c.ID().String() })
		if err := errors.Join(cfg.Save(b.paths.ConfigFile), damage()); err != nil {
			t.Fatal(err)
		}
		again, err := New(b.opts)
		if err != nil {
			t.Fatal(err)
		}
		if err := again.Start(context.Background()); err != nil {
			t.Fatal(err)
		}
		again.handleStatements(a.ID(), a.group.Statements())
		if again.Model().IsKnown(c.ID()) || !again.Model().IsKnown(a.ID()) {
			t.Errorf("beta knows gamma %v, alpha %v", again.Model().IsKnown(c.ID()), again.Model().IsKnown(a.ID()))
		}
		again.Stop()
	}
}

// TestLiftedRevocationIsNotRelayedAlone: delta removed gamma and paired it
// again, long ago, and one device learns both only now. Passed on one by one,
// the revocation would take gamma away from the others: they would cut the
// session through which the announcement was to come.
func TestLiftedRevocationIsNotRelayedAlone(t *testing.T) {
	for _, relay := range []string{"gamma", "beta"} {
		t.Run("through "+relay, func(t *testing.T) {
			a, b, c, d := newTestNode(t, "alpha"), newTestNode(t, "beta"), newTestNode(t, "gamma"), newTestNode(t, "delta")
			pairAll(t, a, b, c, d)
			connected(t, a, b, c, d)
			if err := a.AddFolder(config.Folder{ID: "f", Path: a.folder, Devices: []string{c.ID().String()}}); err != nil {
				t.Fatal(err)
			}
			past := pairing.NewGroup(pairing.KeysOf(d.id))
			rev, err := pairing.Revoke(d.id, c.ID(), d.now(), nil)
			if err != nil {
				t.Fatal(err)
			}
			past.Record(rev)
			back, err := past.Announce(d.id, pairing.AnnounceInfo{Keys: pairing.KeysOf(c.id), Name: "gamma", Trust: pb.TrustLevel_TRUSTED}, d.now())
			if err != nil {
				t.Fatal(err)
			}
			by := map[string]*tnode{"beta": b, "gamma": c}[relay]
			by.receiveStatements(d.ID(), []*pb.SignedStatement{rev.Signed, back.Signed})
			all := []*tnode{a, b, c, d}
			waitFor(t, "everybody knows both", 20*time.Second, func() bool {
				return !slices.ContainsFunc(all, func(n *tnode) bool {
					st := n.group.Announcement(c.ID())
					return st == nil || st.Hash != back.Hash || len(n.group.Statements()) < 5
				})
			})
			for _, n := range all {
				followed(t, n.Node)
				for _, e := range n.Events().Recent(100, func(e Event) bool { return true }) {
					about := e.Device == c.ID().String() || n == c
					if e.Type == "device-revoked" || e.Type == "self-revoked" || about && strings.Contains(e.Message, "removed from the group") {
						t.Errorf("%s: %s %s", n.Model().Name(), e.Type, e.Message)
					}
				}
			}
			if fc, _ := a.Config().Folder("f"); len(fc.Devices) != 1 {
				t.Errorf("the folder is shared with %v: a revocation lifted long ago took gamma away", fc.Devices)
			}
			if hasProblem(a, "key-rotation-needed") {
				t.Error("a new folder key is asked for")
			}
		})
	}
}

// A registry that cannot be read is set aside and reported. The statements
// come back from the other members: a revocation lifted since takes nothing
// away.
func TestUnreadableRegistry(t *testing.T) {
	a, b, c := newTestNode(t, "alpha"), newTestNode(t, "beta"), newTestNode(t, "gamma")
	pairAll(t, a, b, c)
	connected(t, a, b, c)
	// gamma was removed, then paired again. The nodes are running: beta never
	// holds the revocation alone, which the others would follow.
	rev, err := pairing.Revoke(b.id, c.ID(), b.now(), nil)
	if err != nil {
		t.Fatal(err)
	}
	past := pairing.NewGroup(pairing.KeysOf(b.id))
	past.Record(rev)
	back, err := past.Announce(b.id, pairing.AnnounceInfo{Keys: pairing.KeysOf(c.id), Name: "gamma", Trust: pb.TrustLevel_TRUSTED}, b.now())
	if err != nil {
		t.Fatal(err)
	}
	b.group.Record(back)
	b.group.Record(rev)
	if err := a.AddFolder(config.Folder{ID: "f", Path: a.folder, Devices: []string{c.ID().String()}}); err != nil {
		t.Fatal(err)
	}
	a.Stop()
	path := filepath.Join(a.paths.StateDir, "group.json")
	damaged := readFile(path)
	damaged = damaged[:len(damaged)/2]
	if err := os.WriteFile(path, []byte(damaged), 0o600); err != nil {
		t.Fatal(err)
	}
	again, err := New(a.opts)
	if err != nil {
		t.Fatal(err)
	}
	if readFile(path+".bad") != damaged {
		t.Error("the damaged file is not set aside")
	}
	if err := again.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer again.Stop()
	m := &tnode{Node: again, dir: a.dir, folder: a.folder}
	if !hasProblem(m, "state-unreadable") {
		t.Errorf("nothing is said of the damaged registry: %v", problemKinds(m))
	}
	waitFor(t, "the description of the group from beta", 20*time.Second, func() bool { return m.group.Announcement(c.ID()) != nil })
	followed(t, m.Node)
	fc, _ := m.Config().Folder("f")
	if !m.Model().IsKnown(c.ID()) || len(fc.Devices) != 1 {
		t.Errorf("gamma known %v, folder shared with %v: a revocation lifted long ago took them away", m.Model().IsKnown(c.ID()), fc.Devices)
	}
	if hasProblem(m, "key-rotation-needed") {
		t.Error("a new folder key is asked for")
	}
	if readFile(path+".bad") != damaged {
		t.Error("the damaged file is gone")
	}
}
