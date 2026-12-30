package protocol

import (
	"bytes"
	"errors"
	"net"
	"sync"
	"testing"
	"time"

	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
)

// slowConn carries what it is given at a fixed rate, by pieces of 4 KiB.
type slowConn struct {
	net.Conn
	mu    sync.Mutex
	pause time.Duration // per piece
}

func (c *slowConn) Write(b []byte) (n int, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for len(b) > 0 {
		piece := b[:min(len(b), 4<<10)]
		time.Sleep(c.pause)
		k, err := c.Conn.Write(piece)
		n += k
		if err != nil {
			return n, err
		}
		b = b[len(piece):]
	}
	return n, nil
}

// slowSessions links two sessions over a TCP connection that carries
// perSecond bytes in each direction.
func slowSessions(t *testing.T, perSecond int, opts SessionOptions, ha, hb *handler) (*Session, *Session) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	a, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	b, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	pause := time.Second * (4 << 10) / time.Duration(perSecond)
	sa := begun(&slowConn{Conn: a, pause: pause}, identity.DeviceID{1}, opts)
	sb := begun(&slowConn{Conn: b, pause: pause}, identity.DeviceID{2}, opts)
	go sa.Run(ha)
	go sb.Run(hb)
	t.Cleanup(func() { sa.Close("test end"); sb.Close("test end") })
	return sa, sb
}

// A message that takes longer than the timeouts goes through as long as it
// moves: they are for a connection that carries nothing any more.
func TestLargeMessageOverASlowLink(t *testing.T) {
	opts := SessionOptions{PingInterval: 100 * time.Millisecond, IdleTimeout: 700 * time.Millisecond, WriteTimeout: 700 * time.Millisecond}
	hb := &handler{block: echoBlocks}
	sa, sb := slowSessions(t, 512<<10, opts, &handler{block: echoBlocks}, hb)
	update := &pb.IndexUpdate{Folder: "f", IndexId: bytes.Repeat([]byte{7}, 1<<20)}
	if err := sa.Send(&pb.Message{Body: &pb.Message_IndexUpdate{IndexUpdate: update}}); err != nil {
		t.Fatalf("send: %v", err)
	}
	deadline := time.Now().Add(time.Minute)
	for {
		hb.mu.Lock()
		n := len(hb.messages)
		hb.mu.Unlock()
		if n == 1 {
			return
		}
		if sb.Err() != nil || time.Now().After(deadline) {
			t.Fatalf("not received: %v / %v", sa.Err(), sb.Err())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// Several blocks asked at once over a slow link arrive one after the other,
// the last long after the request: each is waited for as long as the link
// brings something, instead of being asked again without end.
func TestBlocksOverASlowLink(t *testing.T) {
	block := bytes.Repeat([]byte("x"), 64<<10)
	hb := &handler{block: func(*pb.BlockRequest) *pb.BlockResponse { return &pb.BlockResponse{Data: block} }}
	opts := SessionOptions{RequestTimeout: 300 * time.Millisecond}
	sa, _ := slowSessions(t, 256<<10, opts, &handler{block: echoBlocks}, hb)
	errs := make(chan error, 8)
	start := time.Now()
	for range cap(errs) {
		go func() {
			resp, err := sa.RequestBlock(t.Context(), &pb.BlockRequest{Name: "video"})
			if err == nil && !bytes.Equal(resp.Data, block) {
				err = errors.New("wrong data")
			}
			errs <- err
		}()
	}
	for range cap(errs) {
		if err := <-errs; err != nil {
			t.Errorf("after %v: %v", time.Since(start), err)
		}
	}
	if d := time.Since(start); d < 3*opts.RequestTimeout {
		t.Fatalf("the link is not slow: %v", d)
	}
}

// A peer that is there but does not answer is given up: another one may have
// the block. The pings it sends are no progress.
func TestSilentPeerIsGivenUp(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	hb := &handler{block: func(*pb.BlockRequest) *pb.BlockResponse { <-release; return &pb.BlockResponse{} }}
	opts := SessionOptions{PingInterval: 20 * time.Millisecond, IdleTimeout: time.Minute, RequestTimeout: 200 * time.Millisecond}
	sa, _, _, _ := sessions(t, opts, &handler{block: echoBlocks}, hb)
	start := time.Now()
	if _, err := sa.RequestBlock(t.Context(), &pb.BlockRequest{Name: "x"}); !errors.Is(err, ErrNoAnswer) {
		t.Fatalf("err = %v", err)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("given up after %v", d)
	}
	if sa.Err() != nil {
		t.Fatalf("the session is closed: %v", sa.Err())
	}
}

// Nor is a request waited for without end on a connection that brings a lot
// of other things, and never its answer.
func TestRequestLeftUnansweredIsGivenUp(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	hb := &handler{block: func(*pb.BlockRequest) *pb.BlockResponse { <-release; return &pb.BlockResponse{} }}
	sa, sb, _, _ := sessions(t, SessionOptions{RequestTimeout: 50 * time.Millisecond}, &handler{block: echoBlocks}, hb)
	go func() {
		other := &pb.Message{Body: &pb.Message_BlockResponse{BlockResponse: &pb.BlockResponse{Id: 1 << 40, Data: make([]byte, 15<<20)}}}
		for sb.Send(other) == nil {
		}
	}()
	answer := make(chan error, 1)
	go func() {
		_, err := sa.RequestBlock(t.Context(), &pb.BlockRequest{Name: "x"})
		answer <- err
	}()
	select {
	case err := <-answer:
		if !errors.Is(err, ErrNoAnswer) {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(time.Minute):
		t.Fatal("still waited for")
	}
}
