package node

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/identity"
	"hlekkr/core/pairing"
	"hlekkr/core/protocol"
	"hlekkr/core/protocol/pb"
	"hlekkr/core/transport"
)

// restart stops a node and starts a new one on the same files.
func restart(t *testing.T, a *tnode) *tnode {
	t.Helper()
	a.Stop()
	n, err := New(a.opts)
	must(t, err)
	must(t, n.Start(context.Background()))
	t.Cleanup(n.Stop)
	return &tnode{Node: n, dir: a.dir, folder: a.folder}
}

// TestDevicesAddedWhileStateIsRead: devices come in, by a pairing or by the
// announcements of a member, while the interface asks for the state and the
// state is saved.
func TestDevicesAddedWhileStateIsRead(t *testing.T) {
	a := newTestNode(t, "alpha")
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for _, read := range []func(){func() { a.Status() }, func() { a.Status() }, a.saveState} {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
					read()
				}
			}
		})
	}
	for i := range 200 {
		must(t, a.AddPeer(config.Peer{ID: identity.DeviceID{byte(i), 1}.String(), Name: "device"}))
	}
	close(stop)
	wg.Wait()
	if n := len(a.Devices()); n != 200 {
		t.Fatalf("%d devices", n)
	}
}

// TestLostIdentityIsReported: the state directory is gone, the configuration
// still names the other devices. This device is a new one for them: it says
// so instead of waiting for connections that all are refused.
func TestLostIdentityIsReported(t *testing.T) {
	a, b := newTestNode(t, "alpha"), newTestNode(t, "beta")
	if hasProblem(a, "new-identity") {
		t.Fatal("reported on a device just installed")
	}
	pairAll(t, a, b)
	if a = restart(t, a); hasProblem(a, "new-identity") {
		t.Fatal("reported although the identity is there")
	}
	a.Stop()
	must(t, os.RemoveAll(filepath.Join(a.dir, "state")))
	a = restart(t, a)
	if !hasProblem(a, "new-identity") {
		t.Fatalf("not reported: %+v", a.Status().Problems)
	}
	if a = restart(t, a); !hasProblem(a, "new-identity") {
		t.Error("forgotten at the next start")
	}
	if a.Dismiss("new-identity", "", "") != 1 || hasProblem(restart(t, a), "new-identity") {
		t.Error("cannot be dismissed")
	}
}

// TestUnreadableStateIsSetAside: a state file that cannot be read is neither
// ignored in silence nor replaced: it may hold the only trace of a folder key
// to renew or of a recovery sheet.
func TestUnreadableStateIsSetAside(t *testing.T) {
	a := newTestNode(t, "alpha")
	a.addNotice(Problem{Level: StateWarning, Kind: "revocation-kept", Message: "kept"})
	path := a.statePath()
	for i, bad := range []string{path + ".bad", path + ".bad.1"} {
		a.Stop()
		whole := readFile(path)
		cut := whole[:len(whole)-1-i]
		must(t, os.WriteFile(path, []byte(cut), 0o600))
		a = restart(t, a)
		if got := readFile(bad); got != cut {
			t.Fatalf("%s: %s", bad, got)
		}
		if !hasProblem(a, "state-unreadable") {
			t.Errorf("not reported: %+v", a.Status().Problems)
		}
	}
	if got := readFile(path + ".bad"); !strings.Contains(got, "revocation-kept") {
		t.Errorf("the first file set aside was replaced: %s", got)
	}
	// Another file set aside is another thing to know.
	a.addNotice(Problem{Level: StateWarning, Kind: "state-unreadable", Name: "other.json.bad"})
	var names []string
	for _, p := range a.Status().Problems {
		if p.Kind == "state-unreadable" {
			names = append(names, p.Name)
		}
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"other.json.bad", "state.json.bad.1"}) {
		t.Errorf("files reported: %v", names)
	}

	// One value of another type leaves the rest readable.
	a.Dismiss("state-unreadable", "", "")
	a.addNotice(Problem{Level: StateWarning, Kind: "revocation-kept", Message: "kept"})
	a.Stop()
	var state map[string]any
	must(t, json.Unmarshal([]byte(readFile(path)), &state))
	state["reportGenerated"] = "tomorrow"
	b, err := json.Marshal(state)
	must(t, err)
	must(t, os.WriteFile(path, b, 0o600))
	a = restart(t, a)
	if !hasProblem(a, "revocation-kept") || !hasProblem(a, "state-unreadable") {
		t.Errorf("problems %+v", a.Status().Problems)
	}
	if got := readFile(path + ".bad.2"); got != string(b) {
		t.Errorf("not kept: %s", got)
	}
}

