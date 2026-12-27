package node

import (
	"io"
	"net"
	"strconv"
	"sync"
	"testing"
	"time"

	"hlekkr/core/identity"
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
