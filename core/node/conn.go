package node

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"math/rand/v2"
	"net"
	"slices"
	"syscall"
	"time"

	"hlekkr/core/discovery"
	"hlekkr/core/identity"
	"hlekkr/core/model"
	"hlekkr/core/protocol"
	"hlekkr/core/protocol/pb"
	"hlekkr/core/transport"
)

type sessionEntry struct {
	s *protocol.Session
	// client is the connection's TLS client: the device that dialed it, or
	// the one the preamble chose when both did (simultaneous open).
	client identity.DeviceID
	since  time.Time
}

type dialer struct {
	kick chan struct{}
	stop context.CancelFunc
}

func (n *Node) transportOptions() transport.Options {
	return transport.Options{Identity: n.id, Name: n.model.Name(), ProtocolMin: n.opts.ProtocolMin, ProtocolMax: n.opts.ProtocolMax,
		KnownKey: n.knownKey}
}

// addWork reserves a place in the WaitGroup unless the node is stopping.
// Stop takes connMu before cancelling and waiting, so this check and Add are
// atomic with the transition out of the running state.
func (n *Node) addWork(delta int) bool {
	n.connMu.Lock()
	defer n.connMu.Unlock()
	if n.ctx == nil || n.ctx.Err() != nil {
		return false
	}
	n.wg.Add(delta)
	return true
}

// knownKey returns the Ed25519 key recorded for a device, if any: a dialed
// address that answers with another key gets neither this device's
// certificate nor its Auth (docs/CRYPTO.md §3).
func (n *Node) knownKey(id identity.DeviceID) ed25519.PublicKey {
	if k, ok := n.group.Keys(id); ok {
		return k.Ed25519
	}
	return nil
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
		raw = meteredConn{raw, n}
		release, ok := n.opts.Limiter.Allow(raw.RemoteAddr())
		if !ok {
			// Closed before the handshake: not a byte is sent.
			n.refused.Add(1)
			raw.Close()
			continue
		}
		// The handler can start session goroutines through startSession.
		// Keep it in the same WaitGroup so Stop waits for that whole tree.
		// Register it under the same barrier used by Stop; otherwise an
		// Accept racing with shutdown could add work after Wait begins.
		n.connMu.Lock()
		if n.ctx == nil || n.ctx.Err() != nil {
			n.connMu.Unlock()
			release()
			raw.Close()
			return
		}
		n.wg.Add(1)
		n.connMu.Unlock()
		go func() {
			defer n.wg.Done()
			n.handleIncoming(raw, release)
		}()
	}
}

// incomingTimeout bounds the handshake and authentication of an incoming
// connection, which holds a slot of the limiter until then.
const incomingTimeout = 10 * time.Second

func (n *Node) handleIncoming(raw net.Conn, release func()) {
	ctx, cancel := context.WithTimeout(n.ctx, incomingTimeout)
	defer cancel()
	opts := n.transportOptions()
	opts.Timeout = incomingTimeout
	c, err := transport.Accept(ctx, raw, opts, n.acceptPeer)
	release()
	if err != nil {
		n.connectionFailed(raw.RemoteAddr().String(), err)
		return
	}
	if c.Peer.ID == n.id.ID {
		// A hub checking its own public address (selfTest).
		c.Close()
		return
	}
	if !n.model.IsKnown(c.Peer.ID) {
		if n.redeemerConn(c) {
			// The creator of the payload this device is using calls back.
			return
		}
		// Accepted only because a pairing token is valid.
		n.servePairing(c)
		return
	}
	if n.startSession(c, false) != nil {
		n.noteIncoming(raw.RemoteAddr())
	}
}

