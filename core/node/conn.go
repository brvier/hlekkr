package node

import (
	"bytes"
	"context"
	"errors"
	"math/rand/v2"
	"net"
	"slices"
	"time"

	"hlekkr/core/identity"
	"hlekkr/core/model"
	"hlekkr/core/protocol"
	"hlekkr/core/protocol/pb"
	"hlekkr/core/transport"
)

type sessionEntry struct {
	s *protocol.Session
	// client is the device that dialed this connection.
	client identity.DeviceID
}

type dialer struct {
	kick chan struct{}
	stop context.CancelFunc
}

func (n *Node) transportOptions() transport.Options {
	return transport.Options{Identity: n.id, Name: n.model.Name(), ProtocolMin: n.opts.ProtocolMin, ProtocolMax: n.opts.ProtocolMax}
}

// ---------------------------------------------------------------- incoming

func (n *Node) acceptLoop(ln net.Listener) {
	defer n.wg.Done()
	for {
		raw, err := ln.Accept()
		if err != nil {
			if n.ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			time.Sleep(100 * time.Millisecond)
			continue
		}
		go n.handleIncoming(raw)
	}
}

func (n *Node) handleIncoming(raw net.Conn) {
	ctx, cancel := context.WithTimeout(n.ctx, transport.DefaultTimeout)
	defer cancel()
	c, err := transport.Server(ctx, raw, n.transportOptions(), n.acceptPeer)
	if err != nil {
		n.connectionFailed(raw.RemoteAddr().String(), err)
		return
	}
	if !n.model.IsKnown(c.Peer.ID) {
		// Accepted only because a pairing token is valid.
		n.servePairing(c)
		return
	}
	n.startSession(c, false)
}

// acceptPeer is called with an authenticated client, before this device
// reveals anything about itself.
func (n *Node) acceptPeer(p transport.Peer) error {
	if n.model.IsKnown(p.ID) {
		return nil
	}
	if n.tokens.Active() {
		// Pairing window: the session may only carry a PairRequest
		// (docs/CRYPTO.md §5).
		return nil
	}
	n.mu.Lock()
	last := n.rejected[p.ID]
	report := n.now().Sub(last) > 10*time.Minute
	if report {
		n.rejected[p.ID] = n.now()
	}
	n.mu.Unlock()
	if report {
		n.publish(model.Event{Type: "device-rejected", Device: p.ID.String(), Message: "unknown device " + p.Name})
	}
	return errors.New("unknown device")
}

func (n *Node) connectionFailed(addr string, err error) {
	var ie *transport.IncompatibleError
	switch {
	case errors.As(err, &ie):
		msg := ie.Error()
		n.mu.Lock()
		first := n.incompat[ie.Peer.ID] == ""
		n.incompat[ie.Peer.ID] = msg
		n.mu.Unlock()
		if first {
			n.publish(model.Event{Type: "protocol-incompatible", Device: ie.Peer.ID.String(), Message: msg})
		}
	case errors.Is(err, transport.ErrUnexpectedPeer):
		n.publish(model.Event{Type: "unexpected-peer", Message: "address " + addr + " answers with another device"})
	}
	n.log.Debug("connection failed", "addr", addr, "err", err)
}

// ---------------------------------------------------------------- outgoing

func (n *Node) startDialer(id identity.DeviceID) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.ctx == nil || n.dialers[id] != nil {
		return
	}
	ctx, cancel := context.WithCancel(n.ctx)
	d := &dialer{kick: make(chan struct{}, 1), stop: cancel}
	n.dialers[id] = d
	n.wg.Add(1)
	go n.dialLoop(ctx, id, d)
	if n.disc != nil {
		// A new device may already be on the LAN: ask now rather than at
		// the next periodic query.
		n.disc.Query()
	}
}

func (n *Node) stopDialer(id identity.DeviceID) {
	n.mu.Lock()
	d := n.dialers[id]
	delete(n.dialers, id)
	n.mu.Unlock()
	if d != nil {
		d.stop()
	}
}

func (n *Node) kickDialer(id identity.DeviceID) {
	n.mu.Lock()
	d := n.dialers[id]
	n.mu.Unlock()
	if d != nil {
		signal(d.kick)
	}
}

// discoveredTTL is how long an address found on the LAN is tried.
const discoveredTTL = 15 * time.Minute

// peerAddresses lists the addresses to try, in order: configured ones, then
// those found by local discovery (SPEC.md §6).
func (n *Node) peerAddresses(id identity.DeviceID) []string {
	d, ok := n.model.Device(id)
	if !ok {
		return nil
	}
	out := slices.Clone(d.Addresses)
	n.mu.Lock()
	defer n.mu.Unlock()
	var found []string
	for a, seen := range n.discovered[id] {
		if n.now().Sub(seen) < discoveredTTL && !slices.Contains(out, a) {
			found = append(found, a)
		}
	}
	slices.Sort(found)
	return append(out, found...)
}

