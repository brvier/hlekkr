package node

import (
	"context"
	"sync"
	"time"

	"hlekkr/core/protocol/pb"
)

// probeTimeout is how long a peer has to show that it is still there: the
// radio of a phone that wakes up, then a busy link, take a few seconds.
var probeTimeout = 10 * time.Second

// closeSilent ends the sessions whose peer shows no sign of life: it lost
// its power, or the network between forgot the connection, and no close
// reached this device. Without this a phone would trust such a session until
// the idle timeout, which only counts the time it is awake; its dialer calls
// again as soon as the session ends.
func (n *Node) closeSilent() {
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()
	var wg sync.WaitGroup
	for _, e := range n.openSessions() {
		wg.Go(func() {
			if !e.answers(ctx) {
				e.s.Close("no answer")
			}
		})
	}
	wg.Wait()
}

// answers reports whether the peer is still there. A ping has no answer; a
// block request has one from every version, and this one names no folder: it
// is refused, and costs nothing.
func (e *sessionEntry) answers(ctx context.Context) bool {
	answered := make(chan bool, 1)
	go func() {
		// Sending may last much longer than ctx when the connection is dead.
		_, err := e.s.RequestBlock(ctx, &pb.BlockRequest{})
		answered <- err == nil
	}()
	// What had already arrived, perhaps while this device slept, says
	// nothing of the peer now: it is read by then.
	select {
	case ok := <-answered:
		return ok
	case <-time.After(probeTimeout / 10):
	}
	before := e.conn.Received()
	select {
	case ok := <-answered:
		return ok
	case <-ctx.Done():
		// On a slow link the answer comes after what the peer was sending.
		return e.conn.Received() != before
	}
}