// acceptPeer is called with an authenticated client, before this device
// reveals anything about itself.
func (n *Node) acceptPeer(p transport.Peer) error {
	// A new pairing explicitly reintroduces a device; otherwise a revocation
	// in the group registry wins over a stale model entry.
	if p.ID == n.id.ID || n.redeeming(p.ID) {
		return nil
	}
	if n.group.Revoked(p.ID) {
		return errors.New("revoked device")
	}
	if n.model.IsKnown(p.ID) {
		return nil
	}
	outdated := false
	if len(p.RecoveryProof) > 0 {
		// A device restoring from a recovery sheet (docs/CRYPTO.md §6.7).
		err := n.acceptRecovery(p)
		if err == nil {
			return nil
		}
		outdated = errors.Is(err, errSheetOutdated)
	}
	if n.tokens.Active() {
		// Pairing window: the session may only carry a PairRequest
		// (docs/CRYPTO.md §5).
		return nil
	}
	n.mu.Lock()
	last := n.rejected[p.ID]
	report := n.now().Sub(last) > rejectedTTL
	if report {
		n.rejected[p.ID] = n.now()
		trimMap(n.rejected, maxRejectedPeers)
	}
	n.mu.Unlock()
	switch {
	case !report:
	case outdated:
		n.publish(model.Event{Type: "recovery-refused", Device: p.ID.String(), Name: p.Name,
			Message: p.Name + " proved a recovery sheet that opens no vault here: it was made before the last key change, or the vaults are empty"})
	default:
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
		trimMap(n.incompat, maxIncompatiblePeers)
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
	n.startDialerIfCurrent(id, 0)
}

// startDialerIfCurrent starts a dialer only in the requested lifecycle. A
// zero generation means the ordinary, current-lifecycle path.
func (n *Node) startDialerIfCurrent(id identity.DeviceID, generation uint64) bool {
	n.connMu.Lock()
	defer n.connMu.Unlock()
	if n.ctx == nil || n.ctx.Err() != nil || (generation != 0 && n.lifecycleGeneration.Load() != generation) {
		return false
	}
	n.mu.Lock()
	if n.dialers[id] != nil {
		n.mu.Unlock()
		return true
	}
	ctx, cancel := context.WithCancel(n.ctx)
	d := &dialer{kick: make(chan struct{}, 1), stop: cancel}
	n.dialers[id] = d
	n.wg.Add(1)
	disc := n.disc
	n.mu.Unlock()
	go n.dialLoop(ctx, id, d)
	if disc != nil {
		// A new device may already be on the LAN: ask now rather than at
		// the next periodic query.
		disc.Query()
	}
	return true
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
	n.kickDialerIfCurrent(id, 0)
}

func (n *Node) kickDialerIfCurrent(id identity.DeviceID, generation uint64) {
	n.connMu.Lock()
	if n.ctx == nil || n.ctx.Err() != nil || (generation != 0 && n.lifecycleGeneration.Load() != generation) {
		n.connMu.Unlock()
		return
	}
	n.mu.Lock()
	d := n.dialers[id]
	n.mu.Unlock()
	n.connMu.Unlock()
	if d != nil {
		signal(d.kick)
	}
}

const (
	// discoveredTTL is how long an address found on the LAN is tried.
	discoveredTTL = 15 * time.Minute
	// rejectedTTL is also the interval between reports for an unknown peer.
	rejectedTTL = 10 * time.Minute

	maxRejectedPeers       = 256
	maxIncompatiblePeers   = 256
	maxDiscoveredPeers     = 256
	maxDiscoveredAddresses = 64
)

// trimMap bounds an ephemeral map. Entries are hints, not authoritative
// state, so evicting an arbitrary one is preferable to unbounded growth.
func trimMap[K comparable, V any](m map[K]V, max int) {
	for len(m) > max {
		for k := range m {
			delete(m, k)
			break
		}
	}
}

// pruneConnectionMaps removes expired hints and enforces the same bounds
// during housekeeping. It is called without n.mu held.
func (n *Node) pruneConnectionMaps() {
	now := n.now()
	n.mu.Lock()
	defer n.mu.Unlock()
	for id, at := range n.rejected {
		if now.Sub(at) >= rejectedTTL {
			delete(n.rejected, id)
		}
	}
	trimMap(n.rejected, maxRejectedPeers)
	trimMap(n.incompat, maxIncompatiblePeers)
	for id, addresses := range n.discovered {
		for addr, seen := range addresses {
			if now.Sub(seen) >= discoveredTTL {
				delete(addresses, addr)
			}
		}
		trimMap(addresses, maxDiscoveredAddresses)
		if len(addresses) == 0 {
			delete(n.discovered, id)
		}
	}
	trimMap(n.discovered, maxDiscoveredPeers)
}

// peerAddresses lists the addresses to try, in order: configured ones, then
// those found by local discovery (SPEC.md §6).
func (n *Node) peerAddresses(id identity.DeviceID) []string {
	d, ok := n.model.Device(id)
	if !ok {
		return nil
	}
	n.mu.Lock()
	var found []string
	for a, seen := range n.discovered[id] {
		if n.now().Sub(seen) < discoveredTTL {
			found = append(found, a)
		}
	}
	learned := slices.Clone(n.learned[id])
	n.mu.Unlock()
	slices.Sort(found)
	return orderAddresses(d.Addresses, found, learned)
}

// deviceFound is called by local discovery.
func (n *Node) deviceFound(id identity.DeviceID, addr string) {
	if !n.model.IsKnown(id) {
		n.redeemFound(id, addr)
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
	trimMap(m, maxDiscoveredAddresses)
	trimMap(n.discovered, maxDiscoveredPeers)
	firstPeer := !n.lanPeer
	n.lanPeer = true
	a, announces := n.disc.(*discovery.Announcer)
	n.mu.Unlock()
	if firstPeer && announces {
		// A phone on a network with a known device: announce now, so that
		// one behind a firewall dials it (startDiscovery).
		a.Query()
	}
	if !had {
		n.log.Debug("device found on the local network", "device", id.Short(), "addr", addr)
	}
	if !n.model.Connected(id) {
		n.kickDialer(id)
	}
}

// shortSession: a session that ends sooner than this (refused by the peer
// right after the handshake) delays the next dial by the backoff instead of
// dialing again at once, which would loop. Kept short: a peer that restarts
// a few seconds after connecting must be dialed again at once.
const shortSession = 2 * time.Second

func (n *Node) dialLoop(ctx context.Context, id identity.DeviceID, d *dialer) {
	defer n.wg.Done()
	backoff := time.Second
	var notBefore time.Time
	// ±20% jitter so that two devices do not keep dialing in step.
	jitter := func(b time.Duration) time.Duration { return time.Duration(float64(b) * (0.8 + 0.4*rand.Float64())) }
	for {
		if ctx.Err() != nil {
			return
		}
		var current *sessionEntry
		var wait <-chan time.Time
		if e := n.sessionEntry(id); e != nil {
			current = e
		} else if hold := notBefore.Sub(n.now()); hold > 0 {
			wait = time.After(hold)
		} else if addrs := n.peerAddresses(id); len(addrs) > 0 {
			if n.dial(ctx, id, addrs) != nil {
				current = n.sessionEntry(id)
			}
			if current == nil {
				backoff = min(2*backoff, n.opts.DialBackoffMax)
				wait = time.After(jitter(backoff))
			}
		} else {
			wait = time.After(jitter(backoff))
		}
		var sessionDone <-chan struct{}
		if current != nil {
			sessionDone = current.s.Done()
		}
		select {
		case <-ctx.Done():
			return
		case <-d.kick:
		case <-sessionDone:
			if n.now().Sub(current.since) < shortSession {
				notBefore = n.now().Add(jitter(backoff))
				backoff = min(2*backoff, n.opts.DialBackoffMax)
			} else {
				backoff = time.Second
			}
		case <-wait:
		}
	}
}

// Dial timing: a new address is tried dialStagger after the previous one
// (or at once when it fails), and each TCP connection has dialTimeout.
const (
	dialStagger = 300 * time.Millisecond
	dialTimeout = 10 * time.Second
)

// dialPort is the port of the listener on every interface, from which
// connections are dialed (simultaneous open, docs/PROTOCOL.md); 0 if none.
func (n *Node) dialPort() int {
	if !reusePortSupported {
		return 0
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, ln := range n.listeners {
		if a, ok := ln.Addr().(*net.TCPAddr); ok && a.IP.IsUnspecified() {
			return a.Port
		}
	}
	return 0
}

// dialTCP connects to addr from the listening port when there is one: two
// devices behind firewalls that dial each other at once then meet. From any
// port when that pair of addresses is still taken (TIME_WAIT).
func (n *Node) dialTCP(ctx context.Context, addr string) (net.Conn, error) {
	if port := n.dialPort(); port > 0 {
		d := net.Dialer{LocalAddr: &net.TCPAddr{Port: port}, Control: reusePort}
		c, err := d.DialContext(ctx, "tcp", addr)
		if err == nil || !(errors.Is(err, syscall.EADDRINUSE) || errors.Is(err, syscall.EADDRNOTAVAIL)) {
			return c, err
		}
	}
	return plainDial(ctx, addr)
}

// dial connects to the first address that answers and authenticates the
// device there; if that fails, the remaining addresses are tried.
func (n *Node) dial(ctx context.Context, id identity.DeviceID, addrs []string) *protocol.Session {
	remaining := slices.Clone(addrs)
	for len(remaining) > 0 {
		raw, addr, err := raceDial(ctx, remaining, dialStagger, dialTimeout, n.dialTCP)
		if err != nil {
			n.log.Debug("dial", "device", id.Short(), "err", err)
			return nil
		}
		remaining = slices.DeleteFunc(remaining, func(a string) bool { return a == addr })
		raw = meteredConn{raw, n}
		hctx, cancel := context.WithTimeout(ctx, transport.DefaultTimeout)
		c, err := transport.Connect(hctx, raw, n.dialOptions(id), id)
		cancel()
		if err != nil {
			n.connectionFailed(addr, err)
			continue
		}
		return n.startSession(c, c.IsClient())
	}
	return nil
}

func (n *Node) session(id identity.DeviceID) *protocol.Session {
	if e := n.sessionEntry(id); e != nil {
		return e.s
	}
	return nil
}

func (n *Node) sessionEntry(id identity.DeviceID) *sessionEntry {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.sessions[id]
}

// ---------------------------------------------------------------- sessions

var errDuplicate = errors.New("duplicate connection")

// raceWindow: two connections in opposite directions registered within it
// are devices that dialed each other at the same time.
const raceWindow = 10 * time.Second

// startSession registers an authenticated connection; outgoing: this device
// is its TLS client. When both devices dialed each other at the same time
// and got two connections, both keep the one whose TLS client has the
// smaller ID, so they agree without talking. Otherwise
// a new connection replaces the session already there: the peer dialed
// because it no longer has it (a phone that changed networks: its end of
// the old connection is gone, but no close reached this side).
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
	if n.ctx == nil || n.ctx.Err() != nil {
		n.connMu.Unlock()
		c.Close()
		return nil
	}
	n.mu.Lock()
	old := n.sessions[id]
	n.mu.Unlock()
	if old != nil {
		if old.client != client && n.now().Sub(old.since) < raceWindow && old.client == preferred {
			n.connMu.Unlock()
			c.Close()
			return old.s
		}
		n.model.OnDisconnected(old.s, errDuplicate)
		old.s.Close(errDuplicate.Error())
	}
	s := protocol.NewSession(c, id, n.opts.Session)
	n.mu.Lock()
	n.sessions[id] = &sessionEntry{s: s, client: client, since: n.now()}
	delete(n.incompat, id)
	n.mu.Unlock()
	// Do not hold connMu during model callbacks or key persistence. The
	// session is already registered, so Stop can cancel and close it while
	// these operations are in progress.
	n.connMu.Unlock()
	discard := func(reason string) {
		// OnConnected may already have registered the peer in the model.
		// If no Run goroutine was started, this is the only cleanup path.
		n.model.OnDisconnected(s, errors.New(reason))
		n.mu.Lock()
		if e := n.sessions[id]; e != nil && e.s == s {
			delete(n.sessions, id)
		}
		n.mu.Unlock()
		s.Close(reason)
	}
	if !n.model.OnConnected(s) {
		discard("not accepted")
		return nil
	}
	n.connMu.Lock()
	active := n.ctx != nil && n.ctx.Err() == nil
	n.connMu.Unlock()
	if !active {
		discard("shutting down")
		return nil
	}
	n.learnKeys(c.Peer)
	if outgoing {
		n.restoreAccepted(id)
	}
	// Register the session goroutines only while holding connMu and with a
	// final context check. Stop cannot cancel between this check and Add.
	n.connMu.Lock()
	if n.ctx == nil || n.ctx.Err() != nil {
		n.connMu.Unlock()
		discard("shutting down")
		return nil
	}
	n.wg.Add(2)
	go func() {
		defer n.wg.Done()
		n.announceKnown(false)
	}()
	go func() {
		defer n.wg.Done()
		n.sendReports(id, s)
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
	n.connMu.Unlock()
	n.log.Info("connected", "device", id.Short(), "name", c.Peer.Name, "addr", c.RemoteAddr().String(), "outgoing", outgoing)
	return s
}

type sessionHandler struct{ n *Node }

func (h sessionHandler) OnMessage(s *protocol.Session, m *pb.Message) error {
	switch b := m.Body.(type) {
	case *pb.Message_ProblemReport:
		h.n.receiveReport(s.DeviceID(), b.ProblemReport)
		return nil
	case *pb.Message_DismissProblems:
		h.n.receiveDismiss(s.DeviceID(), b.DismissProblems)
		return nil
	}
	return h.n.model.OnMessage(s, m)
}

func (h sessionHandler) OnBlockRequest(s *protocol.Session, req *pb.BlockRequest) *pb.BlockResponse {
	return h.n.model.HandleBlockRequest(s.DeviceID(), req)
}
