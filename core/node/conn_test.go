package node

import (
	"context"
	"errors"
	"io"
	"net"
	"strconv"
	"sync"
	"testing"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/identity"
	"hlekkr/core/model"
)

func TestTrimMap(t *testing.T) {
	m := map[string]int{}
	for i := 0; i < maxRejectedPeers+10; i++ {
		m[strconv.Itoa(i)] = i
	}
	trimMap(m, maxRejectedPeers)
	if len(m) != maxRejectedPeers {
		t.Fatalf("map has %d entries, want %d", len(m), maxRejectedPeers)
	}
}

func TestPruneConnectionMaps(t *testing.T) {
	now := time.Now()
	oldID, freshID := identity.DeviceID{1}, identity.DeviceID{2}
	n := &Node{
		opts:     Options{Now: func() time.Time { return now }},
		rejected: map[identity.DeviceID]time.Time{oldID: now.Add(-rejectedTTL), freshID: now},
		incompat: map[identity.DeviceID]string{},
		discovered: map[identity.DeviceID]map[string]time.Time{
			oldID:   {"old": now.Add(-discoveredTTL)},
			freshID: {"fresh": now},
		},
	}
	n.pruneConnectionMaps()
	if _, ok := n.rejected[oldID]; ok {
		t.Fatal("expired rejected peer retained")
	}
	if _, ok := n.rejected[freshID]; !ok {
		t.Fatal("fresh rejected peer removed")
	}
	if _, ok := n.discovered[oldID]; ok {
		t.Fatal("expired discovery retained")
	}
	if _, ok := n.discovered[freshID]; !ok {
		t.Fatal("fresh discovery removed")
	}
}

type testBlockingConn struct {
	started chan struct{}
	unblock chan struct{}
	once    sync.Once
}

func newTestBlockingConn() *testBlockingConn {
	return &testBlockingConn{started: make(chan struct{}), unblock: make(chan struct{})}
}

func (c *testBlockingConn) Read([]byte) (int, error) {
	c.once.Do(func() { close(c.started) })
	<-c.unblock
	return 0, io.EOF
}
func (c *testBlockingConn) Write(b []byte) (int, error)      { return len(b), nil }
func (c *testBlockingConn) Close() error                     { return nil }
func (c *testBlockingConn) LocalAddr() net.Addr              { return &net.TCPAddr{} }
func (c *testBlockingConn) RemoteAddr() net.Addr             { return &net.TCPAddr{} }
func (c *testBlockingConn) SetDeadline(time.Time) error      { return nil }
func (c *testBlockingConn) SetReadDeadline(time.Time) error  { return nil }
func (c *testBlockingConn) SetWriteDeadline(time.Time) error { return nil }

type testOneConnListener struct {
	conn      chan net.Conn
	closed    chan struct{}
	closeOnce sync.Once
}

func newTestOneConnListener(conn net.Conn) *testOneConnListener {
	l := &testOneConnListener{conn: make(chan net.Conn, 1), closed: make(chan struct{})}
	l.conn <- conn
	return l
}

func (l *testOneConnListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conn:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}
func (l *testOneConnListener) Close() error {
	l.closeOnce.Do(func() { close(l.closed) })
	return nil
}
func (l *testOneConnListener) Addr() net.Addr { return &net.TCPAddr{} }

func TestConcurrentStartStop(t *testing.T) {
	n := newTestNode(t, "lifecycle")
	// newTestNode starts the node; stop it so each iteration starts from the
	// same state and also exercises a restart after a complete Stop.
	n.Stop()
	for iteration := 0; iteration < 10; iteration++ {
		n.Stop()
		begin := make(chan struct{})
		startResult := make(chan error, 1)
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-begin
			startResult <- n.Start(context.Background())
		}()
		for range 4 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-begin
				n.Stop()
			}()
		}
		close(begin)
		wg.Wait()
		close(startResult)
		if err := <-startResult; err != nil {
			t.Fatalf("iteration %d: Start: %v", iteration, err)
		}
		n.Stop()
	}
}

func TestConcurrentStartCalls(t *testing.T) {
	n := newTestNode(t, "concurrent-start")
	n.Stop()
	const callers = 4
	begin := make(chan struct{})
	results := make(chan error, callers)
	var wg sync.WaitGroup
	for range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-begin
			results <- n.Start(context.Background())
		}()
	}
	close(begin)
	wg.Wait()
	close(results)
	succeeded := 0
	for err := range results {
		if err == nil {
			succeeded++
		}
	}
	if succeeded != 1 {
		t.Fatalf("successful Start calls = %d, want 1", succeeded)
	}
	n.Stop()
}

