package protocol

import (
	"context"
	"errors"
	"net"
	"sync"
	"testing"
	"time"

	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
)

type handler struct {
	mu       sync.Mutex
	messages []*pb.Message
	block    func(req *pb.BlockRequest) *pb.BlockResponse
}

func (h *handler) OnMessage(s *Session, m *pb.Message) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.messages = append(h.messages, m)
	if m.GetDeviceRevoke() != nil {
		return errors.New("refused")
	}
	return nil
}

func (h *handler) OnBlockRequest(s *Session, req *pb.BlockRequest) *pb.BlockResponse {
	return h.block(req)
}

// begun is a session that already sent its cluster configuration.
func begun(conn Stream, peer identity.DeviceID, opts SessionOptions) *Session {
	s := NewSession(conn, peer, opts)
	s.begin()
	return s
}

func sessions(t *testing.T, opts SessionOptions, ha, hb *handler) (*Session, *Session, chan error, chan error) {
	a, b := net.Pipe()
	sa := begun(a, identity.DeviceID{1}, opts) // no TLS: the session does not care
	sb := begun(b, identity.DeviceID{2}, opts)
	ea, eb := make(chan error, 1), make(chan error, 1)
	go func() { ea <- sa.Run(ha) }()
	go func() { eb <- sb.Run(hb) }()
	t.Cleanup(func() { sa.Close("test end"); sb.Close("test end") })
	return sa, sb, ea, eb
}

func echoBlocks(req *pb.BlockRequest) *pb.BlockResponse {
	return &pb.BlockResponse{Data: []byte(req.Name)}
}

func TestConcurrentBlockRequestsAreCorrelated(t *testing.T) {
	hb := &handler{block: func(req *pb.BlockRequest) *pb.BlockResponse {
		// Answer out of order.
		time.Sleep(time.Duration(len(req.Name)%5) * time.Millisecond)
		return echoBlocks(req)
	}}
	sa, _, _, _ := sessions(t, SessionOptions{}, &handler{block: echoBlocks}, hb)
	var wg sync.WaitGroup
	for i := range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			name := string(rune('a'+i%26)) + string(make([]byte, i))
			resp, err := sa.RequestBlock(context.Background(), &pb.BlockRequest{Name: name})
			if err != nil || string(resp.Data) != name {
				t.Errorf("request %d: %v %q", i, err, resp.GetData())
			}
		}()
	}
	wg.Wait()
}

func TestOverloadedPeerAnswersBusy(t *testing.T) {
	release := make(chan struct{})
	hb := &handler{block: func(req *pb.BlockRequest) *pb.BlockResponse {
		<-release
		return echoBlocks(req)
	}}
	sa, _, _, _ := sessions(t, SessionOptions{MaxPendingRequests: 2}, &handler{block: echoBlocks}, hb)
	results := make(chan *pb.BlockResponse, 3)
	for range 3 {
		go func() {
			resp, _ := sa.RequestBlock(context.Background(), &pb.BlockRequest{Name: "x"})
			results <- resp
		}()
	}
	first := <-results
	if first.GetError() != pb.BlockError_BLOCK_BUSY {
		t.Fatalf("first answer = %v, want busy", first)
	}
	close(release)
	for range 2 {
		if r := <-results; r.GetError() != pb.BlockError_BLOCK_OK {
			t.Fatalf("answer = %v", r)
		}
	}
}

func TestHandlerErrorClosesBothSides(t *testing.T) {
	hb := &handler{block: echoBlocks}
	sa, sb, ea, eb := sessions(t, SessionOptions{}, &handler{block: echoBlocks}, hb)
	if err := sa.Send(&pb.Message{Body: &pb.Message_DeviceRevoke{DeviceRevoke: &pb.DeviceRevoke{}}}); err != nil {
		t.Fatal(err)
	}
	errB := <-eb
	errA := <-ea
	var pc *PeerClosedError
	if !errors.As(errA, &pc) || pc.Reason != "refused" {
		t.Fatalf("a: %v", errA)
	}
	if errB == nil || sb.Err() == nil {
		t.Fatal("b must be closed")
	}
	if _, err := sa.RequestBlock(context.Background(), &pb.BlockRequest{}); err == nil {
		t.Fatal("request on a closed session succeeded")
	}
}

func TestIdlePeerTimesOut(t *testing.T) {
	a, b := net.Pipe()
	defer b.Close()
	s := begun(a, identity.DeviceID{1}, SessionOptions{PingInterval: 40 * time.Millisecond, IdleTimeout: 100 * time.Millisecond})
	// The far end reads (so pings can be written) but never answers.
	go func() {
		buf := make([]byte, 1024)
		for {
			if _, err := b.Read(buf); err != nil {
				return
			}
		}
	}()
	start := time.Now()
	err := s.Run(&handler{block: echoBlocks})
	if err == nil || time.Since(start) > 2*time.Second {
		t.Fatalf("err = %v after %v", err, time.Since(start))
	}
}

func TestPingsKeepSessionAlive(t *testing.T) {
	opts := SessionOptions{PingInterval: 40 * time.Millisecond, IdleTimeout: 100 * time.Millisecond}
	sa, sb, _, _ := sessions(t, opts, &handler{block: echoBlocks}, &handler{block: echoBlocks})
	time.Sleep(400 * time.Millisecond)
	if sa.Err() != nil || sb.Err() != nil {
		t.Fatalf("session died while idle: %v / %v", sa.Err(), sb.Err())
	}
}

// The cluster configuration is the first message of a session, whoever else
// had something to send before it was ready: a device that is being paired
// takes the first one it reads for the answer.
func TestConfigurationGoesFirst(t *testing.T) {
	a, b := net.Pipe()
	defer b.Close()
	s := NewSession(a, identity.DeviceID{1}, SessionOptions{})
	defer s.Close("test end")
	var senders sync.WaitGroup
	for range 3 {
		senders.Go(func() { s.Send(&pb.Message{Body: &pb.Message_ProblemReport{ProblemReport: &pb.ProblemReport{}}}) })
	}
	time.Sleep(20 * time.Millisecond) // they had time to send, if nothing held them
	senders.Go(func() { s.Send(&pb.Message{Body: &pb.Message_ClusterConfig{ClusterConfig: &pb.ClusterConfig{}}}) })
	b.SetReadDeadline(time.Now().Add(30 * time.Second))
	for i := range 4 {
		m, err := ReadMessage(b, MaxMessageSize)
		if err != nil {
			t.Fatal(err)
		}
		if first := m.GetClusterConfig() != nil; first != (i == 0) {
			t.Fatalf("message %d is %T", i, m.Body)
		}
	}
	senders.Wait()

	// Nor does anyone wait for a session that ends before it.
	s = NewSession(a, identity.DeviceID{1}, SessionOptions{})
	senders.Go(func() { s.Send(&pb.Message{Body: &pb.Message_ProblemReport{ProblemReport: &pb.ProblemReport{}}}) })
	s.Close("replaced")
	senders.Wait()
}
