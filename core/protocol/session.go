package protocol

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
)

// Stream is an authenticated connection (transport.Conn).
type Stream interface {
	io.ReadWriteCloser
	SetReadDeadline(time.Time) error
	SetWriteDeadline(time.Time) error
	RemoteAddr() net.Addr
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
	// WriteTimeout: the session is closed when the connection takes nothing
	// more of a message for this long. Like IdleTimeout, it does not bound a
	// whole message: a large one on a slow link takes the time it needs.
	WriteTimeout time.Duration
	// RequestTimeout: a block request is given up when the connection
	// brought or took nothing but pings for this long.
	RequestTimeout time.Duration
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
	if o.RequestTimeout == 0 {
		o.RequestTimeout = 2 * time.Minute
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
	// ErrNoAnswer: the peer did not answer a block request.
	ErrNoAnswer = errors.New("no answer to a block request")
)

const (
	// maxRefused is how many refusals of block requests wait to be sent. A
	// device asks for a few blocks per folder at a time: one that goes
	// further does not read what it is answered.
	maxRefused = 4096
	// maxReason bounds the reason a peer gives when it closes the session.
	maxReason = 512
	// writePiece is how much of a message is written at once, with
	// WriteTimeout for each: enough not to add records to the stream.
	writePiece = 64 << 10
	// requestProgress is more than the pings bring during RequestTimeout, and
	// requestBehind more than what a peer may send ahead of an answer: every
	// block it serves at a time, and the index of a few folders.
	requestProgress = 1 << 10
	requestBehind   = 256 << 20
)

// PeerClosedError carries the reason a peer gave in its Close message.
type PeerClosedError struct{ Reason string }

func (e *PeerClosedError) Error() string { return "closed by peer: " + e.Reason }

// Session runs the message exchange with one authenticated peer. It
// implements model.PeerConn.
type Session struct {
	conn Stream
	peer identity.DeviceID
	opts SessionOptions

	writeMu  sync.Mutex
	lastSent atomic.Int64
	// begun is closed once the cluster configuration was sent (Send).
	begun     chan struct{}
	beginOnce sync.Once
	// moved counts the bytes carried so far in both directions, those of an
	// incomplete message included.
	moved atomic.Int64

	nextID  atomic.Uint64
	mu      sync.Mutex
	pending map[uint64]chan *pb.BlockResponse
	serving int
	// refused are the block requests to answer "busy" (refuse).
	refused chan uint64

	closeOnce sync.Once
	closed    chan struct{}
	closeErr  error
}

// NewSession wraps an authenticated connection with peer.
func NewSession(conn Stream, peer identity.DeviceID, opts SessionOptions) *Session {
	opts.defaults()
	return &Session{
		conn:    conn,
		peer:    peer,
		opts:    opts,
		pending: map[uint64]chan *pb.BlockResponse{},
		refused: make(chan uint64, maxRefused),
		begun:   make(chan struct{}),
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

// incoming reads the connection; each piece of a message has the idle time
// to come.
type incoming struct{ s *Session }

func (in incoming) Read(b []byte) (int, error) {
	in.s.conn.SetReadDeadline(time.Now().Add(in.s.opts.IdleTimeout))
	n, err := in.s.conn.Read(b)
	in.s.moved.Add(int64(n))
	return n, err
}

// outgoing writes the connection; each piece of a message has timeout to go.
type outgoing struct {
	s       *Session
	timeout time.Duration
}

func (out outgoing) Write(b []byte) (n int, err error) {
	for n < len(b) && err == nil {
		out.s.conn.SetWriteDeadline(time.Now().Add(out.timeout))
		var k int
		k, err = out.s.conn.Write(b[n:min(len(b), n+writePiece)])
		out.s.moved.Add(int64(k))
		n += k
	}
	return n, err
}

// Send writes one message. Safe for concurrent use; blocks for
// backpressure, as long as the connection takes something. A message that
// cannot be built (ErrNotSent) is the caller's business: the session goes on.
//
// The first message of a session is the cluster configuration, whoever is
// ready before: a device that is being paired takes it for the answer
// "already paired" (docs/CRYPTO.md §5). Any other one waits for it.
func (s *Session) Send(m *pb.Message) error {
	if m.GetClusterConfig() == nil {
		select {
		case <-s.begun:
		case <-s.closed:
		}
	}
	select {
	case <-s.closed:
		return ErrSessionClosed
	default:
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := WriteMessage(outgoing{s, s.opts.WriteTimeout}, m); err != nil {
		if !errors.Is(err, ErrNotSent) {
			s.fail(fmt.Errorf("write: %w", err))
		}
		return err
	}
	s.lastSent.Store(time.Now().UnixNano())
	if m.GetClusterConfig() != nil {
		s.begin()
	}
	return nil
}

func (s *Session) begin() { s.beginOnce.Do(func() { close(s.begun) }) }

// RequestBlock sends a block request and waits for the matching response: a
// slow link may first have to carry everything that was asked before. It is
// given up when the connection moves nothing any more, or when it brought a
// lot since and still not the answer.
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
	t := time.NewTicker(s.opts.RequestTimeout)
	defer t.Stop()
	asked := s.moved.Load()
	last := asked
	for {
		select {
		case resp := <-ch:
			return resp, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-s.closed:
			return nil, ErrSessionClosed
		case <-t.C:
			now := s.moved.Load()
			if now-last < requestProgress || now-asked > requestBehind {
				return nil, ErrNoAnswer
			}
			last = now
		}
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
		WriteMessage(outgoing{s, 2 * time.Second}, &pb.Message{Body: &pb.Message_Close{Close: &pb.Close{Reason: reason}}})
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
	go s.refuse()
	for {
		m, err := ReadMessage(incoming{s}, MaxMessageSize)
		if cause := s.Err(); cause != nil {
			// Closed meanwhile, for another session perhaps: what had
			// already been received is not handled any more.
			return cause
		}
		if err != nil {
			s.fail(fmt.Errorf("read: %w", err))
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
		s.fail(&PeerClosedError{Reason: Printable(b.Close.Reason, maxReason)})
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
			select {
			case s.refused <- req.Id:
				return nil
			default:
				return errors.New("too many block requests")
			}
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

// refuse answers "busy" to the block requests beyond MaxPendingRequests, one
// at a time: a peer that asks without reading costs one goroutine.
func (s *Session) refuse() {
	for {
		select {
		case <-s.closed:
			return
		case id := <-s.refused:
			s.Send(&pb.Message{Body: &pb.Message_BlockResponse{BlockResponse: &pb.BlockResponse{
				Id: id, Error: pb.BlockError_BLOCK_BUSY}}})
		}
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
