package model

import (
	"sync/atomic"
	"testing"
	"time"

	"hlekkr/core/protocol/pb"
)

// TestClusterConfigsInOrder: a folder is added while the configuration that
// opens the session is being prepared, without it. That one does not reach
// the peer after the one that lists the folder: the peer would take the
// folder for removed and stop sending its index, with nothing to tell so.
func TestClusterConfigsInOrder(t *testing.T) {
	a, b := newSide(t, "a"), newSide(t, "b")
	var calls atomic.Int32
	building, release := make(chan struct{}), make(chan struct{})
	a.m = New(a.id, "a", func() time.Time { return a.now }, Hooks{
		Async: func(fn func()) { fn() },
		GroupStatements: func() []*pb.SignedStatement {
			if calls.Add(1) == 1 {
				close(building)
				<-release
			}
			return nil
		},
	}, nil)
	a.m.SetDevice(Device{ID: b.id})
	a.conn = &memConn{from: a, to: b}

	opened, added := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(opened)
		a.m.OnConnected(a.conn)
	}()
	<-building
	go func() {
		defer close(added)
		a.addFolder(b.id)
	}()
	select {
	case <-added: // it did not wait for the first one
	case <-time.After(300 * time.Millisecond):
	}
	close(release)
	<-opened
	<-added
	if len(b.inbox) != 2 {
		t.Fatalf("%d messages sent", len(b.inbox))
	}
	if last := b.inbox[1].msg.GetClusterConfig(); len(last.GetFolders()) != 1 {
		t.Fatalf("the last configuration sent lists %d folders", len(last.GetFolders()))
	}
}
