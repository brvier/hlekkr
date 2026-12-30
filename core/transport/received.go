package transport

import (
	"net"
	"sync/atomic"
)

// counted counts what arrives on a connection, a message that is only partly
// there included: on a slow link, the sign that the peer is alive.
type counted struct {
	net.Conn
	received atomic.Int64
}

func (c *counted) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	c.received.Add(int64(n))
	return n, err
}

// Received returns how many bytes came from the peer so far.
func (c *Conn) Received() int64 { return c.tls.NetConn().(*counted).received.Load() }