// TestAdvertisedIsNotWrittenAtWill: a peer says what it likes of itself, as
// often as it likes. Its session does not wait for the configuration, and the
// disk is written once, then again after a pause or at the end.
func TestAdvertisedIsNotWrittenAtWill(t *testing.T) {
	a, b := newTestNode(t, "alpha"), newTestNode(t, "beta")
	must(t, a.AddPeer(config.Peer{ID: b.ID().String(), Name: "beta"}))
	hub := func() bool {
		c, err := config.Load(a.paths.ConfigFile)
		must(t, err)
		p, _ := c.Peer(b.ID())
		return p.Hub
	}
	a.advertised(b.ID(), []string{"beta.example.net:1"}, true)
	waitFor(t, "the first word to be saved", 10*time.Second, func() bool {
		d, _ := a.Model().Device(b.ID())
		return d.Hub && hub()
	})
	written := func() (files []os.FileInfo) {
		for _, f := range []string{a.paths.ConfigFile, a.statePath()} {
			st, err := os.Stat(f)
			must(t, err)
			files = append(files, st)
		}
		return files
	}
	before := written()
	a.cfgMu.Lock() // a change that takes long
	told := make(chan struct{})
	go func() {
		defer close(told)
		for i := range 1001 {
			a.advertised(b.ID(), []string{fmt.Sprintf("beta.example.net:%d", i+2)}, i%2 == 1)
		}
	}()
	select {
	case <-told:
	case <-time.After(20 * time.Second):
		t.Error("the peer waits for the configuration")
	}
	a.cfgMu.Unlock()
	<-told
	for i, st := range written() {
		if !os.SameFile(before[i], st) {
			t.Errorf("%s written again", st.Name())
		}
	}
	a.Stop()
	if hub() {
		t.Error("the last hub flag is lost")
	}
	if !strings.Contains(readFile(a.statePath()), "beta.example.net:1002") {
		t.Error("the last address is lost")
	}
}

// silentDevice connects to a as b, which is stopped, asks for much and reads
// nothing: a laptop put to sleep in the middle of a transfer. Whatever a sends
// it next waits, for as long as a write may take.
func silentDevice(t *testing.T, a, b *tnode) {
	t.Helper()
	b.Stop()
	data := randomBytes(1 << 20)
	must(t, os.WriteFile(filepath.Join(a.folder, "big.bin"), data, 0o600))
	must(t, a.Rescan("f"))
	waitFor(t, "the file to be scanned", 20*time.Second, func() bool {
		p, err := a.FolderFiles("f", "", 0)
		return err == nil && len(p.Files) == 1
	})
	raw, err := net.Dial("tcp", a.ListenAddrs()[0])
	must(t, err)
	t.Cleanup(func() { raw.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	c, err := transport.Connect(ctx, raw, b.transportOptions(), a.ID())
	must(t, err)
	must(t, c.WriteMessage(&pb.Message{Body: &pb.Message_ClusterConfig{ClusterConfig: &pb.ClusterConfig{
		Folders: []*pb.ClusterFolder{{Id: "f", IndexId: []byte("12345678")}}}}}))
	hash := sha256.Sum256(data)
	for i := range 32 {
		must(t, c.WriteMessage(&pb.Message{Body: &pb.Message_BlockRequest{BlockRequest: &pb.BlockRequest{
			Id: uint64(i + 1), Folder: "f", Name: "big.bin", Size: uint32(len(data)), Hash: hash[:]}}}))
	}
	waitFor(t, "the connection to fill up", 60*time.Second, func() bool {
		s := a.session(b.ID())
		if s == nil {
			return false
		}
		sent := make(chan struct{})
		go func() {
			defer close(sent)
			s.Send(&pb.Message{Body: &pb.Message_Ping{Ping: &pb.Ping{}}})
		}()
		select {
		case <-sent:
			return false
		case <-time.After(2 * time.Second):
			return true
		}
	})
}

// TestStopDoesNotWaitForSilentDevice: a device that went silent keeps a
// configuration change waiting. Stopping ends both: systemd kills a daemon
// that takes too long, in the middle of what it writes.
func TestStopDoesNotWaitForSilentDevice(t *testing.T) {
	patient := func(o *Options) { o.Session = protocol.SessionOptions{PingInterval: time.Minute} }
	a, b := newTestNodeWith(t, "alpha", patient), newTestNodeWith(t, "beta", patient)
	link(t, a, b)
	must(t, a.AddFolder(config.Folder{ID: "g", Path: filepath.Join(a.dir, "g"), Devices: []string{b.ID().String()}}))
	silentDevice(t, a, b)
	paused := make(chan error, 1)
	go func() { paused <- a.SetPaused("g", true) }()
	waitFor(t, "the change to be saved", 20*time.Second, func() bool {
		f, _ := a.Config().Folder("g")
		return f.Paused
	})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		a.Stop()
	}()
	select {
	case <-stopped:
	case <-time.After(30 * time.Second):
		t.Fatal("still not stopped")
	}
	must(t, <-paused)
	if f, _ := a.Config().Folder("g"); !f.Paused {
		t.Error("the change is lost")
	}
}

// TestStopDoesNotWaitForSilentStranger: while a pairing code is valid, anyone
// may connect and say nothing.
func TestStopDoesNotWaitForSilentStranger(t *testing.T) {
	a, x := newTestNode(t, "alpha"), newTestNode(t, "stranger")
	_, err := a.CreatePairing(pairing.KindPair, pairing.Grant{})
	must(t, err)
	raw, err := net.Dial("tcp", a.ListenAddrs()[0])
	must(t, err)
	c, err := transport.Connect(context.Background(), raw, x.transportOptions(), a.ID())
	must(t, err)
	defer c.Close()
	waitFor(t, "the stranger to be let in", 10*time.Second, func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return len(a.pairWaiting) == 1
	})
	start := time.Now()
	a.Stop()
	if d := time.Since(start); d > pairRequestTimeout/2 {
		t.Errorf("stopped after %s", d)
	}
}

