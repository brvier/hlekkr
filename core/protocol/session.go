package protocol

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
)

// MessageConn is an authenticated message stream (transport.Conn).
type MessageConn interface {
	ReadMessage() (*pb.Message, error)
	WriteMessage(*pb.Message) error
	SetReadDeadline(time.Time) error
	SetWriteDeadline(time.Time) error
	RemoteAddr() net.Addr
	Close() error
}

// Handler receives what a session reads.
type Handler interface {
	// OnMessage handles ordered messages (cluster config, index updates,
	// statements). It runs on the session's reader and must not send on
	// the same session synchronously. An error closes the session.
	OnMessage(s *Session, m *pb.Message) error
	// OnBlockRequest answers a peer's block request. It runs in its own
	// goroutine.
	OnBlockRequest(s *Session, req *pb.BlockRequest) *pb.BlockResponse
}

// SessionOptions tune a session; zero values mean the defaults.
type SessionOptions struct {
	// PingInterval: a Ping is sent when nothing else was sent for this long.
	PingInterval time.Duration
	// IdleTimeout: the session is closed when nothing was received for
	// this long (several missed pings).
	IdleTimeout time.Duration
	// WriteTimeout bounds one message write.
	WriteTimeout time.Duration
	// MaxPendingRequests bounds the block requests served concurrently
	// for the peer; beyond it requests are answered "busy" at once so the
	// reader never blocks.
	MaxPendingRequests int
}

func (o *SessionOptions) defaults() {
	if o.PingInterval == 0 {
		o.PingInterval = 90 * time.Second
	}
	if o.IdleTimeout == 0 {
		o.IdleTimeout = 4*o.PingInterval + 30*time.Second
	}
	if o.WriteTimeout == 0 {
		o.WriteTimeout = 2 * time.Minute
	}
	if o.MaxPendingRequests == 0 {
		o.MaxPendingRequests = 64
	}
}

var (
	// ErrSessionClosed is returned by operations on a closed session.
	ErrSessionClosed = errors.New("session closed")
	// ErrBusy is a block error code: too many concurrent requests.
	ErrBusy = errors.New("peer busy")
)

// PeerClosedError carries the reason a peer gave in its Close message.
type PeerClosedError struct{ Reason string }

func (e *PeerClosedError) Error() string { return "closed by peer: " + e.Reason }

// Session runs the message exchange with one authenticated peer. It
// implements model.PeerConn.
type Session struct {
	conn MessageConn
	peer identity.DeviceID
	opts SessionOptions

	writeMu  sync.Mutex
	lastSent atomic.Int64

	nextID  atomic.Uint64
	mu      sync.Mutex
	pending map[uint64]chan *pb.BlockResponse
	serving int

	closeOnce sync.Once
	closed    chan struct{}
	closeErr  error
}

// NewSession wraps an authenticated connection with peer.
func NewSession(conn MessageConn, peer identity.DeviceID, opts SessionOptions) *Session {
	opts.defaults()
	return &Session{
		conn:    conn,
		peer:    peer,
		opts:    opts,
		pending: map[uint64]chan *pb.BlockResponse{},
		closed:  make(chan struct{}),
	}
}

// DeviceID returns the peer's identity.
func (s *Session) DeviceID() identity.DeviceID { return s.peer }

// RemoteAddr returns the peer's network address.
func (s *Session) RemoteAddr() string { return s.conn.RemoteAddr().String() }

// Done is closed when the session ends.
func (s *Session) Done() <-chan struct{} { return s.closed }

// Err returns why the session ended (nil while it runs).
func (s *Session) Err() error {
	select {
	case <-s.closed:
		return s.closeErr
	default:
		return nil
	}
}