// deviceFound is called by local discovery.
func (n *Node) deviceFound(id identity.DeviceID, addr string) {
	if !n.model.IsKnown(id) {
		return
	}
	n.mu.Lock()
	m := n.discovered[id]
	if m == nil {
		m = map[string]time.Time{}
		n.discovered[id] = m
	}
	_, had := m[addr]
	m[addr] = n.now()
	n.mu.Unlock()
	if !had {
		n.log.Debug("device found on the local network", "device", id.Short(), "addr", addr)
	}
	if !n.model.Connected(id) {
		n.kickDialer(id)
	}
}

func (n *Node) dialLoop(ctx context.Context, id identity.DeviceID, d *dialer) {
	defer n.wg.Done()
	backoff := time.Second
	for {
		if ctx.Err() != nil {
			return
		}
		var sessionDone <-chan struct{}
		if s := n.session(id); s != nil {
			sessionDone = s.Done()
		} else if addrs := n.peerAddresses(id); len(addrs) > 0 {
			connected := false
			for _, a := range addrs {
				if s := n.dial(ctx, id, a); s != nil {
					sessionDone = s.Done()
					connected = true
					break
				}
			}
			if connected {
				backoff = time.Second
			} else {
				backoff = min(2*backoff, n.opts.DialBackoffMax)
			}
		}
		var wait <-chan time.Time
		if sessionDone == nil {
			// ±20% jitter so that two devices do not keep dialing in step.
			j := time.Duration(float64(backoff) * (0.8 + 0.4*rand.Float64()))
			wait = time.After(j)
		}
		select {
		case <-ctx.Done():
			return
		case <-d.kick:
		case <-sessionDone:
		case <-wait:
		}
	}
}

func (n *Node) dial(ctx context.Context, id identity.DeviceID, addr string) *protocol.Session {
	dctx, cancel := context.WithTimeout(ctx, transport.DefaultTimeout)
	defer cancel()
	var nd net.Dialer
	raw, err := nd.DialContext(dctx, "tcp", addr)
	if err != nil {
		return nil
	}
	c, err := transport.Client(dctx, raw, n.transportOptions(), id)
	if err != nil {
		n.connectionFailed(addr, err)
		return nil
	}
	return n.startSession(c, true)
}

func (n *Node) session(id identity.DeviceID) *protocol.Session {
	n.mu.Lock()
	defer n.mu.Unlock()
	if e := n.sessions[id]; e != nil {
		return e.s
	}
	return nil
}

// ---------------------------------------------------------------- sessions

var errDuplicate = errors.New("duplicate connection")

// startSession registers an authenticated connection. When both devices
// dialed each other, both keep the connection dialed by the device with the
// smaller ID, so they agree without talking.
func (n *Node) startSession(c *transport.Conn, outgoing bool) *protocol.Session {
	id := c.Peer.ID
	client := id
	if outgoing {
		client = n.id.ID
	}
	preferred := n.id.ID
	if bytes.Compare(id[:], preferred[:]) < 0 {
		preferred = id
	}
	n.connMu.Lock()
	defer n.connMu.Unlock()
	if n.ctx.Err() != nil {
		c.Close()
		return nil
	}
	n.mu.Lock()
	old := n.sessions[id]
	n.mu.Unlock()
	if old != nil {
		if client != preferred || old.client == preferred {
			c.Close()
			return old.s
		}
		n.model.OnDisconnected(old.s, errDuplicate)
		old.s.Close(errDuplicate.Error())
	}
	s := protocol.NewSession(c, id, n.opts.Session)
	n.mu.Lock()
	n.sessions[id] = &sessionEntry{s: s, client: client}
	delete(n.incompat, id)
	n.mu.Unlock()
	if !n.model.OnConnected(s) {
		n.mu.Lock()
		delete(n.sessions, id)
		n.mu.Unlock()
		s.Close("not accepted")
		return nil
	}
	n.log.Info("connected", "device", id.Short(), "name", c.Peer.Name, "addr", c.RemoteAddr().String(), "outgoing", outgoing)
	n.learnKeys(c.Peer)
	n.wg.Add(1)
	go func() {
		defer n.wg.Done()
		n.announceKnown()
	}()
	n.wg.Add(1)
	go func() {
		defer n.wg.Done()
		err := s.Run(sessionHandler{n})
		n.model.OnDisconnected(s, err)
		n.mu.Lock()
		if e := n.sessions[id]; e != nil && e.s == s {
			delete(n.sessions, id)
		}
		n.mu.Unlock()
		n.log.Info("disconnected", "device", id.Short(), "err", err)
		n.saveState()
		n.kickDialer(id)
	}()
	return s
}

type sessionHandler struct{ n *Node }

func (h sessionHandler) OnMessage(s *protocol.Session, m *pb.Message) error {
	return h.n.model.OnMessage(s, m)
}

func (h sessionHandler) OnBlockRequest(s *protocol.Session, req *pb.BlockRequest) *pb.BlockResponse {
	return h.n.model.HandleBlockRequest(s.DeviceID(), req)
}