func TestConcurrentFolderAddAndStop(t *testing.T) {
	for iteration := 0; iteration < 10; iteration++ {
		n := newTestNode(t, "folder-stop")
		begin := make(chan struct{})
		var wg sync.WaitGroup
		var addErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-begin
			addErr = n.AddFolder(config.Folder{ID: "f", Path: n.folder})
		}()
		go func() {
			defer wg.Done()
			<-begin
			n.Stop()
		}()
		close(begin)
		wg.Wait()
		if addErr != nil && !errors.Is(addErr, errNodeStopped) {
			t.Fatalf("iteration %d: AddFolder: %v", iteration, addErr)
		}
		n.mu.Lock()
		keepers := len(n.keepers)
		n.mu.Unlock()
		if keepers != 0 {
			t.Fatalf("iteration %d: Stop retained %d folders", iteration, keepers)
		}
	}
}

func TestConfigChangesRejectedAfterStop(t *testing.T) {
	n := newTestNode(t, "stopped-config")
	n.Stop()
	before := readFile(n.paths.ConfigFile)
	id, err := identity.Generate()
	if err != nil {
		t.Fatal(err)
	}
	if err := n.AddPeer(config.Peer{ID: id.ID.String(), Name: "late"}); !errors.Is(err, errNodeStopped) {
		t.Fatalf("AddPeer after Stop = %v, want errNodeStopped", err)
	}
	if err := n.AddFolder(config.Folder{ID: "late", Path: n.folder}); !errors.Is(err, errNodeStopped) {
		t.Fatalf("AddFolder after Stop = %v, want errNodeStopped", err)
	}
	if after := readFile(n.paths.ConfigFile); after != before {
		t.Fatal("a configuration write happened after Stop")
	}
}

func TestRestartRecreatesRuntimeEntries(t *testing.T) {
	a, b := newTestNode(t, "restart-a"), newTestNode(t, "restart-b")
	if err := a.AddPeer(config.Peer{ID: b.ID().String(), Name: b.Name(), Addresses: b.ListenAddrs()}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "initial dialer", 5*time.Second, func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.dialers[b.ID()] != nil
	})
	a.Stop()
	a.mu.Lock()
	empty := len(a.listeners) == 0 && len(a.dialers) == 0 && len(a.sessions) == 0 && len(a.keepers) == 0
	a.mu.Unlock()
	if !empty {
		t.Fatal("Stop retained runtime listeners, dialers, sessions or folders")
	}
	if err := a.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "restarted listener and dialer", 5*time.Second, func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return len(a.listeners) == 1 && a.dialers[b.ID()] != nil
	})
}

func TestDialSoonDoesNotSurviveRestart(t *testing.T) {
	a := newTestNode(t, "delayed-dial")
	id, err := identity.Generate()
	if err != nil {
		t.Fatal(err)
	}
	// Known, but not in the configuration, whose devices Start dials.
	a.model.SetDevice(model.Device{ID: id.ID, Name: "paired"})
	a.dialSoon(id.ID)
	a.Stop()
	if err := a.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2500 * time.Millisecond)
	a.mu.Lock()
	_, exists := a.dialers[id.ID]
	a.mu.Unlock()
	if exists {
		t.Fatal("a pairing callback from the previous lifecycle started a dialer")
	}
}

// TestNoDialerForARemovedDevice: a device paired by mistake is removed at once,
// before the call that follows a pairing (dialSoon). That call starts nothing,
// and what it started while the device was being removed ends by itself. Paired
// again, the device is dialed.
func TestNoDialerForARemovedDevice(t *testing.T) {
	a := newTestNode(t, "a")
	id, err := identity.Generate()
	if err != nil {
		t.Fatal(err)
	}
	dialed := func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.dialers[id.ID] != nil
	}
	if a.startDialerIfCurrent(id.ID, a.lifecycleGeneration.Load()) || dialed() {
		t.Error("a device that is not known is dialed")
	}
	must(t, a.AddPeer(config.Peer{ID: id.ID.String(), Name: "late"}))
	if !dialed() {
		t.Fatal("a device that was added is not dialed")
	}
	a.model.RemoveDevice(id.ID)
	waitFor(t, "the end of the calls to a removed device", 30*time.Second, func() bool { return !dialed() })
	must(t, a.AddPeer(config.Peer{ID: id.ID.String(), Name: "late"}))
	if !dialed() {
		t.Error("a device that was added again is not dialed")
	}
}

func TestStopWaitsForIncomingHandler(t *testing.T) {
	n := newTestNode(t, "node")
	conn := newTestBlockingConn()
	ln := newTestOneConnListener(conn)
	n.mu.Lock()
	n.listeners = append(n.listeners, ln)
	n.mu.Unlock()
	n.wg.Add(1)
	go n.acceptLoop(ln)

	select {
	case <-conn.started:
	case <-time.After(2 * time.Second):
		t.Fatal("incoming handler did not start")
	}
	stopped := make(chan struct{})
	go func() {
		n.Stop()
		close(stopped)
	}()
	select {
	case <-stopped:
		t.Fatal("Stop returned while an incoming handler was blocked")
	case <-time.After(100 * time.Millisecond):
	}
	close(conn.unblock)
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("Stop did not finish after the incoming handler was released")
	}
}
