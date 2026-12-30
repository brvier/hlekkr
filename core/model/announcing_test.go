package model

import (
	"testing"

	"hlekkr/core/protocol/pb"
)

// watchedConn tells, for each index update it is given, whether the sender
// still has something to announce.
type watchedConn struct {
	*memConn
	announcing []bool
}

func (c *watchedConn) Send(msg *pb.Message) error {
	if msg.GetIndexUpdate() != nil {
		c.announcing = append(c.announcing, c.from.m.Announcing())
	}
	return c.memConn.Send(msg)
}

// TestAnnouncing: a device has something to announce until its whole index is
// on its way to those connected, and not to those that are not.
func TestAnnouncing(t *testing.T) {
	a, b := newSide(t, "a"), newSide(t, "b")
	a.addFolder(b.id)
	b.addFolder(a.id)
	a.fs.WriteFile("photo.jpg", []byte("a photo"), a.now)
	if _, err := a.eng.Scan(t.Context()); err != nil {
		t.Fatal(err)
	}
	if a.m.Announcing() {
		t.Error("something to announce, and no one to hear it")
	}
	a.m.SetDevice(Device{ID: b.id})
	b.m.SetDevice(Device{ID: a.id})
	conn := &watchedConn{memConn: &memConn{from: a, to: b}}
	a.conn, b.conn = conn.memConn, &memConn{from: b, to: a}
	a.m.OnConnected(conn)
	b.m.OnConnected(b.conn)
	for len(a.inbox) > 0 {
		e := a.inbox[0]
		a.inbox = a.inbox[1:]
		if err := a.m.OnMessage(conn, e.msg); err != nil {
			t.Fatal(err)
		}
	}
	if len(conn.announcing) != 1 || !conn.announcing[0] {
		t.Errorf("while the index is being sent: %v", conn.announcing)
	}
	if a.m.Announcing() {
		t.Error("something to announce once the index is sent")
	}
}