// TestRotationWarningFollowsFolder: the key of a folder that is no longer here
// cannot be renewed, so a warning about it would stay for good. The need is
// not forgotten: the folder added again has the key the revoked device knew.
func TestRotationWarningFollowsFolder(t *testing.T) {
	a, b := newTestNode(t, "alpha"), newTestNode(t, "beta")
	link(t, a, b)
	waitFor(t, "the key to be shared", 20*time.Second, func() bool { return b.FolderKeyGeneration("f") == 1 })
	f, _ := a.Config().Folder("f")
	must(t, a.RevokePeer(b.ID()))
	if !hasProblem(a, "key-rotation-needed") {
		t.Fatalf("problems %+v", a.Status().Problems)
	}
	must(t, a.RemoveFolder("f"))
	if hasProblem(a, "key-rotation-needed") {
		t.Error("asked for a folder that was removed")
	}
	a = restart(t, a)
	if hasProblem(a, "key-rotation-needed") {
		t.Error("asked for a folder that was removed, after a restart")
	}
	must(t, a.AddFolder(config.Folder{ID: "f", Path: f.Path}))
	if !hasProblem(a, "key-rotation-needed") {
		t.Error("forgotten, although the folder has the same key")
	}
	_, err := a.RotateKey("f")
	must(t, err)
	if hasProblem(a, "key-rotation-needed") {
		t.Error("still asked for after the key was renewed")
	}
}

// TestIntervalsOutOfRange: an interval that is not positive ends a ticker with
// a panic, or keeps a processor busy for good.
func TestIntervalsOutOfRange(t *testing.T) {
	a := newTestNode(t, "alpha")
	a.Stop()
	o := a.opts
	o.HubCheckInterval, o.ReportInterval, o.DialBackoffMax = -time.Second, -time.Second, -time.Second
	n, err := New(o)
	must(t, err)
	if o = n.opts; o.HubCheckInterval != DefaultHubCheckInterval || o.ReportInterval != DefaultReportInterval || o.DialBackoffMax != time.Minute {
		t.Errorf("hub check every %s, reports every %s, dials every %s", o.HubCheckInterval, o.ReportInterval, o.DialBackoffMax)
	}
}

// TestStateIsNotReplacedByNothing: a date that JSON cannot hold, taken from a
// statement of another device for instance, keeps the state from being written.
// What was written before stays.
func TestStateIsNotReplacedByNothing(t *testing.T) {
	a := newTestNode(t, "alpha")
	a.addNotice(Problem{Level: StateWarning, Kind: "revocation-kept", Message: "kept"})
	before := readFile(a.statePath())
	a.addNotice(Problem{Level: StateWarning, Kind: "self-revoked", Since: time.Date(-249, 1, 1, 0, 0, 0, 0, time.UTC)})
	if got := readFile(a.statePath()); got != before {
		t.Errorf("state.json was %q, it is %q", before, got)
	}
}
