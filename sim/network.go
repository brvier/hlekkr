package sim

import (
	"context"
	"errors"
	"fmt"

	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
)

// link joins two devices, when it is up.
type link struct {
	a, b int
	up   bool
	// forbidden links never come up (devices that only meet through the
	// untrusted node).
	forbidden bool
	conns     [2]*conn         // conns[0] is a's end (talks to b), conns[1] is b's end
	queue     [2][]*pb.Message // queue[0]: a -> b, queue[1]: b -> a
}

// conn is one end of a link, as the model of a device sees it.
type conn struct {
	c      *Cluster
	l      *link
	dir    int // 0: owned by a, 1: owned by b
	closed bool
}

func (k *conn) from() *Node {
	if k.dir == 0 {
		return k.c.nodes[k.l.a]
	}
	return k.c.nodes[k.l.b]
}

func (k *conn) to() *Node {
	if k.dir == 0 {
		return k.c.nodes[k.l.b]
	}
	return k.c.nodes[k.l.a]
}

func (k *conn) DeviceID() identity.DeviceID { return k.to().id }
func (k *conn) RemoteAddr() string          { return "sim:" + k.to().name }

var errClosed = errors.New("connection closed")

func (k *conn) Send(m *pb.Message) error {
	if k.closed {
		return errClosed
	}
	if k.from().old {
		m = asBefore(m)
	}
	k.l.queue[k.dir] = append(k.l.queue[k.dir], m)
	return nil
}

func (k *conn) RequestBlock(ctx context.Context, req *pb.BlockRequest) (*pb.BlockResponse, error) {
	k.from().awaitBlock(req.Name)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if k.closed {
		return nil, errClosed
	}
	resp := k.to().model.HandleBlockRequest(k.from().id, req)
	if k.c.mode == MaliciousVault && k.to().untrusted {
		resp = k.c.tamperBlock(k.from(), resp)
	}
	if k.from().untrusted {
		k.c.leakCheck(resp)
	}
	return resp, nil
}

func (k *conn) Close(reason string) { k.c.disconnect(k.l) }

func (c *Cluster) connect(l *link) {
	if l.up || l.forbidden {
		return
	}
	l.up = true
	l.conns = [2]*conn{{c: c, l: l, dir: 0}, {c: c, l: l, dir: 1}}
	l.queue = [2][]*pb.Message{}
	c.nodes[l.a].model.OnConnected(l.conns[0])
	c.nodes[l.b].model.OnConnected(l.conns[1])
}

func (c *Cluster) disconnect(l *link) {
	if !l.up {
		return
	}
	l.up = false
	l.conns[0].closed, l.conns[1].closed = true, true
	l.queue = [2][]*pb.Message{}
	c.nodes[l.a].model.OnDisconnected(l.conns[0], errClosed)
	c.nodes[l.b].model.OnDisconnected(l.conns[1], errClosed)
}

// deliver hands up to n queued messages of one direction to the receiver.
func (c *Cluster) deliver(l *link, dir, n int) (int, error) {
	done := 0
	for done < n && l.up && len(l.queue[dir]) > 0 {
		msg := l.queue[dir][0]
		l.queue[dir] = l.queue[dir][1:]
		recv := l.conns[1-dir]
		if c.mode == MaliciousVault && recv.to().untrusted {
			msg = c.tamperMessage(recv.from(), msg)
		}
		if recv.from().untrusted {
			c.leakCheck(msg)
		}
		if err := recv.from().model.OnMessage(recv, msg); err != nil {
			return done, fmt.Errorf("%s handling %T: %w", recv.from().name, msg.Body, err)
		}
		recv.from().news++
		done++
	}
	return done, nil
}

func (c *Cluster) deliverAll() (int, error) {
	total := 0
	for {
		moved := 0
		for _, l := range c.links {
			for dir := range 2 {
				n, err := c.deliver(l, dir, 1<<30)
				if err != nil {
					return total, err
				}
				moved += n
			}
		}
		total += moved
		if moved == 0 {
			return total, nil
		}
	}
}