// Send writes one message. Safe for concurrent use; blocks for
// backpressure up to the write timeout.
func (s *Session) Send(m *pb.Message) error {
	select {
	case <-s.closed:
		return ErrSessionClosed
	default:
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.conn.SetWriteDeadline(time.Now().Add(s.opts.WriteTimeout))
	if err := s.conn.WriteMessage(m); err != nil {
		s.fail(fmt.Errorf("write: %w", err))
		return err
	}
	s.lastSent.Store(time.Now().UnixNano())
	return nil
}

// RequestBlock sends a block request and waits for the matching response.
func (s *Session) RequestBlock(ctx context.Context, req *pb.BlockRequest) (*pb.BlockResponse, error) {
	id := s.nextID.Add(1)
	ch := make(chan *pb.BlockResponse, 1)
	s.mu.Lock()
	s.pending[id] = ch
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.pending, id)
		s.mu.Unlock()
	}()
	r := proto.Clone(req).(*pb.BlockRequest)
	r.Id = id
	if err := s.Send(&pb.Message{Body: &pb.Message_BlockRequest{BlockRequest: r}}); err != nil {
		return nil, err
	}
	select {
	case resp := <-ch:
		return resp, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-s.closed:
		return nil, ErrSessionClosed
	}
}

// Close sends a Close message with the reason and ends the session.
func (s *Session) Close(reason string) {
	select {
	case <-s.closed:
		return
	default:
	}
	if s.writeMu.TryLock() {
		s.conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
		s.conn.WriteMessage(&pb.Message{Body: &pb.Message_Close{Close: &pb.Close{Reason: reason}}})
		s.writeMu.Unlock()
	}
	s.fail(fmt.Errorf("closed locally: %s", reason))
}

func (s *Session) fail(err error) {
	s.closeOnce.Do(func() {
		s.closeErr = err
		close(s.closed)
		s.conn.Close()
	})
}

// Run reads messages until the session ends and returns the reason.
func (s *Session) Run(h Handler) error {
	go s.pinger()
	for {
		s.conn.SetReadDeadline(time.Now().Add(s.opts.IdleTimeout))
		m, err := s.conn.ReadMessage()
		if err != nil {
			select {
			case <-s.closed:
			default:
				s.fail(fmt.Errorf("read: %w", err))
			}
			return s.closeErr
		}
		if err := s.dispatch(h, m); err != nil {
			s.Close(err.Error())
			return s.closeErr
		}
	}
}

func (s *Session) dispatch(h Handler, m *pb.Message) error {
	switch b := m.Body.(type) {
	case *pb.Message_Ping:
		return nil
	case *pb.Message_Close:
		s.fail(&PeerClosedError{Reason: b.Close.Reason})
		return nil
	case *pb.Message_Auth:
		return errors.New("unexpected Auth")
	case *pb.Message_BlockResponse:
		s.mu.Lock()
		ch := s.pending[b.BlockResponse.Id]
		s.mu.Unlock()
		if ch != nil {
			select {
			case ch <- b.BlockResponse:
			default:
			}
		}
		return nil
	case *pb.Message_BlockRequest:
		req := b.BlockRequest
		s.mu.Lock()
		busy := s.serving >= s.opts.MaxPendingRequests
		if !busy {
			s.serving++
		}
		s.mu.Unlock()
		if busy {
			go s.Send(&pb.Message{Body: &pb.Message_BlockResponse{BlockResponse: &pb.BlockResponse{
				Id: req.Id, Error: pb.BlockError_BLOCK_BUSY}}})
			return nil
		}
		go func() {
			defer func() {
				s.mu.Lock()
				s.serving--
				s.mu.Unlock()
			}()
			resp := h.OnBlockRequest(s, req)
			resp.Id = req.Id
			s.Send(&pb.Message{Body: &pb.Message_BlockResponse{BlockResponse: resp}})
		}()
		return nil
	default:
		return h.OnMessage(s, m)
	}
}

func (s *Session) pinger() {
	t := time.NewTicker(s.opts.PingInterval / 2)
	defer t.Stop()
	for {
		select {
		case <-s.closed:
			return
		case <-t.C:
			if time.Since(time.Unix(0, s.lastSent.Load())) >= s.opts.PingInterval/2 {
				s.Send(&pb.Message{Body: &pb.Message_Ping{Ping: &pb.Ping{}}})
			}
		}
	}
}
